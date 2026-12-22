package daemon_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/conformance"
	"github.com/loaapp/workspace/daemon"
	"github.com/loaapp/workspace/engine"
	"github.com/loaapp/workspace/engine/enginetest"
	"github.com/loaapp/workspace/engine/fault"
)

// Setup at first use (docs/serve.md, "Setup at first use"): a daemon whose
// root is empty and whose configuration says `setup: first_call` serves no
// tool until the embedder that holds its token has put a spec at
// PUT /control/setup. The daemon then clones the remote, builds the engine
// over the clone, proves its confinement and opens its MCP route; GET
// /control/status says where it is.

// setupPlace is a confined daemon with an empty root, its data and its
// configuration, over a bare remote that is served on this machine behind
// the made-up credential.
type setupPlace struct {
	*place
	bare   string
	server *enginetest.GitServer
	clock  *enginetest.Clock
	deps   daemon.Deps
	token  string
	// answers is every answer the daemon gave this test's calls, for what
	// must be in none of them
	answers []string
}

// newSetupPlace is a place whose daemon takes its setup at its first call;
// over, when set, is a place whose remote this one shares (a new host for a
// workspace whose host was lost); extra is lines of the configuration.
func newSetupPlace(t *testing.T, hold func(enginetest.GitRequest), over *setupPlace, extra string) *setupPlace {
	t.Helper()
	p, hidden := confined(t)
	require.NoError(t, os.RemoveAll(p.root))
	require.NoError(t, os.MkdirAll(p.root, 0o755))
	s := &setupPlace{place: p, clock: enginetest.NewClock(enginetest.T0)}
	if over != nil {
		s.bare, s.server = over.bare, over.server
	} else {
		s.bare = enginetest.BareRemote(t)
		s.server = enginetest.ServeGit(t, s.bare, enginetest.GitServerOptions{Credential: enginetest.MadeUpCredential, Hold: hold})
	}
	source := filepath.Join(filepath.Dir(p.root), "etc", "workspace.yaml")
	body := fmt.Sprintf("root: %s\ndata: %s\nlisten: 127.0.0.1:0\nsandbox: %s\nsetup: first_call\nsnapshots: {guard: 40s}\nhide: [%s]\n%s", p.root, p.data, p.cfg.Sandbox, hidden, extra)
	require.NoError(t, os.WriteFile(source, []byte(body), 0o640))
	cfg, err := daemon.LoadConfig(source)
	require.NoError(t, err)
	p.cfg = cfg
	s.deps = daemon.WithLoopbackRemote(p.deps(), s.server.URL)
	s.deps.Clock = s.clock
	s.deps.Helper = helper(t)
	return s
}

// running is a daemon that is served, and a client that carries its token.
type running struct {
	s        *setupPlace
	d        *daemon.Daemon
	endpoint string
	client   *http.Client
	stop     func() error
}

// start starts the daemon over the place's directories, as they are, and
// serves it. The token is made at the first start and is the same at every
// later one, as a restart's is.
func (s *setupPlace) start(t *testing.T) *running {
	t.Helper()
	if s.token == "" {
		var err error
		s.token, err = daemon.NewToken(s.data, counted)
		require.NoError(t, err)
	}
	d, err := daemon.New(context.Background(), s.cfg, s.deps)
	require.NoError(t, err)
	// counted before the daemon serves: it may say so before the next line runs
	served := strings.Count(s.log.String(), "msg=serving")
	addr, stop := s.serve(t, d)
	guard := time.After(60 * time.Second)
	for strings.Count(s.log.String(), "msg=serving") == served {
		select {
		case <-guard:
			t.Fatalf("the daemon never served:\n%s", s.log.String())
		default:
			runtime.Gosched()
		}
	}
	return &running{s: s, d: d, endpoint: "http://" + addr, client: &http.Client{Transport: bearer{s.token}}, stop: stop}
}

// credential is what the embedder sends to clone: the made-up token for the
// server's repository, good for an hour by the daemon's clock.
func (s *setupPlace) credential(change ...func(map[string]any)) map[string]any {
	cred := map[string]any{
		"remote":     s.server.URL,
		"token":      enginetest.MadeUpToken,
		"operations": []any{"git_fetch", "git_push"},
		"expires_at": s.clock.Now().Add(time.Hour).UTC().Format(time.RFC3339),
	}
	for _, f := range change {
		f(cred)
	}
	return cred
}

// spec is a setup that fits: the remote is named as the embedder names it
// (the test's build of the daemon points the engine at its own server).
func (s *setupPlace) spec(change ...func(map[string]any)) map[string]any {
	m := map[string]any{
		"version":    1,
		"remote":     "https://example.invalid/app.git",
		"branch":     "arbor/s_1/api",
		"author":     map[string]any{"name": "Arbor session s_1", "email": "s_1@sessions.arbor.invalid"},
		"push":       "branch",
		"credential": s.credential(),
	}
	for _, f := range change {
		f(m)
	}
	return m
}

// call sends the request, as JSON when it has a body, and keeps what the
// daemon answered.
func (r *running) call(t *testing.T, method, path string, body any) answer {
	t.Helper()
	return r.callAs(t, r.client, method, path, "", body)
}

func (r *running) callAs(t *testing.T, client *http.Client, method, path, host string, body any) answer {
	t.Helper()
	var reader io.Reader
	switch b := body.(type) {
	case nil:
	case string:
		reader = strings.NewReader(b)
	default:
		raw, err := json.Marshal(b)
		require.NoError(t, err)
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, r.endpoint+path, reader)
	require.NoError(t, err)
	if reader != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if host != "" {
		req.Host = host
	}
	res, err := client.Do(req)
	require.NoError(t, err)
	defer res.Body.Close()
	text, err := io.ReadAll(res.Body)
	require.NoError(t, err)
	a := answer{status: res.StatusCode, text: string(text)}
	_ = json.Unmarshal(text, &a.json)
	r.s.answers = append(r.s.answers, a.text)
	return a
}

func (r *running) put(t *testing.T, body any) answer {
	t.Helper()
	return r.call(t, http.MethodPut, "/control/setup", body)
}

func (r *running) status(t *testing.T) answer {
	t.Helper()
	return r.call(t, http.MethodGet, "/control/status", nil)
}

// until long-polls the status until the daemon says want. A state it cannot
// leave that is not want, failed, is a failure of the test, with what the
// daemon said.
func (r *running) until(t *testing.T, want string) answer {
	t.Helper()
	// each answer of a long poll is a change of state, or the end of its wait. A
	// poll that answers at once, with the state it had, over and over, is a
	// daemon that ignores the wait: that fails in a moment and not in minutes.
	quick := 0
	for polls := 0; polls < 20; polls++ {
		began := time.Now()
		a := r.call(t, http.MethodGet, "/control/status?wait=3s", nil)
		require.Equal(t, http.StatusOK, a.status, a.text)
		state, _ := a.json["state"].(string)
		switch {
		case state == want:
			return a
		case state == "failed" && want != "failed":
			t.Fatalf("the daemon failed while the test waited for %s: %s\n%s", want, a.text, r.s.log.String())
		}
		if time.Since(began) < 50*time.Millisecond {
			if quick++; quick > 6 {
				t.Fatalf("the status answers at once, and says %s: it takes no wait\n%s", state, r.s.log.String())
			}
		}
	}
	t.Fatalf("the daemon never said %s:\n%s", want, r.s.log.String())
	return answer{}
}

// ready sets the workspace up and waits for it.
func (r *running) ready(t *testing.T, change ...func(map[string]any)) answer {
	t.Helper()
	a := r.put(t, r.s.spec(change...))
	require.Equal(t, http.StatusAccepted, a.status, a.text)
	return r.until(t, "ready")
}

func (r *running) connect(t *testing.T) *sdk.ClientSession {
	t.Helper()
	session, err := sdk.NewClient(&sdk.Implementation{Name: "test", Version: "0"}, nil).Connect(context.Background(),
		&sdk.StreamableClientTransport{Endpoint: r.endpoint, HTTPClient: r.client}, nil)
	require.NoError(t, err)
	t.Cleanup(func() { session.Close() })
	return session
}

// workspaceOf is what the workspace tool says.
func workspaceOf(t *testing.T, session *sdk.ClientSession) map[string]any {
	t.Helper()
	res, err := session.CallTool(context.Background(), &sdk.CallToolParams{Name: "workspace", Arguments: map[string]any{}})
	require.NoError(t, err)
	require.False(t, res.IsError, "%+v", res.Content)
	out, ok := res.StructuredContent.(map[string]any)
	require.True(t, ok, "%T", res.StructuredContent)
	return out
}

// mcpPost is a tools/list to the MCP route, as a client's first request.
func (r *running) mcpPost(t *testing.T, client *http.Client) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, r.endpoint, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	res, err := client.Do(req)
	require.NoError(t, err)
	defer res.Body.Close()
	text, err := io.ReadAll(res.Body)
	require.NoError(t, err)
	r.s.answers = append(r.s.answers, string(text))
	return res, string(text)
}

// forms are the shapes a token could be found in.
func forms(token string) []string {
	b := []byte(token)
	sum := sha256.Sum256(b)
	_ = sum
	return []string{token, base64.StdEncoding.EncodeToString(b), base64.RawStdEncoding.EncodeToString(b), base64.URLEncoding.EncodeToString(b),
		base64.RawURLEncoding.EncodeToString(b), hex.EncodeToString(b), url.QueryEscape(token)}
}

// tree is the names and the contents of every file under dirs, as one text.
func tree(t *testing.T, dirs ...string) string {
	t.Helper()
	var b strings.Builder
	for _, dir := range dirs {
		require.NoError(t, filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
			if err != nil {
				return nil // a socket, a file that went while it was read
			}
			b.WriteString(p + "\n")
			if d.Type().IsRegular() {
				raw, _ := os.ReadFile(p)
				b.Write(raw)
				b.WriteString("\n")
			}
			return nil
		}))
	}
	return b.String()
}

func rootEntries(t *testing.T, root string) []string {
	t.Helper()
	entries, err := os.ReadDir(root)
	require.NoError(t, err)
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

// Before the workspace is placed the MCP route answers 503, in JSON, with a
// Retry-After and the state, and lists no tool; `workspace` is not served.
// The token is asked first.
func TestAnUnplacedDaemonAnswersTheMCPRouteWith503AndNoList(t *testing.T) {
	s := newSetupPlace(t, nil, nil, "")
	r := s.start(t)

	res, text := r.mcpPost(t, r.client)
	assert.Equal(t, http.StatusServiceUnavailable, res.StatusCode, text)
	assert.Equal(t, "2", res.Header.Get("Retry-After"))
	assert.Contains(t, res.Header.Get("Content-Type"), "application/json")
	ref := refused(t, answer{status: res.StatusCode, text: text}, "unavailable.workspace_not_ready")
	assert.Equal(t, "yes", ref.Retry)
	var body map[string]any
	require.NoError(t, json.Unmarshal([]byte(text), &body))
	assert.Equal(t, "unplaced", body["state"])
	assert.NotContains(t, text, `"tools"`, "no list of tools")
	assert.NotContains(t, text, "shell")

	// a client that connects is told no, and never holds a list
	_, err := sdk.NewClient(&sdk.Implementation{Name: "test", Version: "0"}, nil).Connect(context.Background(),
		&sdk.StreamableClientTransport{Endpoint: r.endpoint, HTTPClient: r.client}, nil)
	assert.Error(t, err)

	// the token is asked first: with none the answer is 401 and says nothing of the state
	res, text = r.mcpPost(t, http.DefaultClient)
	assert.Equal(t, http.StatusUnauthorized, res.StatusCode)
	assert.NotContains(t, text, "unplaced")
	assert.Equal(t, "unplaced", r.status(t).json["state"])
	require.NoError(t, r.stop())
}

// Setup and status are control routes behind the token, which is asked
// before anything else, and in a container behind the same Host check as
// the save route.
func TestTheSetupAndStatusRoutesNeedTheTokenAndInAContainerAnAllowedHost(t *testing.T) {
	s := newSetupPlace(t, nil, nil, "")
	r := s.start(t)
	for name, cl := range map[string]*http.Client{"no token": http.DefaultClient, "wrong token": {Transport: bearer{"wrong"}}} {
		// a body that is not a spec: the token is asked before the body is read
		a := r.callAs(t, cl, http.MethodPut, "/control/setup", "", "not json")
		assert.Equal(t, http.StatusUnauthorized, a.status, name)
		a = r.callAs(t, cl, http.MethodGet, "/control/status", "", nil)
		assert.Equal(t, http.StatusUnauthorized, a.status, name)
		assert.NotContains(t, a.text, "unplaced", name)
	}
	assert.Empty(t, rootEntries(t, s.root), "nothing was done")
	require.NoError(t, r.stop())

	p := newPlace(t)
	base, token := p.startWith(t, "platform: container\n")
	authed := &http.Client{Transport: bearer{token}}
	rr := &running{s: &setupPlace{place: p}, endpoint: base, client: authed}
	for _, tc := range []struct{ method, path string }{{http.MethodGet, "/control/status"}, {http.MethodPut, "/control/setup"}} {
		ok := rr.callAs(t, authed, tc.method, tc.path, "localhost:49152", map[string]any{})
		assert.NotEqual(t, http.StatusForbidden, ok.status, "%s: an allowed Host reaches the route: %s", tc.path, ok.text)
		assert.NotEqual(t, http.StatusUnauthorized, ok.status, tc.path)
		bad := rr.callAs(t, authed, tc.method, tc.path, "evil.example:8000", map[string]any{})
		assert.Equal(t, http.StatusForbidden, bad.status, tc.path)
		assert.Contains(t, bad.text, "allowed_hosts")
		noToken := rr.callAs(t, http.DefaultClient, tc.method, tc.path, "evil.example:8000", map[string]any{})
		assert.Equal(t, http.StatusUnauthorized, noToken.status, "%s: no token: 401 before the Host is looked at", tc.path)
	}
}

// The setup places a plain clone on the branch the spec names, builds the
// engine over it, proves the confinement and opens the MCP route with the
// tools of this workspace, and the workspace is the spec's: its branch, its
// push, its author.
func TestTheSetupPlacesAPlainCloneAndServesItsTools(t *testing.T) {
	s := newSetupPlace(t, nil, nil, "")
	r := s.start(t)
	a := r.put(t, s.spec())
	require.Equal(t, http.StatusAccepted, a.status, a.text)
	assert.Contains(t, []any{"placing", "proving", "ready"}, a.json["state"])
	ready := r.until(t, "ready")
	assert.Equal(t, "ref", ready.json["opened_from"])
	assert.Equal(t, "arbor/s_1/api", ready.json["branch"])
	assert.NotContains(t, ready.json, "need")

	// a plain clone: its .git is a directory of its own, and git's home holds no mirror
	fi, err := os.Stat(filepath.Join(s.root, ".git"))
	require.NoError(t, err)
	assert.True(t, fi.IsDir(), "a clone's .git is a directory, not a work tree's pointer")
	mirrors, err := os.ReadDir(filepath.Join(s.data, "git", "mirrors"))
	require.NoError(t, err)
	assert.Empty(t, mirrors)
	assert.Equal(t, "arbor/s_1/api", enginetest.Git(t, s.root, "rev-parse", "--abbrev-ref", "HEAD"))
	_, err = os.Stat(filepath.Join(s.root, "calc.go"))
	require.NoError(t, err)

	log := s.log.String()
	assert.Contains(t, log, "the confinement holds", "the proof ran after the placement")

	session := r.connect(t)
	ws := workspaceOf(t, session)
	tools := fmt.Sprint(ws["tools"])
	for _, name := range []string{"shell", "git_fetch", "git_push", "git_commit"} {
		assert.Contains(t, tools, name)
	}
	repos, _ := ws["repositories"].([]any)
	require.Len(t, repos, 1)
	repo, _ := repos[0].(map[string]any)
	assert.Equal(t, "arbor/s_1/api", repo["branch"])
	assert.Equal(t, true, repo["push"])
	assert.Equal(t, s.server.URL, repo["remote"], "the remote the gated tools talk to (the test's build points the engine at its own server)")
	assert.NotContains(t, ws, "restored", "this tree was not rebuilt from a saved branch")

	// the credential rides each call from now on: a commit is the spec's author's
	out, refusedIt := calledMeta(t, session, "write", map[string]any{"path": "mine.go", "content": "package calc\n"}, nil)
	require.False(t, refusedIt, out)
	out, refusedIt = calledMeta(t, session, "git_commit", map[string]any{"message": "Add mine"}, nil)
	require.False(t, refusedIt, out)
	assert.Equal(t, "Arbor session s_1 <s_1@sessions.arbor.invalid>", enginetest.Git(t, s.root, "log", "-1", "--format=%an <%ae>"))
	out, refusedIt = calledMeta(t, session, "git_push", nil, map[string]any{credKey: s.credential()})
	require.False(t, refusedIt, out)
	assert.Equal(t, enginetest.Git(t, s.root, "rev-parse", "HEAD"), enginetest.Git(t, s.bare, "rev-parse", "refs/heads/arbor/s_1/api"))
	require.NoError(t, r.stop())
}

// The same spec again changes nothing: it is answered with the status as it
// is, at every stage, whatever credential it carries, and nothing is cloned
// twice.
func TestTheSameSetupAgainChangesNothing(t *testing.T) {
	s := newSetupPlace(t, nil, nil, "")
	r := s.start(t)
	first := r.put(t, s.spec())
	require.Equal(t, http.StatusAccepted, first.status, first.text)
	again := r.put(t, s.spec(func(m map[string]any) {
		m["credential"] = s.credential(func(c map[string]any) { c["token"] = "another-made-up-token" })
	}))
	assert.Equal(t, http.StatusOK, again.status, "a repeat is the current status: %s", again.text)
	assert.NotEmpty(t, again.json["state"])
	r.until(t, "ready")
	head := enginetest.Git(t, s.root, "rev-parse", "HEAD")
	clones := 0
	for _, req := range s.server.Sent() {
		if strings.HasSuffix(req.Path, "/info/refs") {
			clones++
		}
	}
	after := r.put(t, s.spec())
	assert.Equal(t, http.StatusOK, after.status, after.text)
	assert.Equal(t, "ready", after.json["state"])
	assert.Equal(t, head, enginetest.Git(t, s.root, "rev-parse", "HEAD"))
	recount := 0
	for _, req := range s.server.Sent() {
		if strings.HasSuffix(req.Path, "/info/refs") {
			recount++
		}
	}
	assert.Equal(t, clones, recount, "the remote was not asked again")
	require.NoError(t, r.stop())
}

// A different spec after placement is refused 409, naming the fields that
// differ, never their values, and nothing changes.
func TestADifferentSetupAfterPlacementIsRefused(t *testing.T) {
	s := newSetupPlace(t, nil, nil, "")
	r := s.start(t)
	r.ready(t)
	a := r.put(t, s.spec(func(m map[string]any) {
		m["branch"] = "arbor/s_2/other-branch-value"
		m["ref"] = "release-ref-value"
	}))
	assert.Equal(t, http.StatusConflict, a.status, a.text)
	ref := refused(t, a, "conflict.setup_differs")
	assert.Contains(t, ref.Now, "branch")
	assert.Contains(t, ref.Now, "ref")
	assert.NotContains(t, ref.Now, "remote", "only what differs")
	assert.NotContains(t, a.text, "other-branch-value", "names only, never values")
	assert.NotContains(t, a.text, "release-ref-value")
	assert.Equal(t, "ready", r.status(t).json["state"])
	assert.Equal(t, "arbor/s_1/api", enginetest.Git(t, s.root, "rev-parse", "--abbrev-ref", "HEAD"))
	require.NoError(t, r.stop())
}

// What the daemon proves is not the spec's to set: a spec that names any of
// the confinement is refused whole, naming the setting, and nothing is done.
func TestASpecCannotSetTheConfinement(t *testing.T) {
	s := newSetupPlace(t, nil, nil, "")
	r := s.start(t)
	for _, key := range []string{"sandbox", "listen", "data", "root", "hide", "held_commands", "secrets", "platform", "setup", "git", "env", "path", "snapshots"} {
		a := r.put(t, s.spec(func(m map[string]any) { m[key] = "do-not-echo-this-value" }))
		assert.Equal(t, http.StatusBadRequest, a.status, "%s: %s", key, a.text)
		ref := refused(t, a, "req.invalid.params")
		assert.Equal(t, key, ref.Details["field"], key)
		assert.NotContains(t, a.text, "do-not-echo-this-value", key)
		assert.Equal(t, "unplaced", r.status(t).json["state"], key)
	}
	assert.Empty(t, rootEntries(t, s.root), "nothing was placed")
	_, err := os.Stat(filepath.Join(s.data, "setup.json"))
	assert.True(t, os.IsNotExist(err), "nothing was recorded")
	assert.Empty(t, s.server.Sent())
	require.NoError(t, r.stop())
}

// A spec is checked whole before anything is done: each fault is a 400 that
// names its field, and the daemon is as it was.
func TestASpecThatDoesNotFitIsRefusedWithItsFieldAndNothingIsDone(t *testing.T) {
	s := newSetupPlace(t, nil, nil, "")
	r := s.start(t)
	set := func(k string, v any) func(map[string]any) { return func(m map[string]any) { m[k] = v } }
	del := func(k string) func(map[string]any) { return func(m map[string]any) { delete(m, k) } }
	for name, tc := range map[string]struct {
		change func(map[string]any)
		field  string
	}{
		"no version":                       {del("version"), "version"},
		"another version":                  {set("version", 2), "version"},
		"no remote":                        {del("remote"), "remote"},
		"a plain http remote":              {set("remote", "http://example.invalid/app.git"), "remote"},
		"a remote with a user":             {set("remote", "https://user:pw@example.invalid/app.git"), "remote"},
		"no branch":                        {del("branch"), "branch"},
		"a branch that is the ref":         {func(m map[string]any) { m["ref"], m["branch"] = "main", "main" }, "branch"},
		"a branch git reads as an option":  {set("branch", "--upload-pack=x"), "branch"},
		"no author":                        {del("author"), "author"},
		"an author with no email":          {set("author", map[string]any{"name": "A", "email": "nobody"}), "author.email"},
		"an unknown push":                  {set("push", "force"), "push"},
		"a hash that is not":               {set("token_sha256", "abc"), "token_sha256"},
		"an empty host":                    {set("allow", []any{""}), "allow"},
		"a negative quota":                 {set("limits", map[string]any{"quota_bytes": -1}), "limits.quota_bytes"},
		"a shell limit that is no time":    {set("limits", map[string]any{"shell": map[string]any{"kill_after": "soon"}}), "limits.shell.kill_after"},
		"a credential for fetch not":       {set("credential", s.credential(set("operations", []any{"git_push"}))), "credential.operations"},
		"a credential that is no object":   {set("credential", "token"), "credential"},
		"a credential for another remote":  {set("credential", s.credential(set("remote", "https://other.invalid/x.git"))), "credential.remote"},
		"a credential that lasts too long": {set("credential", s.credential(set("expires_at", s.clock.Now().Add(5*time.Hour).UTC().Format(time.RFC3339)))), "credential.expires_at"},
		"an author that is not an object":  {set("author", "me"), "author"},
	} {
		a := r.put(t, s.spec(tc.change))
		assert.Equal(t, http.StatusBadRequest, a.status, "%s: %s", name, a.text)
		ref := refused(t, a, "req.invalid.params")
		assert.Equal(t, tc.field, ref.Details["field"], "%s: %s", name, a.text)
		assert.NotContains(t, a.text, enginetest.MadeUpToken, name)
	}
	for name, body := range map[string]string{"not JSON": "nope", "an array": "[]", "two documents": `{"version":1} {"version":1}`, "empty": ""} {
		a := r.put(t, body)
		assert.Equal(t, http.StatusBadRequest, a.status, "%s: %s", name, a.text)
		refused(t, a, "req.invalid.params")
	}
	expired := r.put(t, s.spec(func(m map[string]any) {
		m["credential"] = s.credential(func(c map[string]any) { c["expires_at"] = s.clock.Now().Add(-time.Minute).UTC().Format(time.RFC3339) })
	}))
	assert.Equal(t, http.StatusPreconditionFailed, expired.status, expired.text)
	assert.True(t, refused(t, expired, "unavailable.credential").Retry == "yes")

	assert.Equal(t, "unplaced", r.status(t).json["state"])
	assert.Empty(t, rootEntries(t, s.root))
	assert.Empty(t, s.server.Sent())
	require.NoError(t, r.stop())
}

// A setup's credential is judged as a call's is and kept as a call's is: in
// no file of the daemon's or the tree's, no answer, no log line and no
// error, in any of the forms it could take. The record of the setup, which
// is a file, is private and holds the spec without it.
func TestASetupCredentialIsNeverOnDisk(t *testing.T) {
	s := newSetupPlace(t, nil, nil, "")
	r := s.start(t)
	r.ready(t)
	// a failed one, with a credential the remote refuses: its error says nothing of it either
	wrong := newSetupPlace(t, nil, nil, "")
	rw := wrong.start(t)
	bad := rw.put(t, wrong.spec(func(m map[string]any) {
		m["credential"] = wrong.credential(func(c map[string]any) { c["token"] = "made-up-wrong-token-7788" })
	}))
	require.Equal(t, http.StatusAccepted, bad.status, bad.text)
	failed := rw.until(t, "failed")
	assert.NotContains(t, failed.text, "made-up-wrong-token-7788")
	require.NoError(t, rw.stop())

	files := tree(t, s.data, s.root)
	for _, place := range []*setupPlace{s, wrong} {
		all := place.log.String() + strings.Join(place.answers, "\n")
		if place == s {
			all += files
		} else {
			all += tree(t, place.data, place.root)
		}
		for _, token := range []string{enginetest.MadeUpToken, "made-up-wrong-token-7788"} {
			for _, form := range forms(token) {
				assert.NotContains(t, all, form, "the token in the form %q is somewhere", form[:min(len(form), 12)])
			}
		}
		assert.NotContains(t, all, enginetest.MadeUpCredential)
	}

	record := filepath.Join(s.data, "setup.json")
	fi, err := os.Stat(record)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), fi.Mode().Perm(), "the record is private")
	raw, err := os.ReadFile(record)
	require.NoError(t, err)
	assert.Contains(t, string(raw), "arbor/s_1/api", "the record holds the spec")
	assert.NotContains(t, string(raw), "credential", "and no credential, not even the name of one")
	leftovers, _ := filepath.Glob(filepath.Join(s.data, ".setup*"))
	assert.Empty(t, leftovers, "the record is written whole and renamed, and nothing is left beside it")
	require.NoError(t, r.stop())
}

// A restart in the middle of a placement comes back placing and says it
// needs the credential, which is nowhere on disk: the same spec again, with a
// credential made now, begins it again over a root the daemon empties.
func TestARestartInTheMiddleOfPlacementWaitsForACredential(t *testing.T) {
	held, release := make(chan struct{}), make(chan struct{})
	var once, closed sync.Once
	s := newSetupPlace(t, func(enginetest.GitRequest) {
		once.Do(func() { close(held); <-release })
	}, nil, "")
	t.Cleanup(func() { closed.Do(func() { close(release) }) })
	r := s.start(t)
	a := r.put(t, s.spec())
	require.Equal(t, http.StatusAccepted, a.status, a.text)
	<-held
	assert.Equal(t, "placing", r.status(t).json["state"])
	require.NoError(t, r.stop(), "a stop ends a placement that is in flight")
	closed.Do(func() { close(release) })
	// what a daemon that was killed leaves: a clone with nothing checked out
	require.NoError(t, os.MkdirAll(filepath.Join(s.root, ".git"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(s.root, ".git", "partial"), []byte("half\n"), 0o644))

	r2 := s.start(t)
	st := r2.status(t)
	assert.Equal(t, "placing", st.json["state"], "the placement is not finished, and the daemon knows it: %s", st.text)
	assert.Equal(t, "credential", st.json["need"])
	res, _ := r2.mcpPost(t, r2.client)
	assert.Equal(t, http.StatusServiceUnavailable, res.StatusCode)
	assert.Equal(t, "placing", func() any {
		var m map[string]any
		_ = json.Unmarshal([]byte(r2.s.answers[len(r2.s.answers)-1]), &m)
		return m["state"]
	}())

	a = r2.put(t, s.spec())
	assert.Equal(t, http.StatusAccepted, a.status, a.text)
	r2.until(t, "ready")
	_, perr := os.Stat(filepath.Join(s.root, ".git", "partial"))
	assert.True(t, os.IsNotExist(perr), "what the earlier attempt left was taken away")
	assert.Equal(t, "arbor/s_1/api", enginetest.Git(t, s.root, "rev-parse", "--abbrev-ref", "HEAD"))
	require.NoError(t, r2.stop())
}

// A restart after the placement serves with no new call: the record and the
// tree are what the daemon starts from.
func TestARestartAfterPlacementServesWithoutASetup(t *testing.T) {
	s := newSetupPlace(t, nil, nil, "")
	r := s.start(t)
	r.ready(t)
	require.NoError(t, os.WriteFile(filepath.Join(s.root, "work.txt"), []byte("work in the tree\n"), 0o644))
	require.NoError(t, r.stop())

	r2 := s.start(t)
	st := r2.until(t, "ready")
	assert.Equal(t, "ref", st.json["opened_from"], "what the placement was is kept")
	assert.Equal(t, "arbor/s_1/api", st.json["branch"])
	session := r2.connect(t)
	out, refusedIt := calledMeta(t, session, "read", map[string]any{"path": "work.txt"}, nil)
	require.False(t, refusedIt, out)
	assert.Contains(t, out, "work in the tree")
	// the same spec again is the status, as before
	again := r2.put(t, s.spec())
	assert.Equal(t, http.StatusOK, again.status, again.text)
	diff := r2.put(t, s.spec(func(m map[string]any) { m["branch"] = "arbor/s_9/else" }))
	assert.Equal(t, http.StatusConflict, diff.status)
	require.NoError(t, r2.stop())
}

// A tree that holds anything and has no record is not the daemon's: it is
// not cloned over, not adopted, and nothing in it is touched.
func TestATreeWithNoRecordIsRefused(t *testing.T) {
	s := newSetupPlace(t, nil, nil, "")
	require.NoError(t, os.WriteFile(filepath.Join(s.root, "theirs.txt"), []byte("not the daemon's\n"), 0o644))
	r := s.start(t)
	a := r.put(t, s.spec())
	assert.Equal(t, http.StatusConflict, a.status, a.text)
	refused(t, a, "conflict.tree_exists")
	assert.Equal(t, "unplaced", r.status(t).json["state"])
	raw, err := os.ReadFile(filepath.Join(s.root, "theirs.txt"))
	require.NoError(t, err)
	assert.Equal(t, "not the daemon's\n", string(raw))
	assert.Empty(t, s.server.Sent())
	require.NoError(t, r.stop())
}

// A proof that fails leaves the daemon failed, with the daemon's own
// sentence, and the MCP route closed: nothing is served on a confinement
// that does not hold.
func TestAFailedProofLeavesMCPClosed(t *testing.T) {
	s := newSetupPlace(t, nil, nil, "")
	r := s.start(t)
	r.d.Attempt("do a thing that is made up for this test", "true")
	a := r.put(t, s.spec())
	require.Equal(t, http.StatusAccepted, a.status, a.text)
	failed := r.until(t, "failed")
	refusal, _ := failed.json["refusal"].(map[string]any)
	require.NotNil(t, refusal, failed.text)
	assert.Contains(t, refusal["reason"], "a command could do a thing that is made up for this test")
	assert.Contains(t, refusal["reason"], "does not hold")
	var ref = refused(t, answer{status: 0, text: mustJSON(t, refusal)}, refusal["code"].(string))
	assert.NotEmpty(t, ref.Next)

	res, text := r.mcpPost(t, r.client)
	assert.Equal(t, http.StatusServiceUnavailable, res.StatusCode, text)
	var body map[string]any
	require.NoError(t, json.Unmarshal([]byte(text), &body))
	assert.Equal(t, "failed", body["state"])
	save := postTo(t, r.client, r.endpoint+"/control/save", "", map[string]any{"reason": "x"})
	assert.Equal(t, http.StatusServiceUnavailable, save.status)
	refused(t, save, "unavailable.workspace_not_ready")
	require.NoError(t, r.stop())
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	require.NoError(t, err)
	return string(raw)
}

// A remote that refuses the credential is a failed placement that says what
// to do, leaves the root empty, and is begun again by the same spec with a
// credential the remote takes.
func TestAPlacementTheRemoteRefusesFailsAndIsRetriedBySetupAgain(t *testing.T) {
	s := newSetupPlace(t, nil, nil, "")
	r := s.start(t)
	for name, cred := range map[string]any{
		"a token the remote refuses": s.credential(func(c map[string]any) { c["token"] = "made-up-wrong-token-1234" }),
		"no credential":              nil,
	} {
		spec := s.spec(func(m map[string]any) {
			if cred == nil {
				delete(m, "credential")
			} else {
				m["credential"] = cred
			}
		})
		a := r.put(t, spec)
		require.Equal(t, http.StatusAccepted, a.status, "%s: %s", name, a.text)
		failed := r.until(t, "failed")
		refusal, _ := failed.json["refusal"].(map[string]any)
		require.NotNil(t, refusal, failed.text)
		assert.Equal(t, "needs.credential", refusal["code"], name)
		assert.NotContains(t, failed.text, "wrong-token", name)
		assert.Empty(t, rootEntries(t, s.root), "%s: a failed clone leaves the root empty", name)
		res, text := r.mcpPost(t, r.client)
		assert.Equal(t, http.StatusServiceUnavailable, res.StatusCode, text)
	}
	a := r.put(t, s.spec())
	require.Equal(t, http.StatusAccepted, a.status, "a failed placement is begun again by the spec: %s", a.text)
	r.until(t, "ready")
	require.NoError(t, r.stop())
}

// The spec's token_sha256 is the hash callers present from then on, in place
// of the start's, and is kept where the start's was: a restart keeps it.
func TestTheSetupTokenHashReplacesTheStartsAndSurvivesARestart(t *testing.T) {
	s := newSetupPlace(t, nil, nil, "")
	r := s.start(t)
	second := "wst_the-per-session-token-made-up"
	sum := sha256.Sum256([]byte(second))
	hash := hex.EncodeToString(sum[:])
	a := r.put(t, s.spec(func(m map[string]any) { m["token_sha256"] = hash }))
	require.Equal(t, http.StatusAccepted, a.status, a.text)
	assert.Equal(t, http.StatusUnauthorized, r.status(t).status, "the start's token no longer opens it")

	r.client = &http.Client{Transport: bearer{second}}
	r.until(t, "ready")
	raw, err := os.ReadFile(filepath.Join(s.data, "token.sha256"))
	require.NoError(t, err)
	assert.Equal(t, hash, strings.TrimSpace(string(raw)), "stored as the hash is today, and no token anywhere")
	assert.NotContains(t, tree(t, s.data), second)
	fi, err := os.Stat(filepath.Join(s.data, "token.sha256"))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), fi.Mode().Perm())
	// the same spec again, with the new token: the status
	assert.Equal(t, http.StatusOK, r.put(t, s.spec(func(m map[string]any) { m["token_sha256"] = hash })).status)
	// another hash with the same spec is no other spec: it rotates the token
	third := "wst_the-rotated-token-made-up"
	sum3 := sha256.Sum256([]byte(third))
	rot := r.put(t, s.spec(func(m map[string]any) { m["token_sha256"] = hex.EncodeToString(sum3[:]) }))
	assert.Equal(t, http.StatusOK, rot.status, rot.text)
	assert.Equal(t, http.StatusUnauthorized, r.status(t).status, "the token it was called with is gone")
	r.client = &http.Client{Transport: bearer{third}}
	assert.Equal(t, "ready", r.status(t).json["state"])
	require.NoError(t, r.stop())
	second = third

	r2 := s.start(t)
	r2.client = &http.Client{Transport: bearer{second}}
	r2.until(t, "ready")
	r2.client = &http.Client{Transport: bearer{s.token}}
	assert.Equal(t, http.StatusUnauthorized, r2.status(t).status, "the start's token is gone for good")
	require.NoError(t, r2.stop())
}

// GET /ping on a host that keeps a session by it never touches an engine
// that is not built, and says the daemon is busy while it places.
func TestPingIsBusyWhilePlacing(t *testing.T) {
	held, release := make(chan struct{}), make(chan struct{})
	var once, closed sync.Once
	s := newSetupPlace(t, func(enginetest.GitRequest) { once.Do(func() { close(held); <-release }) }, nil, "platform: agentcore\n")
	t.Cleanup(func() { closed.Do(func() { close(release) }) })
	token, err := daemon.NewToken(s.data, counted)
	require.NoError(t, err)
	d, err := daemon.New(context.Background(), s.cfg, s.deps)
	require.NoError(t, err)
	t.Cleanup(func() { d.Close(context.Background()) })
	srv := httptest.NewServer(d.Handler())
	t.Cleanup(srv.Close)
	r := &running{s: s, d: d, endpoint: srv.URL, client: &http.Client{Transport: bearer{token}}}

	status, _, body := ping(t, srv.URL)
	assert.Equal(t, http.StatusOK, status)
	assert.Equal(t, "Healthy", body["status"], "nothing is placing, and there is no engine to ask")

	a := r.put(t, s.spec())
	require.Equal(t, http.StatusAccepted, a.status, a.text)
	<-held
	_, _, body = ping(t, srv.URL)
	assert.Equal(t, "HealthyBusy", body["status"], "a placement is work: the host must not end the session for idleness")
	closed.Do(func() { close(release) })
	r.until(t, "ready")
	_, _, body = ping(t, srv.URL)
	assert.Equal(t, "Healthy", body["status"])
}

// The status long-polls: with ?wait it holds the answer until the state
// changes, and answers when it does; what it does not take is refused.
func TestTheStatusLongPollsUntilTheStateChanges(t *testing.T) {
	held, release := make(chan struct{}), make(chan struct{})
	var once, closed sync.Once
	s := newSetupPlace(t, func(enginetest.GitRequest) { once.Do(func() { close(held); <-release }) }, nil, "")
	t.Cleanup(func() { closed.Do(func() { close(release) }) })
	waiting := make(chan struct{}, 8)
	s.deps = daemon.WithStatusWaiting(s.deps, func() { waiting <- struct{}{} })
	r := s.start(t)
	require.Equal(t, http.StatusAccepted, r.put(t, s.spec()).status)
	<-held
	got := make(chan answer, 1)
	go func() {
		// not r.call: that asserts on the test's goroutine
		req, _ := http.NewRequest(http.MethodGet, r.endpoint+"/control/status?wait=25s", nil)
		res, err := r.client.Do(req)
		if err != nil {
			got <- answer{status: -1, text: err.Error()}
			return
		}
		defer res.Body.Close()
		text, _ := io.ReadAll(res.Body)
		a := answer{status: res.StatusCode, text: string(text)}
		_ = json.Unmarshal(text, &a.json)
		got <- a
	}()
	// the handler is waiting, and has not answered: the clone is held
	select {
	case <-waiting:
	case a := <-got:
		t.Fatalf("the status answered without waiting: %s", a.text)
	}
	select {
	case a := <-got:
		t.Fatalf("the status answered before the state changed: %s", a.text)
	default:
	}
	closed.Do(func() { close(release) })
	a := <-got
	require.Equal(t, http.StatusOK, a.status, a.text)
	assert.NotEqual(t, "placing", a.json["state"], "it woke on the change")
	r.until(t, "ready")
	// ready is a state with nothing to wait for: no wait is begun
	before := len(waiting)
	assert.Equal(t, "ready", r.call(t, http.MethodGet, "/control/status?wait=25s", nil).json["state"])
	assert.Equal(t, before, len(waiting))

	for name, tc := range map[string]struct{ method, path string }{
		"a wait that is no time":  {http.MethodGet, "/control/status?wait=soon"},
		"a wait that is too long": {http.MethodGet, "/control/status?wait=26s"},
		"a wait that is negative": {http.MethodGet, "/control/status?wait=-1s"},
		"another query":           {http.MethodGet, "/control/status?token=x"},
		"a POST":                  {http.MethodPost, "/control/status"},
		"a GET of setup":          {http.MethodGet, "/control/setup"},
		"a query on setup":        {http.MethodPut, "/control/setup?wait=1s"},
	} {
		a := r.call(t, tc.method, tc.path, map[string]any{})
		assert.Contains(t, []int{http.StatusBadRequest, http.StatusMethodNotAllowed}, a.status, "%s: %s", name, a.text)
		refused(t, a, "req.invalid.params")
	}
	require.NoError(t, r.stop())
}

// A save before the workspace is ready is refused, with the state in the
// refusal's words, and nothing is touched.
func TestASaveBeforeReadyIsRefused(t *testing.T) {
	s := newSetupPlace(t, nil, nil, "")
	r := s.start(t)
	a := postTo(t, r.client, r.endpoint+"/control/save", "", map[string]any{"reason": "x"})
	assert.Equal(t, http.StatusServiceUnavailable, a.status, a.text)
	ref := refused(t, a, "unavailable.workspace_not_ready")
	assert.Contains(t, ref.Next, "/control/status")
	assert.Empty(t, s.server.Sent())
	require.NoError(t, r.stop())
}

// A workspace whose configuration is placed already is ready, and takes no
// setup.
func TestAWorkspaceThatIsPlacedAlreadyIsReadyAndTakesNoSetup(t *testing.T) {
	p := newPlace(t)
	base, token := p.startWith(t, "")
	client := &http.Client{Transport: bearer{token}}
	rr := &running{s: &setupPlace{place: p}, endpoint: base, client: client}
	st := rr.status(t)
	assert.Equal(t, http.StatusOK, st.status, st.text)
	assert.Equal(t, "ready", st.json["state"])
	a := rr.put(t, map[string]any{"version": 1})
	assert.Equal(t, http.StatusConflict, a.status, a.text)
	refused(t, a, "conflict.setup_not_taken")
	// and it waits for nothing
	assert.Equal(t, "ready", rr.call(t, http.MethodGet, "/control/status?wait=25s", nil).json["state"])
}

// Under setup: first_call the spec supplies the git remote and the author,
// and a configuration that names either is a fault; so is a confinement that
// is none, which a caller's credential is refused with.
func TestTheConfigurationUnderSetupTakesNoGitOrAuthor(t *testing.T) {
	p := newPlace(t)
	raw := func(setup, extra string) []byte {
		return []byte(fmt.Sprintf("root: %s\ndata: %s\nlisten: 127.0.0.1:7443\nsandbox: bubblewrap\nsetup: %s\n%s", p.root, p.data, setup, extra))
	}
	cfg, err := daemon.ParseConfig(raw("first_call", ""))
	require.NoError(t, err)
	assert.Equal(t, daemon.SetupFirstCall, cfg.Setup)

	for name, tc := range map[string]struct{ setup, extra, said, why string }{
		"a git block":      {"first_call", "git:\n  remote: https://example.invalid/app.git\n", "git:", "spec"},
		"a git setting":    {"first_call", "git: {push: none}\n", "git:", "spec"},
		"an author":        {"first_call", "author: {name: A, email: a@b.test}\n", "author:", "spec"},
		"setup of another": {"later", "", "setup:", "first_call"},
	} {
		_, err := daemon.ParseConfig(raw(tc.setup, tc.extra))
		require.Error(t, err, name)
		assert.Contains(t, err.Error(), tc.said, name)
		assert.Contains(t, err.Error(), tc.why, "%s: it says what is meant", name)
	}
	_, err = daemon.ParseConfig([]byte(fmt.Sprintf("root: %s\ndata: %s\nlisten: 127.0.0.1:7443\nsandbox: none\nsetup: first_call\n", p.root, p.data)))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "setup:")
	assert.Contains(t, err.Error(), "sandbox: none")

	// without setup nothing changes: the author is required as before
	_, err = daemon.ParseConfig([]byte(fmt.Sprintf("root: %s\ndata: %s\nlisten: 127.0.0.1:7443\nsandbox: none\n", p.root, p.data)))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "author:")
}

// What a rebuilt workspace has: a host that was lost is built again from the
// remote alone, and the branch the last save pushed is where it opens, with
// the work in it. `workspace` says so, and what never travels.
// opening is a spec that resumes the branch the remote has, if it has one.
func opening(m map[string]any) { m["existing_branch"] = "open" }

func TestAnEmptyVolumeIsRebuiltFromTheSavedBranch(t *testing.T) {
	s := newSetupPlace(t, nil, nil, "")
	r := s.start(t)
	r.ready(t)
	writeNote(t, s.root, "notes.txt")
	a := postTo(t, r.client, r.endpoint+"/control/save", "", map[string]any{"reason": "the host is stopping", "credential": s.credential(func(c map[string]any) { c["operations"] = []any{"git_push"} })})
	require.Equal(t, http.StatusOK, a.status, a.text)
	saved := enginetest.Git(t, s.root, "rev-parse", "HEAD")
	require.NoError(t, r.stop())

	// a new host: nothing of the old one but the remote
	n := newSetupPlace(t, nil, s, "")
	n.clock = s.clock
	n.deps.Clock = s.clock
	rn := n.start(t)
	st := rn.put(t, n.spec(opening))
	require.Equal(t, http.StatusAccepted, st.status, st.text)
	ready := rn.until(t, "ready")
	assert.Equal(t, "remote_branch", ready.json["opened_from"])
	raw, err := os.ReadFile(filepath.Join(n.root, "notes.txt"))
	require.NoError(t, err)
	assert.Equal(t, "made up notes.txt\n", string(raw), "the saved work is in the tree")
	assert.Equal(t, saved, enginetest.Git(t, n.root, "rev-parse", "HEAD"))
	assert.Empty(t, enginetest.Git(t, n.root, "status", "--porcelain"))

	ws := workspaceOf(t, rn.connect(t))
	restored, _ := ws["restored"].(map[string]any)
	require.NotNil(t, restored, "a workspace rebuilt from a save says so: %v", ws)
	assert.Equal(t, "arbor/s_1/api", restored["from"])
	assert.Equal(t, saved, restored["at"])
	assert.Equal(t, enginetest.T0.UTC().Format(time.RFC3339), restored["saved_at"], "when the saved commit was made, by the daemon's clock")
	said := strings.ToLower(fmt.Sprint(restored["not_restored"]))
	for _, class := range []string{"ignored", "snapshot", "process", "call id"} {
		assert.Contains(t, said, class)
	}
	for _, class := range engine.SaveNeverTravels() {
		assert.Contains(t, fmt.Sprint(restored["not_restored"]), class, "the save's own list")
	}
	require.NoError(t, rn.stop())

	// and the host that comes back after a restart still says it
	n2 := n.start(t)
	n2.until(t, "ready")
	again := workspaceOf(t, n2.connect(t))
	assert.NotNil(t, again["restored"], "a restart does not make the workspace a fresh one")
	require.NoError(t, n2.stop())
}

// The checker told that a server's workspace is not placed says so, with the
// state, and does not call it unreachable; once the workspace is ready it
// runs, and the workspace result it checks may carry `restored`.
func TestTheCheckerSaysNotReadyAndNotUnreachable(t *testing.T) {
	s := newSetupPlace(t, nil, nil, "")
	r := s.start(t)
	opts := conformance.Options{Endpoint: r.endpoint, Scratch: ".conformance-setup", ID: "test", Version: "test", HTTPClient: r.client, Only: []string{"ToolsAreDeclared"}}
	_, err := conformance.Run(context.Background(), opts)
	require.Error(t, err)
	assert.ErrorIs(t, err, conformance.ErrNotReady)
	assert.NotErrorIs(t, err, conformance.ErrUnreachable)
	assert.Contains(t, err.Error(), "unplaced")

	// an endpoint that is no workspace at all is unreachable, as before
	dead := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(dead.Close)
	opts.Endpoint = dead.URL
	_, err = conformance.Run(context.Background(), opts)
	assert.ErrorIs(t, err, conformance.ErrUnreachable)
	assert.NotErrorIs(t, err, conformance.ErrNotReady)

	// and once it is placed, the checker runs against it and its result fits
	r.ready(t)
	opts.Endpoint = r.endpoint
	opts.Only = []string{"ToolsAreDeclared", "ResultsFitTheirSchema", "ListingIsWithinBudget"}
	report, err := conformance.Run(context.Background(), opts)
	require.NoError(t, err)
	for _, check := range report.Checks {
		assert.NotEqual(t, conformance.Failed, check.Status, "%s: %v", check.Name, check.Failures)
	}
	require.NoError(t, r.stop())
}

// ---- the review of the first build ----------------------------------------------------------

// A restart brings the start's token hash back, as a start script does on every
// start; the record of an accepted setup is the authority, and the session's
// token is the one that opens the daemon.
func TestARestartReappliesTheTokenHashOfTheAcceptedSetup(t *testing.T) {
	s := newSetupPlace(t, nil, nil, "")
	r := s.start(t)
	session := "wst_the-per-session-token-made-up"
	sum := sha256.Sum256([]byte(session))
	r.put(t, s.spec(func(m map[string]any) { m["token_sha256"] = hex.EncodeToString(sum[:]) }))
	r.client = &http.Client{Transport: bearer{session}}
	r.until(t, "ready")
	require.NoError(t, r.stop())

	// what start.sh does at every start
	start := sha256.Sum256([]byte(s.token))
	require.NoError(t, os.WriteFile(filepath.Join(s.data, "token.sha256"), []byte(hex.EncodeToString(start[:])+"\n"), 0o600))

	r2 := s.start(t)
	r2.client = &http.Client{Transport: bearer{session}}
	r2.until(t, "ready")
	r2.client = &http.Client{Transport: bearer{s.token}}
	assert.Equal(t, http.StatusUnauthorized, r2.status(t).status, "the start's token does not open a workspace whose setup took another")
	raw, err := os.ReadFile(filepath.Join(s.data, "token.sha256"))
	require.NoError(t, err)
	assert.Equal(t, hex.EncodeToString(sum[:]), strings.TrimSpace(string(raw)), "and the file says the session's")
	require.NoError(t, r2.stop())
}

// A spec is checked whole before anything is done, what the engine will
// refuse included: one that would fail only after the clone is refused at the
// call, with the old token still opening the daemon.
func TestASpecTheEngineWouldRefuseIsRefusedBeforeAnythingIsDone(t *testing.T) {
	s := newSetupPlace(t, nil, nil, "")
	r := s.start(t)
	sum := sha256.Sum256([]byte("wst_another-made-up"))
	a := r.put(t, s.spec(func(m map[string]any) {
		m["limits"] = map[string]any{"shell": map[string]any{"kill_after": "700s", "max_timeout": "600s"}}
		m["token_sha256"] = hex.EncodeToString(sum[:])
	}))
	assert.Equal(t, http.StatusBadRequest, a.status, a.text)
	ref := refused(t, a, "req.invalid.params")
	assert.Contains(t, fmt.Sprint(ref.Details["field"]), "limits.shell")
	assert.Equal(t, "unplaced", r.status(t).json["state"], "the start's token still opens it, and nothing began")
	assert.Empty(t, rootEntries(t, s.root))
	assert.Empty(t, s.server.Sent())
	_, err := os.Stat(filepath.Join(s.data, "setup.json"))
	assert.True(t, os.IsNotExist(err))
	require.NoError(t, r.stop())
}

// No tool has run before the workspace was ready, so no work can be lost: a
// different spec is taken until then, and the root the daemon made is placed
// again. Once it has been ready, it is refused.
func TestADifferentSetupBeforeTheWorkspaceWasReadyIsTaken(t *testing.T) {
	s := newSetupPlace(t, nil, nil, "")
	r := s.start(t)
	r.d.Attempt("do a thing that is made up for this test", "true")
	require.Equal(t, http.StatusAccepted, r.put(t, s.spec()).status)
	r.until(t, "failed")
	// the proof failed, over a clone that is there: another branch is taken
	a := r.put(t, s.spec(func(m map[string]any) { m["branch"] = "arbor/s_2/other" }))
	assert.Equal(t, http.StatusAccepted, a.status, "it is taken, not 409: %s", a.text)
	again := r.until(t, "failed")
	assert.Equal(t, "arbor/s_2/other", again.json["branch"])
	assert.Equal(t, "arbor/s_2/other", enginetest.Git(t, s.root, "rev-parse", "--abbrev-ref", "HEAD"), "the root was placed again")
	require.NoError(t, r.stop())

	// and after a clone that failed
	w := newSetupPlace(t, nil, nil, "")
	rw := w.start(t)
	bad := w.spec(func(m map[string]any) {
		m["credential"] = w.credential(func(c map[string]any) { c["token"] = "made-up-wrong-token-4321" })
	})
	require.Equal(t, http.StatusAccepted, rw.put(t, bad).status)
	rw.until(t, "failed")
	b := rw.put(t, w.spec(func(m map[string]any) { m["branch"] = "arbor/s_3/third" }))
	assert.Equal(t, http.StatusAccepted, b.status, b.text)
	ready := rw.until(t, "ready")
	assert.Equal(t, "arbor/s_3/third", ready.json["branch"])
	// ready once, and now another spec is refused, even after a restart
	assert.Equal(t, http.StatusConflict, rw.put(t, w.spec()).status)
	require.NoError(t, rw.stop())
	rw2 := w.start(t)
	rw2.until(t, "ready")
	assert.Equal(t, http.StatusConflict, rw2.put(t, w.spec()).status, "a workspace that was ready is not placed again")
	require.NoError(t, rw2.stop())
}

// The words of a branch the remote already had claim no more than that: the
// tree opened at the head of the remote's branch of this name.
func TestTheListingAndTheResultSayOnlyThatTheRemoteHadTheBranch(t *testing.T) {
	s := newSetupPlace(t, nil, nil, "")
	r := s.start(t)
	r.ready(t)
	writeNote(t, s.root, "notes.txt")
	a := postTo(t, r.client, r.endpoint+"/control/save", "", map[string]any{"reason": "x", "credential": s.credential(func(c map[string]any) { c["operations"] = []any{"git_push"} })})
	require.Equal(t, http.StatusOK, a.status, a.text)
	require.NoError(t, r.stop())
	n := newSetupPlace(t, nil, s, "")
	n.clock = s.clock
	n.deps.Clock = s.clock
	rn := n.start(t)
	rn.ready(t, opening)
	session := rn.connect(t)
	tools, err := session.ListTools(context.Background(), nil)
	require.NoError(t, err)
	for _, tl := range tools.Tools {
		if tl.Name != "workspace" {
			continue
		}
		assert.Contains(t, tl.Description, "opened at the head of the remote's branch of this name")
		for _, claim := range []string{"earlier host", "built again", "rebuilt"} {
			assert.NotContains(t, tl.Description, claim)
		}
		raw, _ := json.Marshal(tl.OutputSchema)
		for _, claim := range []string{"earlier host", "built again", "rebuilt"} {
			assert.NotContains(t, string(raw), claim, "the schema's own words")
		}
	}
	ws := workspaceOf(t, session)
	restored, _ := ws["restored"].(map[string]any)
	require.NotNil(t, restored)
	assert.Equal(t, "arbor/s_1/api", restored["from"])
	assert.Equal(t, enginetest.Git(t, n.root, "rev-parse", "HEAD"), restored["at"])
	require.NoError(t, rn.stop())
}

// The record is written before the token is swapped: a record that cannot be
// written is a refusal with the old token still the one that opens the daemon.
func TestAFailedRecordWriteLeavesTheOldTokenWorking(t *testing.T) {
	s := newSetupPlace(t, nil, nil, "")
	failed := false
	s.deps = daemon.WithFailingRecord(s.deps, func() error {
		if !failed {
			failed = true
			return errors.New("the disk is full")
		}
		return nil
	})
	r := s.start(t)
	sum := sha256.Sum256([]byte("wst_another-made-up"))
	spec := s.spec(func(m map[string]any) { m["token_sha256"] = hex.EncodeToString(sum[:]) })
	a := r.put(t, spec)
	assert.Equal(t, http.StatusInternalServerError, a.status, a.text)
	refused(t, a, "internal")
	assert.Equal(t, http.StatusOK, r.status(t).status, "the start's token still opens it")
	assert.Equal(t, "unplaced", r.status(t).json["state"])
	assert.Empty(t, s.server.Sent())
	raw, err := os.ReadFile(filepath.Join(s.data, "token.sha256"))
	require.NoError(t, err)
	start := sha256.Sum256([]byte(s.token))
	assert.Equal(t, hex.EncodeToString(start[:]), strings.TrimSpace(string(raw)))
	// and the same call again, the disk better, is taken
	assert.Equal(t, http.StatusAccepted, r.put(t, spec).status)
	r.client = &http.Client{Transport: bearer{"wst_another-made-up"}}
	r.until(t, "ready")
	require.NoError(t, r.stop())
}

// What the daemon empties is the root it made: a root that is another
// volume's, mounted where the record says the clone began, is not emptied.
func TestARootThatIsNotTheOneTheRecordNamesIsNotEmptied(t *testing.T) {
	held, release := make(chan struct{}), make(chan struct{})
	var once, closed sync.Once
	s := newSetupPlace(t, func(enginetest.GitRequest) { once.Do(func() { close(held); <-release }) }, nil, "")
	t.Cleanup(func() { closed.Do(func() { close(release) }) })
	r := s.start(t)
	require.Equal(t, http.StatusAccepted, r.put(t, s.spec()).status)
	<-held
	require.NoError(t, r.stop())
	closed.Do(func() { close(release) })

	// another volume, with someone's files on it, where the root was
	require.NoError(t, os.Rename(s.root, s.root+".old"))
	require.NoError(t, os.MkdirAll(s.root, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(s.root, "theirs.txt"), []byte("not the daemon's\n"), 0o644))
	r2 := s.start(t)
	a := r2.put(t, s.spec())
	assert.Equal(t, http.StatusConflict, a.status, a.text)
	refused(t, a, "conflict.tree_exists")
	raw, err := os.ReadFile(filepath.Join(s.root, "theirs.txt"))
	require.NoError(t, err)
	assert.Equal(t, "not the daemon's\n", string(raw))
	require.NoError(t, r2.stop())
}

// A tree an earlier run placed is adopted only if it is the spec's: its origin
// is the remote and the branch is there. A tree that is another repository's
// is refused, and the workspace is not served.
func TestATreeThatIsNotTheSpecsIsNotAdopted(t *testing.T) {
	s := newSetupPlace(t, nil, nil, "")
	r := s.start(t)
	r.ready(t)
	require.NoError(t, r.stop())
	enginetest.Git(t, s.root, "remote", "set-url", "origin", "https://elsewhere.invalid/other.git")

	r2 := s.start(t)
	failed := r2.until(t, "failed")
	refusal, _ := failed.json["refusal"].(map[string]any)
	require.NotNil(t, refusal, failed.text)
	assert.Equal(t, "conflict.tree_exists", refusal["code"])
	res, _ := r2.mcpPost(t, r2.client)
	assert.Equal(t, http.StatusServiceUnavailable, res.StatusCode)
	require.NoError(t, r2.stop())

	// and a tree the daemon did not make, with a record naming it, is no tree of its own
	other := newSetupPlace(t, nil, nil, "")
	rr := other.start(t)
	rr.ready(t)
	require.NoError(t, rr.stop())
	require.NoError(t, os.Remove(filepath.Join(other.root, ".git", "workspace-setup")))
	r3 := other.start(t)
	f3 := r3.until(t, "failed")
	assert.Equal(t, "conflict.tree_exists", f3.json["refusal"].(map[string]any)["code"], "the clone's marker is gone: it is not the daemon's")
	require.NoError(t, r3.stop())
}

// An empty list of hosts is a list: the spec's `allow: []` is what a restart
// finds as well, and not the image's own list.
func TestAnEmptyAllowSurvivesARestart(t *testing.T) {
	s := newSetupPlace(t, nil, nil, "allow: [registry.example.test]\n")
	r := s.start(t)
	r.ready(t, func(m map[string]any) { m["allow"] = []any{} })
	hosts := func(r *running) string {
		ws := workspaceOf(t, r.connect(t))
		conf, _ := ws["confinement"].(map[string]any)
		return fmt.Sprint(conf["hosts"])
	}
	assert.Equal(t, "[]", hosts(r))
	require.NoError(t, r.stop())
	r2 := s.start(t)
	r2.until(t, "ready")
	assert.Equal(t, "[]", hosts(r2), "the same egress after a restart")
	require.NoError(t, r2.stop())
}

// expiring is a context that ends as a deadline does, when the test says: a
// clone's time, with no wall clock in it.
type expiring struct {
	context.Context
	cancel  context.CancelFunc
	expired chan struct{}
	done    chan struct{}
}

func newExpiring(parent context.Context, expire <-chan struct{}) *expiring {
	ctx, cancel := context.WithCancel(parent)
	e := &expiring{Context: ctx, cancel: cancel, expired: make(chan struct{}), done: make(chan struct{})}
	go func() {
		select {
		case <-expire:
			close(e.expired)
			cancel()
		case <-ctx.Done():
		}
	}()
	return e
}

func (e *expiring) Err() error {
	select {
	case <-e.expired:
		return context.DeadlineExceeded
	default:
		return e.Context.Err()
	}
}

// A clone that does not finish in its time is the busy refusal, retryable, and
// not an internal failure. The remote has the request and holds it: the clone
// is in flight when its time ends.
func TestAClonePastItsTimeIsBusyAndRetryable(t *testing.T) {
	held, release, expire := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var once, closed sync.Once
	s := newSetupPlace(t, func(enginetest.GitRequest) { once.Do(func() { close(held); <-release }) }, nil, "")
	t.Cleanup(func() { closed.Do(func() { close(release) }) })
	s.deps = daemon.WithPlaceContext(s.deps, func(parent context.Context) (context.Context, context.CancelFunc) {
		e := newExpiring(parent, expire)
		return e, e.cancel
	})
	r := s.start(t)
	require.Equal(t, http.StatusAccepted, r.put(t, s.spec()).status)
	<-held // the remote has the clone's request, and does not answer
	assert.Equal(t, "placing", r.status(t).json["state"], "the clone is in flight")
	close(expire)
	failed := r.until(t, "failed")
	refusal, _ := failed.json["refusal"].(map[string]any)
	require.NotNil(t, refusal, failed.text)
	assert.Equal(t, "unavailable.busy", refusal["code"])
	assert.Equal(t, "yes", refusal["retry"])
	closed.Do(func() { close(release) })
	require.NoError(t, r.stop())
}

// The words of a failure are the daemon's own and say which part was wrong,
// never a value the caller sent: the status and the log hold no branch name.
func TestAFailedPlacementSaysNothingOfTheBranchItWasGiven(t *testing.T) {
	s := newSetupPlace(t, nil, nil, "")
	r := s.start(t)
	require.Equal(t, http.StatusAccepted, r.put(t, s.spec(func(m map[string]any) { m["branch"] = "bad~name" })).status)
	failed := r.until(t, "failed")
	assert.NotContains(t, mustJSON(t, failed.json["refusal"]), "bad~name", "the refusal says which part, and not its value")
	assert.NotContains(t, s.log.String(), "bad~name")
	require.NoError(t, r.stop())
}

// A ref that is a commit the clone does not hold is said as that, not as a
// remote with no default branch.
func TestARefTheRemoteDoesNotHaveIsSaidAsThat(t *testing.T) {
	s := newSetupPlace(t, nil, nil, "")
	r := s.start(t)
	require.Equal(t, http.StatusAccepted, r.put(t, s.spec(func(m map[string]any) { m["ref"] = strings.Repeat("ab", 20) })).status)
	failed := r.until(t, "failed")
	refusal, _ := failed.json["refusal"].(map[string]any)
	require.NotNil(t, refusal, failed.text)
	assert.Equal(t, "not_found.ref", refusal["code"])
	assert.NotContains(t, fmt.Sprint(refusal["reason"]), "default branch")
	assert.Equal(t, "ref", refusal["details"].(map[string]any)["field"])
	// and a branch that is the default branch, with a ref beside it, is refused
	a := r.put(t, s.spec(func(m map[string]any) { m["ref"] = "release-1"; m["branch"] = "main" }))
	assert.Equal(t, http.StatusAccepted, a.status, a.text)
	f2 := r.until(t, "failed")
	assert.Equal(t, "req.invalid.params", f2.json["refusal"].(map[string]any)["code"])
	assert.Equal(t, "branch", f2.json["refusal"].(map[string]any)["details"].(map[string]any)["field"])
	assert.Empty(t, rootEntries(t, s.root))
	require.NoError(t, r.stop())
}

// The words of a proof that failed say what is true of the workspace, which is
// served by nothing, and not that the daemon does not start.
func TestAFailedProofIsSaidOfTheWorkspaceAndNotOfTheStart(t *testing.T) {
	s := newSetupPlace(t, nil, nil, "")
	r := s.start(t)
	r.d.Attempt("do a thing that is made up for this test", "true")
	r.put(t, s.spec())
	failed := r.until(t, "failed")
	reason := fmt.Sprint(failed.json["refusal"].(map[string]any)["reason"])
	assert.Contains(t, reason, "the workspace is not served")
	assert.NotContains(t, reason, "does not start")
	require.NoError(t, r.stop())
}

// Many calls at once with one spec make one placement: one is begun and the
// rest are told the status.
func TestManySetupsAtOnceMakeOnePlacement(t *testing.T) {
	s := newSetupPlace(t, nil, nil, "")
	r := s.start(t)
	const n = 8
	statuses := make(chan int, n)
	body, err := json.Marshal(s.spec())
	require.NoError(t, err)
	for i := 0; i < n; i++ {
		go func() {
			req, _ := http.NewRequest(http.MethodPut, r.endpoint+"/control/setup", bytes.NewReader(body))
			res, err := r.client.Do(req)
			if err != nil {
				statuses <- -1
				return
			}
			res.Body.Close()
			statuses <- res.StatusCode
		}()
	}
	counts := map[int]int{}
	for i := 0; i < n; i++ {
		counts[<-statuses]++
	}
	assert.Equal(t, 1, counts[http.StatusAccepted], "%v", counts)
	assert.Equal(t, n-1, counts[http.StatusOK], "%v", counts)
	r.until(t, "ready")
	asks := 0
	for _, req := range s.server.Sent() {
		if strings.HasSuffix(req.Path, "/info/refs") && req.Authorization == "" {
			asks++
		}
	}
	assert.Equal(t, 1, asks, "one clone began")
	require.NoError(t, r.stop())
}

// A setup that comes while the proof is being made is the status, and another
// is refused: the placement is the one in flight.
func TestASetupDuringTheProofIsTheStatus(t *testing.T) {
	proving, release := make(chan struct{}), make(chan struct{})
	var once, closed sync.Once
	s := newSetupPlace(t, nil, nil, "")
	s.deps = daemon.WithProving(s.deps, func() { once.Do(func() { close(proving) }); <-release })
	t.Cleanup(func() { closed.Do(func() { close(release) }) })
	r := s.start(t)
	require.Equal(t, http.StatusAccepted, r.put(t, s.spec()).status)
	<-proving
	same := r.put(t, s.spec())
	assert.Equal(t, http.StatusOK, same.status, same.text)
	assert.Equal(t, "proving", same.json["state"])
	diff := r.put(t, s.spec(func(m map[string]any) { m["branch"] = "arbor/s_2/x" }))
	assert.Equal(t, http.StatusConflict, diff.status, diff.text)
	closed.Do(func() { close(release) })
	r.until(t, "ready")
	require.NoError(t, r.stop())
}

// In the form a deployment has it, with the remote as the spec names it and
// nothing rewritten: the credential is judged against the spec's remote before
// anything is dialled, and a clone of a remote whose certificate no one trusts
// fails as unreachable. The remote is a server on this machine: no name is looked
// up and no network is used.
func TestTheCredentialIsJudgedAgainstTheSpecsRemoteInProductionForm(t *testing.T) {
	var asked int
	var mu sync.Mutex
	tls := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { mu.Lock(); asked++; mu.Unlock() }))
	t.Cleanup(tls.Close)
	remote := tls.URL + "/app.git"
	s := newSetupPlace(t, nil, nil, "")
	s.deps = daemon.WithoutLoopbackRemote(s.deps)
	s.deps = daemon.WithPlaceContext(s.deps, func(parent context.Context) (context.Context, context.CancelFunc) {
		return context.WithTimeout(parent, 30*time.Second)
	})
	r := s.start(t)
	spec := func(change ...func(map[string]any)) map[string]any {
		return s.spec(append([]func(map[string]any){func(m map[string]any) { m["remote"] = remote }}, change...)...)
	}
	other := r.put(t, spec(func(m map[string]any) {
		m["credential"] = s.credential(func(c map[string]any) { c["remote"] = "https://other.invalid/app.git" })
	}))
	assert.Equal(t, http.StatusBadRequest, other.status, other.text)
	assert.Equal(t, "credential.remote", refused(t, other, "req.invalid.params").Details["field"])
	mu.Lock()
	assert.Zero(t, asked, "judged before anything was dialled")
	mu.Unlock()
	same := r.put(t, spec(func(m map[string]any) {
		m["credential"] = s.credential(func(c map[string]any) { c["remote"] = remote })
	}))
	require.Equal(t, http.StatusAccepted, same.status, same.text)
	failed := r.until(t, "failed")
	assert.Equal(t, "unavailable.remote", failed.json["refusal"].(map[string]any)["code"], "the spec's own https URL was tried, and its certificate is no one's")
	assert.Empty(t, s.server.Sent(), "the test's loopback server was not the one asked")
	require.NoError(t, r.stop())
}

// stubbed runs a deployment's start script as it would run in its image, in
// a directory of the test's own: the absolute paths the script uses are put under
// root, and every program that changes a machine is a stub that says it was
// called. Nothing of the machine it runs on is touched, whoever runs it.
func stubbed(t *testing.T, script string, env ...string) (out string, calls string, root string, err error) {
	t.Helper()
	root = enginetest.RealDir(t)
	raw, rerr := os.ReadFile(script)
	require.NoError(t, rerr)
	text := string(raw)
	for _, abs := range []string{"/var/lib/workspace", "/etc/workspace", "/srv/workspace", "/usr/local/bin/workspace", "/proc/sys", "/proc/self/status"} {
		text = strings.ReplaceAll(text, abs, root+abs)
	}
	require.NoError(t, os.MkdirAll(filepath.Join(root, "var/lib/workspace"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(root, "usr/local/bin"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(root, "proc/self"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(root, "etc/workspace/config"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(root, "proc/self/status"), []byte("CapEff:\t0\nSeccomp:\t0\nNoNewPrivs:\t0\n"), 0o644))
	bin := filepath.Join(root, "stubs")
	require.NoError(t, os.MkdirAll(bin, 0o755))
	log := filepath.Join(root, "calls.log")
	stub := func(name, body string) {
		require.NoError(t, os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/bash\necho \""+name+" $*\" >> "+log+"\n"+body+"\n"), 0o755))
	}
	for _, name := range []string{"mount", "install", "chown", "git", "aws", "sed", "id"} {
		body := "exit 0"
		switch name {
		case "id":
			body = "echo 1000"
		case "aws":
			body = `echo "$AWS_STUB_OUT"`
		}
		stub(name, body)
	}
	// what runs a program as another user runs it as this one; the daemon is a recorder
	stub("setpriv", `while [[ "$1" == --* ]]; do shift; done; exec "$@"`)
	require.NoError(t, os.WriteFile(filepath.Join(root, "usr/local/bin/workspace"), []byte("#!/bin/bash\necho \"workspace $*\" >> "+log+"\n"), 0o755))
	path := filepath.Join(root, "start.sh")
	require.NoError(t, os.WriteFile(path, []byte(text), 0o755))
	cmd := exec.Command("bash", path)
	cmd.Env = append([]string{"PATH=" + bin + ":/usr/bin:/bin", "HOME=" + root}, env...)
	got, err := cmd.CombinedOutput()
	called, _ := os.ReadFile(log)
	return string(got), string(called), root, err
}

// Under first_call the start scripts place nothing, and a variable that would
// have placed something is refused, so that a deployer is not left believing a
// clone happens. They run in a directory of the test's own, with stubs for what
// would change a machine.
func TestTheStartScriptsRefuseWhatFirstCallWouldIgnore(t *testing.T) {
	hash := strings.Repeat("a", 64)
	for _, script := range []string{"../deploy/docker/start.sh", "../deploy/agentcore/start.sh"} {
		names := []string{"WORKSPACE_REMOTE", "WORKSPACE_BRANCH", "WORKSPACE_GIT_SECRET"}
		if strings.Contains(script, "agentcore") {
			// the image reads no secret now: the name of one is refused too
			names = append(names, "WORKSPACE_TOKEN_HASH_SECRET")
		}
		for _, name := range names {
			out, calls, _, err := stubbed(t, script, "WORKSPACE_SETUP=first_call", "WORKSPACE_TOKEN_HASH="+hash, name+"=made-up")
			require.Error(t, err, "%s %s: %s", script, name, out)
			assert.Contains(t, out, name+" is set", "%s %s: %s", script, name, out)
			assert.NotContains(t, calls, "workspace serve", "%s %s: the daemon was not started", script, name)
		}
	}
}

// And with none of them, under first_call, they put the token's hash in place,
// clone nothing and start the daemon on the configuration that has no repository.
func TestTheStartScriptsPlaceNothingUnderFirstCall(t *testing.T) {
	hash := strings.Repeat("b", 64)
	for script, cfg := range map[string]string{
		"../deploy/docker/start.sh":    "etc/workspace/workspace.setup.yaml",
		"../deploy/agentcore/start.sh": "etc/workspace/config/workspace.setup.yaml",
	} {
		env := []string{"WORKSPACE_SETUP=first_call", "WORKSPACE_TOKEN_HASH=" + hash}
		out, calls, root, err := stubbed(t, script, env...)
		require.NoError(t, err, "%s: %s", script, out)
		assert.Contains(t, calls, "workspace serve --config "+filepath.Join(root, cfg), "%s: %s", script, calls)
		assert.NotContains(t, calls, "git ", "%s: nothing is cloned", script)
		assert.NotContains(t, calls, "clone", script)
		got, rerr := os.ReadFile(filepath.Join(root, "var/lib/workspace/token.sha256"))
		require.NoError(t, rerr)
		assert.Equal(t, hash, strings.TrimSpace(string(got)))
		_, serr := os.Stat(filepath.Join(root, "srv/workspace/app/.git"))
		assert.True(t, os.IsNotExist(serr), "%s: no repository is made", script)
	}
	_, _, _, err := stubbed(t, "../deploy/docker/start.sh", "WORKSPACE_SETUP=sometimes", "WORKSPACE_TOKEN_HASH="+hash)
	assert.Error(t, err, "a value that is neither is refused")
}

// ---- the second review ------------------------------------------------------------------------

// The record says the workspace was ready before its route opens: a record that
// cannot say it fails the placement, and no tool can run on a workspace the record
// does not say was ready.
func TestAWorkspaceTheRecordCannotSayIsReadyIsNotServed(t *testing.T) {
	s := newSetupPlace(t, nil, nil, "")
	writes := 0
	s.deps = daemon.WithFailingRecord(s.deps, func() error {
		writes++
		if writes == 3 { // the placing, the placed, and then the one that says ready
			return errors.New("the disk is full")
		}
		return nil
	})
	r := s.start(t)
	require.Equal(t, http.StatusAccepted, r.put(t, s.spec()).status)
	failed := r.until(t, "failed")
	assert.Equal(t, "internal", failed.json["refusal"].(map[string]any)["code"])
	res, text := r.mcpPost(t, r.client)
	assert.Equal(t, http.StatusServiceUnavailable, res.StatusCode, "the route never opened: %s", text)
	// the same spec again, the disk better, serves, and the record says so
	require.Equal(t, http.StatusAccepted, r.put(t, s.spec()).status)
	r.until(t, "ready")
	raw, err := os.ReadFile(filepath.Join(s.data, "setup.json"))
	require.NoError(t, err)
	assert.Contains(t, string(raw), `"ever_ready":true`)
	require.NoError(t, r.stop())
}

// What may be emptied is a clone the record names, at any point of its making:
// only .git, or the marker. Contents an operator put in the root are not, and
// a different spec does not change that.
func TestOnlyACloneTheRecordNamesIsEmptiedWhateverTheSpec(t *testing.T) {
	dataOf := map[string]string{}
	// a crash after the clone and before the checkout (only .git), and one in
	// the middle of the checkout (the marker, and some files): both are placed again
	for name, shape := range map[string]func(root string){
		"only .git": func(root string) {
			require.NoError(t, os.MkdirAll(filepath.Join(root, ".git"), 0o755))
			require.NoError(t, os.WriteFile(filepath.Join(root, ".git", "partial"), []byte("x\n"), 0o644))
		},
		"the marker and part of a checkout": func(root string) {
			require.NoError(t, os.MkdirAll(filepath.Join(root, ".git"), 0o755))
			require.NoError(t, os.WriteFile(filepath.Join(root, ".git", "workspace-setup"), []byte(placementOf(t, dataOf[root])+"\n"), 0o600))
			require.NoError(t, os.WriteFile(filepath.Join(root, "calc.go"), []byte("half\n"), 0o644))
		},
	} {
		held, release := make(chan struct{}), make(chan struct{})
		var once, closed sync.Once
		s := newSetupPlace(t, func(enginetest.GitRequest) { once.Do(func() { close(held); <-release }) }, nil, "")
		r := s.start(t)
		require.Equal(t, http.StatusAccepted, r.put(t, s.spec()).status, name)
		<-held
		require.NoError(t, r.stop(), name)
		closed.Do(func() { close(release) })
		dataOf[s.root] = s.data
		shape(s.root)
		r2 := s.start(t)
		// another spec, as the embedder may send before the workspace was ever ready
		a := r2.put(t, s.spec(func(m map[string]any) { m["branch"] = "arbor/s_2/again" }))
		assert.Equal(t, http.StatusAccepted, a.status, "%s: %s", name, a.text)
		r2.until(t, "ready")
		assert.Equal(t, "arbor/s_2/again", enginetest.Git(t, s.root, "rev-parse", "--abbrev-ref", "HEAD"), name)
		require.NoError(t, r2.stop(), name)
	}

	// contents an operator put there, in the root the record names, are not the
	// daemon's, and a different spec does not make them so
	s := newSetupPlace(t, nil, nil, "")
	r := s.start(t)
	r.d.Attempt("do a thing that is made up for this test", "true")
	require.Equal(t, http.StatusAccepted, r.put(t, s.spec()).status)
	r.until(t, "failed")
	require.NoError(t, os.Remove(filepath.Join(s.root, ".git", "workspace-setup")))
	require.NoError(t, os.WriteFile(filepath.Join(s.root, "theirs.txt"), []byte("not the daemon's\n"), 0o644))
	a := r.put(t, s.spec(func(m map[string]any) { m["branch"] = "arbor/s_2/other" }))
	assert.Equal(t, http.StatusConflict, a.status, a.text)
	refused(t, a, "conflict.tree_exists")
	_, err := os.Stat(filepath.Join(s.root, "theirs.txt"))
	assert.NoError(t, err, "nothing was touched")
	require.NoError(t, r.stop())
}

// A placement an earlier run made, found at the start and not yet proved, is
// work in flight: a different spec is refused and the same one is the status,
// and no second builder is begun. Served by the handler alone, the proof of an
// adopted placement does not begin, and the window stays open.
func TestAnAdoptedPlacementNotYetProvedIsWorkInFlight(t *testing.T) {
	s := newSetupPlace(t, nil, nil, "")
	r := s.start(t)
	r.ready(t)
	require.NoError(t, r.stop())

	token := s.token
	d, err := daemon.New(context.Background(), s.cfg, s.deps)
	require.NoError(t, err)
	t.Cleanup(func() { d.Close(context.Background()) })
	srv := httptest.NewServer(d.Handler())
	t.Cleanup(srv.Close)
	r2 := &running{s: s, d: d, endpoint: srv.URL, client: &http.Client{Transport: bearer{token}}}
	assert.Equal(t, "proving", r2.status(t).json["state"])
	diff := r2.put(t, s.spec(func(m map[string]any) { m["branch"] = "arbor/s_2/x" }))
	assert.Equal(t, http.StatusConflict, diff.status, diff.text)
	same := r2.put(t, s.spec())
	assert.Equal(t, http.StatusOK, same.status, same.text)
	assert.Equal(t, "proving", same.json["state"])
	assert.Empty(t, enginetest.Git(t, s.root, "status", "--porcelain"), "the tree was not touched")
}

// The branch the remote already has is opened only where the spec says so.
func TestAnExistingBranchIsRefusedUnlessTheSpecOpensIt(t *testing.T) {
	s := newSetupPlace(t, nil, nil, "")
	r := s.start(t)
	r.ready(t)
	writeNote(t, s.root, "notes.txt")
	a := postTo(t, r.client, r.endpoint+"/control/save", "", map[string]any{"reason": "x", "credential": s.credential(func(c map[string]any) { c["operations"] = []any{"git_push"} })})
	require.Equal(t, http.StatusOK, a.status, a.text)
	require.NoError(t, r.stop())

	// the default: refused, saying what to send
	n := newSetupPlace(t, nil, s, "")
	n.clock = s.clock
	n.deps.Clock = s.clock
	rn := n.start(t)
	require.Equal(t, http.StatusAccepted, rn.put(t, n.spec()).status)
	failed := rn.until(t, "failed")
	refusal := failed.json["refusal"].(map[string]any)
	assert.Equal(t, "conflict.branch_exists", refusal["code"])
	assert.Contains(t, fmt.Sprint(refusal["next"]), `existing_branch: "open"`)
	assert.Empty(t, rootEntries(t, n.root))
	// open: it opens at the head, and says so
	require.Equal(t, http.StatusAccepted, rn.put(t, n.spec(opening)).status)
	ready := rn.until(t, "ready")
	assert.Equal(t, "remote_branch", ready.json["opened_from"])
	require.NoError(t, rn.stop())

	// open, and the remote has no such branch: it begins at the ref, as new, with no `restored`
	f := newSetupPlace(t, nil, nil, "")
	rf := f.start(t)
	rf.ready(t, opening)
	assert.NotContains(t, workspaceOf(t, rf.connect(t)), "restored")
	assert.Equal(t, "ref", rf.status(t).json["opened_from"])
	// and it is an instruction for a placement, no part of the spec's identity: the same
	// spec without it is the status of the workspace that is there
	same := rf.put(t, f.spec())
	assert.Equal(t, http.StatusOK, same.status, same.text)
	bad := rf.put(t, f.spec(func(m map[string]any) { m["existing_branch"] = "maybe" }))
	assert.Equal(t, "existing_branch", refused(t, bad, "req.invalid.params").Details["field"])
	require.NoError(t, rf.stop())
}

// A rotation of the token is the same spec with another hash, made with the
// token that opens the daemon now: before the workspace is ready and after it.
func TestTheSameSpecWithAnotherTokenHashRotatesTheToken(t *testing.T) {
	held, release := make(chan struct{}), make(chan struct{})
	var once, closed sync.Once
	s := newSetupPlace(t, func(enginetest.GitRequest) { once.Do(func() { close(held); <-release }) }, nil, "")
	t.Cleanup(func() { closed.Do(func() { close(release) }) })
	r := s.start(t)
	hashOf := func(tok string) string { sum := sha256.Sum256([]byte(tok)); return hex.EncodeToString(sum[:]) }
	require.Equal(t, http.StatusAccepted, r.put(t, s.spec(func(m map[string]any) { m["token_sha256"] = hashOf("wst_one") })).status)
	<-held
	r.client = &http.Client{Transport: bearer{"wst_one"}}
	// while it is being placed
	a := r.put(t, s.spec(func(m map[string]any) { m["token_sha256"] = hashOf("wst_two") }))
	assert.Equal(t, http.StatusOK, a.status, a.text)
	r.client = &http.Client{Transport: bearer{"wst_two"}}
	closed.Do(func() { close(release) })
	r.until(t, "ready")
	// and after it, and a restart keeps the rotated hash, the start script's notwithstanding
	b := r.put(t, s.spec(func(m map[string]any) { m["token_sha256"] = hashOf("wst_three") }))
	assert.Equal(t, http.StatusOK, b.status, b.text)
	require.NoError(t, r.stop())
	start := sha256.Sum256([]byte(s.token))
	require.NoError(t, os.WriteFile(filepath.Join(s.data, "token.sha256"), []byte(hex.EncodeToString(start[:])+"\n"), 0o600))
	r2 := s.start(t)
	r2.client = &http.Client{Transport: bearer{"wst_three"}}
	r2.until(t, "ready")
	require.NoError(t, r2.stop())
}

// `workspace token new` on a data directory that holds a setup record is not
// undone by the next start: the new token's hash is in the record too.
func TestANewTokenIsNotUndoneByARestartOfAPlacedWorkspace(t *testing.T) {
	s := newSetupPlace(t, nil, nil, "")
	r := s.start(t)
	session := sha256.Sum256([]byte("wst_session"))
	r.put(t, s.spec(func(m map[string]any) { m["token_sha256"] = hex.EncodeToString(session[:]) }))
	r.client = &http.Client{Transport: bearer{"wst_session"}}
	r.until(t, "ready")
	require.NoError(t, r.stop())

	fresh, err := daemon.NewToken(s.data, counted)
	require.NoError(t, err)
	r2 := s.start(t)
	r2.client = &http.Client{Transport: bearer{fresh}}
	r2.until(t, "ready")
	r2.client = &http.Client{Transport: bearer{"wst_session"}}
	assert.Equal(t, http.StatusUnauthorized, r2.status(t).status, "the maintainer's new token replaced the embedder's")
	require.NoError(t, r2.stop())
}

// A token swap that fails after the record was written puts the record back,
// and the old token still opens the daemon. Where the record cannot be put back
// the state names what the disk holds.
func TestATokenSwapThatFailsPutsTheRecordBack(t *testing.T) {
	s := newSetupPlace(t, nil, nil, "")
	failToken := true
	s.deps = daemon.WithFailingToken(s.deps, func() error {
		if failToken {
			return errors.New("the token's file cannot be written")
		}
		return nil
	})
	r := s.start(t)
	sum := sha256.Sum256([]byte("wst_another"))
	spec := s.spec(func(m map[string]any) { m["token_sha256"] = hex.EncodeToString(sum[:]) })
	a := r.put(t, spec)
	assert.Equal(t, http.StatusInternalServerError, a.status, a.text)
	assert.Equal(t, "unplaced", r.status(t).json["state"], "the old token opens it")
	_, err := os.Stat(filepath.Join(s.data, "setup.json"))
	assert.True(t, os.IsNotExist(err), "the record was taken back")
	assert.Empty(t, s.server.Sent())
	require.NoError(t, r.stop())

	// and where the record cannot be taken back, the state is what the record is
	w := newSetupPlace(t, nil, nil, "")
	n := 0
	w.deps = daemon.WithFailingRecord(daemon.WithFailingToken(w.deps, func() error { return errors.New("no") }), func() error {
		if n++; n == 3 { // the first setup's record, the second's, and the put back of the first's
			return errors.New("the disk is full")
		}
		return nil
	})
	rw := w.start(t)
	bad := w.spec(func(m map[string]any) {
		m["credential"] = w.credential(func(c map[string]any) { c["token"] = "made-up-wrong-token-9876" })
	})
	require.Equal(t, http.StatusAccepted, rw.put(t, bad).status)
	rw.until(t, "failed")
	b := rw.put(t, w.spec(func(m map[string]any) {
		m["branch"] = "arbor/s_5/named"
		m["token_sha256"] = hex.EncodeToString(sum[:])
	}))
	assert.Equal(t, http.StatusInternalServerError, b.status, b.text)
	raw, rerr := os.ReadFile(filepath.Join(w.data, "setup.json"))
	require.NoError(t, rerr)
	assert.Contains(t, string(raw), "arbor/s_5/named", "the record could not be put back, and holds the new spec")
	assert.Equal(t, "arbor/s_5/named", rw.status(t).json["branch"], "and so does the state: it names no spec the record does not")
	require.NoError(t, rw.stop())
}

// An adopted tree whose branch is gone is not served.
func TestATreeWhoseBranchIsGoneIsNotAdopted(t *testing.T) {
	s := newSetupPlace(t, nil, nil, "")
	r := s.start(t)
	r.ready(t)
	require.NoError(t, r.stop())
	enginetest.Git(t, s.root, "checkout", "-q", "--detach")
	enginetest.Git(t, s.root, "branch", "-D", "arbor/s_1/api")
	r2 := s.start(t)
	failed := r2.until(t, "failed")
	assert.Equal(t, "conflict.tree_exists", failed.json["refusal"].(map[string]any)["code"])
	require.NoError(t, r2.stop())
}

// A different spec taken before ready closes the engine that was built over the
// clone it replaces, and the engine the new clone gets starts with nothing of
// the first's.
func TestADifferentSpecClosesTheEngineItReplaces(t *testing.T) {
	s := newSetupPlace(t, nil, nil, "")
	r := s.start(t)
	r.d.Attempt("do a thing that is made up for this test", "true")
	require.Equal(t, http.StatusAccepted, r.put(t, s.spec()).status)
	r.until(t, "failed")
	old := r.d.Engine()
	require.NotNil(t, old)
	require.Equal(t, http.StatusAccepted, r.put(t, s.spec(func(m map[string]any) { m["branch"] = "arbor/s_2/other" })).status)
	r.until(t, "failed")
	_, err := old.Do(context.Background(), engine.Call{}, engine.OpStatus, nil)
	require.Error(t, err)
	assert.True(t, fault.HasCode(err, engine.CodeClosed), "the engine it replaced is closed: %v", err)
	now := r.d.Engine()
	require.NotNil(t, now)
	assert.NotSame(t, old, now)
	assert.Zero(t, now.Running())
	require.NoError(t, r.stop())
}

// A PUT that comes as the daemon closes is answered, and begins no work that
// outlives the close; and the engine's tick against a close in the middle of it
// is no race.
func TestSetupsRacingACloseAreAnsweredAndTheEngineIsClosedWithIt(t *testing.T) {
	for i := 0; i < 6; i++ {
		s := newSetupPlace(t, nil, nil, "")
		token, err := daemon.NewToken(s.data, counted)
		require.NoError(t, err)
		d, err := daemon.New(context.Background(), s.cfg, s.deps)
		require.NoError(t, err)
		srv := httptest.NewServer(d.Handler())
		body, merr := json.Marshal(s.spec())
		require.NoError(t, merr)
		var wg sync.WaitGroup
		for j := 0; j < 4; j++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				req, _ := http.NewRequest(http.MethodPut, srv.URL+"/control/setup", bytes.NewReader(body))
				req.Header.Set("Authorization", "Bearer "+token)
				if res, err := http.DefaultClient.Do(req); err == nil {
					res.Body.Close()
				}
			}()
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			for k := 0; k < 20; k++ {
				if d.Engine() != nil {
					d.Tick()
				}
			}
		}()
		d.Close(context.Background())
		wg.Wait()
		srv.Close()
		// no engine is left open by the close
		if e := d.Engine(); e != nil {
			_, derr := e.Do(context.Background(), engine.Call{}, engine.OpStatus, nil)
			assert.True(t, fault.HasCode(derr, engine.CodeClosed), "the engine is closed with the daemon: %v", derr)
		}
		// after the close nothing is accepted
		req, _ := http.NewRequest(http.MethodPut, "http://x/control/setup", bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		d.Handler().ServeHTTP(rec, req)
		assert.Equal(t, http.StatusServiceUnavailable, rec.Code, rec.Body.String())
	}
}

// placementOf is the id of the placement the record names.
func placementOf(t *testing.T, data string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(data, "setup.json"))
	require.NoError(t, err)
	var rec struct {
		PlacementID string `json:"placement_id"`
	}
	require.NoError(t, json.Unmarshal(raw, &rec))
	require.NotEmpty(t, rec.PlacementID)
	return rec.PlacementID
}

// ---- the third review ------------------------------------------------------------------------

// A rotation that comes while the clone is finishing is in the record when the
// clone has written it, and a restart applies it: the record is changed under
// the lock, from what the state holds then.
func TestARotationWhileTheCloneFinishesSurvivesARestart(t *testing.T) {
	landed, resume := make(chan struct{}), make(chan struct{})
	var once, closed sync.Once
	s := newSetupPlace(t, nil, nil, "")
	s.deps = daemon.WithAfterClone(s.deps, func() { once.Do(func() { close(landed); <-resume }) })
	t.Cleanup(func() { closed.Do(func() { close(resume) }) })
	r := s.start(t)
	hashOf := func(tok string) string { sum := sha256.Sum256([]byte(tok)); return hex.EncodeToString(sum[:]) }
	require.Equal(t, http.StatusAccepted, r.put(t, s.spec(func(m map[string]any) { m["token_sha256"] = hashOf("wst_one") })).status)
	r.client = &http.Client{Transport: bearer{"wst_one"}}
	select { // the clone is made, and its record is not yet kept
	case <-landed:
	case <-time.After(30 * time.Second):
		t.Fatal("the clone's record was not about to be kept")
	}
	rot := r.put(t, s.spec(func(m map[string]any) { m["token_sha256"] = hashOf("wst_two") }))
	assert.Equal(t, http.StatusOK, rot.status, rot.text)
	r.client = &http.Client{Transport: bearer{"wst_two"}}
	closed.Do(func() { close(resume) })
	r.until(t, "ready")
	require.NoError(t, r.stop())

	start := sha256.Sum256([]byte(s.token))
	require.NoError(t, os.WriteFile(filepath.Join(s.data, "token.sha256"), []byte(hex.EncodeToString(start[:])+"\n"), 0o600))
	r2 := s.start(t)
	r2.client = &http.Client{Transport: bearer{"wst_two"}}
	r2.until(t, "ready")
	r2.client = &http.Client{Transport: bearer{"wst_one"}}
	assert.Equal(t, http.StatusUnauthorized, r2.status(t).status, "the token that was rotated away from is not back")
	require.NoError(t, r2.stop())
}

// A root that was emptied is a tree that is gone: the same spec sent again
// places it again, with the credential it carries, without a restart: before the
// workspace was ever ready, and after it.
func TestAnEmptiedRootIsATreeThatIsGone(t *testing.T) {
	empty := func(root string) {
		entries, err := os.ReadDir(root)
		require.NoError(t, err)
		for _, e := range entries {
			require.NoError(t, os.RemoveAll(filepath.Join(root, e.Name())))
		}
	}
	// never ready: the proof failed over a clone that is there
	s := newSetupPlace(t, nil, nil, "")
	r := s.start(t)
	r.d.Attempt("do a thing that is made up for this test", "true")
	require.Equal(t, http.StatusAccepted, r.put(t, s.spec()).status)
	r.until(t, "failed")
	empty(s.root)
	a := r.put(t, s.spec())
	assert.Equal(t, http.StatusAccepted, a.status, "the refusal's remedy works: %s", a.text)
	r.until(t, "failed")
	_, err := os.Stat(filepath.Join(s.root, ".git", "workspace-setup"))
	assert.NoError(t, err, "the tree was placed again")
	require.NoError(t, r.stop())

	// ready once: a restart finds the origin gone from the tree, which is refused; the
	// operator empties the root, and the same spec places it again
	w := newSetupPlace(t, nil, nil, "")
	rw := w.start(t)
	rw.ready(t)
	require.NoError(t, rw.stop())
	enginetest.Git(t, w.root, "remote", "set-url", "origin", "https://elsewhere.invalid/other.git")
	rw2 := w.start(t)
	f := rw2.until(t, "failed")
	assert.Equal(t, "conflict.tree_exists", f.json["refusal"].(map[string]any)["code"])
	empty(w.root)
	b := rw2.put(t, w.spec(opening))
	assert.Equal(t, http.StatusAccepted, b.status, "ready once, its tree gone: %s", b.text)
	rw2.until(t, "ready")
	require.NoError(t, rw2.stop())
}

// `workspace token new` reads the record first: one it cannot read leaves the
// old token's hash where it was, and no token is made.
func TestANewTokenFromAnUnreadableRecordChangesNothing(t *testing.T) {
	s := newSetupPlace(t, nil, nil, "")
	r := s.start(t)
	r.ready(t)
	require.NoError(t, r.stop())
	before, err := os.ReadFile(filepath.Join(s.data, "token.sha256"))
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(s.data, "setup.json"), []byte("not json"), 0o600))
	token, err := daemon.NewToken(s.data, counted2)
	require.Error(t, err)
	assert.Empty(t, token)
	after, err := os.ReadFile(filepath.Join(s.data, "token.sha256"))
	require.NoError(t, err)
	assert.Equal(t, string(before), string(after), "the old hash is as it was")
}

// The owner's new token is never undone by the daemon's own writes of the
// record: a running daemon writes the record again (a placement begun over a
// failed one), and the owner's hash is the one a restart applies.
func TestADaemonsRecordWritesKeepTheOwnersNewToken(t *testing.T) {
	s := newSetupPlace(t, nil, nil, "")
	r := s.start(t)
	bad := s.spec(func(m map[string]any) {
		m["credential"] = s.credential(func(c map[string]any) { c["token"] = "made-up-wrong-token-1111" })
	})
	require.Equal(t, http.StatusAccepted, r.put(t, bad).status)
	r.until(t, "failed")
	// the owner makes a token while the daemon runs
	owner, err := daemon.NewToken(s.data, counted2)
	require.NoError(t, err)
	// the daemon writes the record again, and again
	require.Equal(t, http.StatusAccepted, r.put(t, s.spec()).status)
	r.until(t, "ready")
	require.NoError(t, r.stop())
	start := sha256.Sum256([]byte(s.token))
	require.NoError(t, os.WriteFile(filepath.Join(s.data, "token.sha256"), []byte(hex.EncodeToString(start[:])+"\n"), 0o600))
	r2 := s.start(t)
	r2.client = &http.Client{Transport: bearer{owner}}
	r2.until(t, "ready")
	r2.client = &http.Client{Transport: bearer{s.token}}
	assert.Equal(t, http.StatusUnauthorized, r2.status(t).status)
	require.NoError(t, r2.stop())
}

// counted2 is another count for a token: the test's second randomness.
func counted2(b []byte) error {
	for i := range b {
		b[i] = byte(200 - i)
	}
	return nil
}

// A workspace that was ready, whose volume was lost and whose host restarted,
// is placed again from the branch a save left: the spec's `refuse` fails with
// branch_exists, and the same spec with `open` resumes it and says restored.
func TestAReadyWorkspaceWhoseVolumeIsLostResumesItsBranchWithOpen(t *testing.T) {
	s := newSetupPlace(t, nil, nil, "")
	r := s.start(t)
	r.ready(t)
	writeNote(t, s.root, "notes.txt")
	a := postTo(t, r.client, r.endpoint+"/control/save", "", map[string]any{"reason": "x", "credential": s.credential(func(c map[string]any) { c["operations"] = []any{"git_push"} })})
	require.Equal(t, http.StatusOK, a.status, a.text)
	require.NoError(t, r.stop())
	entries, err := os.ReadDir(s.root)
	require.NoError(t, err)
	for _, e := range entries {
		require.NoError(t, os.RemoveAll(filepath.Join(s.root, e.Name())))
	}

	r2 := s.start(t)
	assert.Equal(t, "placing", r2.status(t).json["state"], "it needs the spec again")
	require.Equal(t, http.StatusAccepted, r2.put(t, s.spec()).status)
	failed := r2.until(t, "failed")
	assert.Equal(t, "conflict.branch_exists", failed.json["refusal"].(map[string]any)["code"])
	require.Equal(t, http.StatusAccepted, r2.put(t, s.spec(opening)).status, "the same spec, with the instruction")
	ready := r2.until(t, "ready")
	assert.Equal(t, "remote_branch", ready.json["opened_from"])
	ws := workspaceOf(t, r2.connect(t))
	assert.NotNil(t, ws["restored"])
	raw, rerr := os.ReadFile(filepath.Join(s.root, "notes.txt"))
	require.NoError(t, rerr)
	assert.Equal(t, "made up notes.txt\n", string(raw))
	require.NoError(t, r2.stop())
}

// A marker that is another placement's is not this record's: the tree is not
// the daemon's to empty, and not its to adopt.
func TestAMarkerFromAnotherPlacementIsNotEmptied(t *testing.T) {
	s := newSetupPlace(t, nil, nil, "")
	r := s.start(t)
	r.d.Attempt("do a thing that is made up for this test", "true")
	require.Equal(t, http.StatusAccepted, r.put(t, s.spec()).status)
	r.until(t, "failed")
	require.NoError(t, os.WriteFile(filepath.Join(s.root, ".git", "workspace-setup"), []byte("another-placement\n"), 0o600))
	a := r.put(t, s.spec(func(m map[string]any) { m["branch"] = "arbor/s_2/other" }))
	assert.Equal(t, http.StatusConflict, a.status, a.text)
	refused(t, a, "conflict.tree_exists")
	_, err := os.Stat(filepath.Join(s.root, "calc.go"))
	assert.NoError(t, err, "nothing was touched")
	require.NoError(t, r.stop())
	// nor adopted
	r2 := s.start(t)
	f := r2.until(t, "failed")
	assert.Equal(t, "conflict.tree_exists", f.json["refusal"].(map[string]any)["code"])
	require.NoError(t, r2.stop())
}

// The AgentCore script takes the token's hash from the runtime's variable and
// nothing from a cloud service, refuses a hash that is not one, and stops where a
// step fails; the daemon it starts is given an empty environment.
func TestTheAgentCoreScriptTakesTheTokenHashFromItsVariableAndStopsWhereAStepFails(t *testing.T) {
	hash := strings.Repeat("c", 64)
	out, calls, root, err := stubbed(t, "../deploy/agentcore/start.sh", "WORKSPACE_SETUP=first_call", "WORKSPACE_TOKEN_HASH="+hash, "AWS_SECRET_ACCESS_KEY=made-up")
	require.NoError(t, err, out)
	got, rerr := os.ReadFile(filepath.Join(root, "var/lib/workspace/token.sha256"))
	require.NoError(t, rerr)
	assert.Equal(t, hash, strings.TrimSpace(string(got)))
	assert.NotContains(t, calls, "aws ", "no cloud client is called")
	assert.Contains(t, calls, "workspace serve --config "+filepath.Join(root, "etc/workspace/config/workspace.setup.yaml"))
	assert.NotContains(t, calls, "clone")
	assert.NotContains(t, out, hash, "the hash is not printed")

	for name, env := range map[string][]string{
		"no hash":       {"WORKSPACE_SETUP=first_call"},
		"a short hash":  {"WORKSPACE_TOKEN_HASH=abc"},
		"not lowercase": {"WORKSPACE_TOKEN_HASH=" + strings.Repeat("A", 64)},
		"not hex":       {"WORKSPACE_TOKEN_HASH=" + strings.Repeat("g", 64)},
	} {
		out, calls, _, err := stubbed(t, "../deploy/agentcore/start.sh", env...)
		require.Error(t, err, "%s: %s", name, out)
		assert.Contains(t, out, "WORKSPACE_TOKEN_HASH", name)
		assert.NotContains(t, calls, "workspace serve", "%s: the daemon was not started", name)
	}
	out, _, _, err = stubbed(t, "../deploy/agentcore/start.sh", "WORKSPACE_SETUP=sometimes", "WORKSPACE_TOKEN_HASH="+hash)
	require.Error(t, err, out)
}

// ---- the fourth review ------------------------------------------------------------------------

// A tree that was ever worked in is never emptied by the daemon, whatever arrives
// in the root later: a mount that came late, a snapshot restored after the start.
func TestAWorkedTreeIsNeverEmptiedWhateverArrivesLater(t *testing.T) {
	s := newSetupPlace(t, nil, nil, "")
	r := s.start(t)
	r.ready(t)
	writeNote(t, s.root, "notes.txt")
	require.NoError(t, r.stop())
	stash := s.root + ".stash"
	require.NoError(t, os.Rename(s.root, stash))
	require.NoError(t, os.MkdirAll(s.root, 0o755))

	r2 := s.start(t)
	assert.Equal(t, "placing", r2.status(t).json["state"], "the root is empty: the tree is gone")
	// the worked tree appears, as a mount that was late does
	entries, err := os.ReadDir(stash)
	require.NoError(t, err)
	for _, e := range entries {
		require.NoError(t, os.Rename(filepath.Join(stash, e.Name()), filepath.Join(s.root, e.Name())))
	}
	a := r2.put(t, s.spec(opening))
	assert.Equal(t, http.StatusConflict, a.status, a.text)
	refused(t, a, "conflict.tree_exists")
	for _, name := range []string{"notes.txt", "calc.go", ".git"} {
		_, serr := os.Stat(filepath.Join(s.root, name))
		assert.NoError(t, serr, "%s is where it was", name)
	}
	require.NoError(t, r2.stop())
}

// A placement that failed before it emptied the root leaves the tree of the one
// before it, and the next placement may still empty it: what is replaced is the
// tree that is there, not the last record's.
func TestAPlacementThatFailedBeforeItsWipeDoesNotStrandTheRoot(t *testing.T) {
	s := newSetupPlace(t, nil, nil, "")
	calls := 0
	s.deps = daemon.WithPlaceContext(s.deps, func(parent context.Context) (context.Context, context.CancelFunc) {
		if calls++; calls == 2 {
			ctx, cancel := context.WithCancel(parent) // its time is up before it began
			cancel()
			return ctx, cancel
		}
		return context.WithTimeout(parent, 5*time.Minute)
	})
	r := s.start(t)
	r.d.Attempt("do a thing that is made up for this test", "true")
	require.Equal(t, http.StatusAccepted, r.put(t, s.spec()).status)
	r.until(t, "failed")

	require.Equal(t, http.StatusAccepted, r.put(t, s.spec(func(m map[string]any) { m["branch"] = "arbor/s_2/second" })).status)
	r.until(t, "failed")
	_, err := os.Stat(filepath.Join(s.root, "calc.go"))
	assert.NoError(t, err, "a placement that did not begin took nothing away")
	assert.Equal(t, "arbor/s_1/api", enginetest.Git(t, s.root, "rev-parse", "--abbrev-ref", "HEAD"))

	c := r.put(t, s.spec(func(m map[string]any) { m["branch"] = "arbor/s_3/third" }))
	assert.Equal(t, http.StatusAccepted, c.status, "the third is not stranded by the second: %s", c.text)
	r.until(t, "failed")
	assert.Equal(t, "arbor/s_3/third", enginetest.Git(t, s.root, "rev-parse", "--abbrev-ref", "HEAD"))
	require.NoError(t, r.stop())
}

// A same-spec call while a placement is in flight is its status, and says which
// existing_branch the placement is using: the one it began with.
func TestASameSpecDuringAPlacementSaysWhichExistingBranchItUses(t *testing.T) {
	held, release := make(chan struct{}), make(chan struct{})
	var once, closed sync.Once
	s := newSetupPlace(t, func(enginetest.GitRequest) { once.Do(func() { close(held); <-release }) }, nil, "")
	t.Cleanup(func() { closed.Do(func() { close(release) }) })
	r := s.start(t)
	require.Equal(t, http.StatusAccepted, r.put(t, s.spec()).status)
	<-held
	a := r.put(t, s.spec(opening))
	assert.Equal(t, http.StatusOK, a.status, a.text)
	assert.Equal(t, "refuse", a.json["existing_branch"], "the placement in flight began with refuse: %s", a.text)
	closed.Do(func() { close(release) })
	r.until(t, "ready")
	assert.NotContains(t, r.status(t).json, "existing_branch", "said only while a placement is in flight")
	require.NoError(t, r.stop())
}

// The status says which build answers and which contract it serves, in every
// state, so that an embedder can refuse a host whose engine is not its own.
func TestTheStatusSaysTheEnginesVersionAndTheContractInEveryState(t *testing.T) {
	s := newSetupPlace(t, nil, nil, "")
	r := s.start(t)

	a := r.status(t)
	require.Equal(t, http.StatusOK, a.status, a.text)
	assert.Equal(t, "unplaced", a.json["state"])
	assert.Equal(t, "test", a.json["engine_version"], "the build's own version, as it was stamped")
	assert.Equal(t, "workspace/1", a.json["contract"])

	ready := r.ready(t)
	assert.Equal(t, "test", ready.json["engine_version"])
	assert.Equal(t, "workspace/1", ready.json["contract"])
}

// A build that was stamped with no version says it is not a release.
func TestAnUnstampedBuildSaysItIsADevBuild(t *testing.T) {
	s := newSetupPlace(t, nil, nil, "")
	s.deps.Version = ""
	r := s.start(t)
	a := r.status(t)
	require.Equal(t, http.StatusOK, a.status, a.text)
	assert.Equal(t, "dev", a.json["engine_version"])
}
