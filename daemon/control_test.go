package daemon_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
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
	"github.com/loaapp/workspace/contract"
	"github.com/loaapp/workspace/daemon"
	"github.com/loaapp/workspace/engine/enginetest"
	"github.com/loaapp/workspace/tool"
)

// The control routes (docs/serve.md, "Control routes"): what an embedder
// asks of the daemon that a model never sees. The first is POST
// /control/save: commit what the tree holds and push the workspace's branch,
// so that work outlives its host.

// newSavePlace is a confined workspace whose daemon takes a credential with
// each call (git.caller_credential) and whose git.push is push; hold, when
// set, is called by the git server with each request it is about to answer.
func newSavePlace(t *testing.T, push string, hold func(enginetest.GitRequest)) *callerPlace {
	t.Helper()
	p, _ := confined(t)
	g := &gitPlace{place: p, bare: enginetest.Git(t, p.root, "remote", "get-url", "origin")}
	g.server = enginetest.ServeGit(t, g.bare, enginetest.GitServerOptions{Credential: enginetest.MadeUpCredential, Hold: hold})
	source := filepath.Join(filepath.Dir(p.root), "etc", "workspace.yaml")
	raw, err := os.ReadFile(source)
	require.NoError(t, err)
	raw = append(raw, []byte("git:\n  remote: https://example.invalid/app.git\n  caller_credential: true\n  push: "+push+"\n")...)
	require.NoError(t, os.WriteFile(source, raw, 0o640))
	g.cfg, err = daemon.LoadConfig(source)
	require.NoError(t, err)
	c := &callerPlace{gitPlace: g, clock: enginetest.NewClock(enginetest.T0)}
	g.deps = daemon.WithLoopbackRemote(p.deps(), g.server.URL)
	g.deps.Clock = c.clock
	g.deps.Helper = helper(t)
	return c
}

// pushGrant is the credential an embedder sends with a save: for the push
// alone, good for an hour by the daemon's clock.
func (c *callerPlace) pushGrant(change ...func(map[string]any)) map[string]any {
	change = append([]func(map[string]any){func(m map[string]any) { m["operations"] = []any{"git_push"} }}, change...)
	return c.grant(change...)[credKey].(map[string]any)
}

// answer is what the route said: its status, its JSON and its text.
type answer struct {
	status int
	json   map[string]any
	text   string
}

func (a answer) result() map[string]any {
	if r, ok := a.json["result"].(map[string]any); ok {
		return r
	}
	return a.json
}

func (a answer) strings(key string) []string {
	var out []string
	list, _ := a.result()[key].([]any)
	for _, v := range list {
		if s, ok := v.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// postSave sends a save to the daemon at endpoint with the client's token.
func postSave(t *testing.T, client *http.Client, endpoint string, body any) answer {
	t.Helper()
	return postSaveAs(t, client, endpoint, "", body)
}

func postSaveAs(t *testing.T, client *http.Client, endpoint, host string, body any) answer {
	t.Helper()
	return postTo(t, client, endpoint+"/control/save", host, body)
}

// connectTo is a session with the daemon's MCP endpoint.
func connectTo(t *testing.T, endpoint string, client *http.Client) *sdk.ClientSession {
	t.Helper()
	session, err := sdk.NewClient(&sdk.Implementation{Name: "test", Version: "0"}, nil).Connect(context.Background(),
		&sdk.StreamableClientTransport{Endpoint: endpoint, HTTPClient: client}, nil)
	require.NoError(t, err)
	t.Cleanup(func() { session.Close() })
	return session
}

// postTo sends body to the URL as JSON, with the Host when one is given.
func postTo(t *testing.T, client *http.Client, to, host string, body any) answer {
	t.Helper()
	var raw []byte
	switch b := body.(type) {
	case string:
		raw = []byte(b)
	default:
		var err error
		raw, err = json.Marshal(b)
		require.NoError(t, err)
	}
	req, err := http.NewRequest(http.MethodPost, to, bytes.NewReader(raw))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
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
	return a
}

// refused says the answer is a refusal of the contract's shape, with the
// code, and returns it.
func refused(t *testing.T, a answer, code string) *tool.Refusal {
	t.Helper()
	var ref tool.Refusal
	require.NoError(t, json.Unmarshal([]byte(a.text), &ref), a.text)
	require.NoError(t, ref.Check(), a.text)
	require.Equal(t, code, ref.Code, a.text)
	return &ref
}

func head(t *testing.T, dir string) string { return enginetest.Git(t, dir, "rev-parse", "HEAD") }

func remoteHead(t *testing.T, c *callerPlace, branch string) string {
	t.Helper()
	return enginetest.Git(t, c.bare, "rev-parse", "refs/heads/"+branch)
}

func writeNote(t *testing.T, root, name string) {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(root, name), []byte("made up "+name+"\n"), 0o644))
}

// A save commits what the tree holds and pushes the branch, with the
// credential the body carries, and says what it did and what a new host
// would not have.
func TestTheSaveRouteCommitsAndPushesTheBranch(t *testing.T) {
	c := newSavePlace(t, "branch", nil)
	endpoint, client, stop := c.start(t)
	writeNote(t, c.root, "notes.txt")

	a := postSave(t, client, endpoint, map[string]any{"reason": "the host is stopping", "credential": c.pushGrant()})
	require.Equal(t, http.StatusOK, a.status, a.text)
	assert.Equal(t, true, a.json["saved"])
	assert.Equal(t, true, a.json["branch_saved"])
	assert.Equal(t, true, a.json["checkpoint"])
	assert.Equal(t, true, a.json["pushed"])
	branch, _ := a.json["branch"].(string)
	require.NotEmpty(t, branch)
	assert.Equal(t, head(t, c.root), a.json["head"])
	assert.Equal(t, head(t, c.root), remoteHead(t, c, branch), "a new host can be rebuilt from the remote alone")
	assert.Contains(t, enginetest.Git(t, c.root, "log", "-1", "--format=%s"), "the host is stopping")
	assert.Equal(t, []any{}, a.json["left_out"], "an empty list, never a missing one")
	assert.EqualValues(t, 0, a.json["left_out_total"])
	said := strings.ToLower(strings.Join(a.strings("not_saved"), "\n"))
	for _, class := range []string{"ignored", "snapshot", "process", "call id"} {
		assert.Contains(t, said, class, "what never travels is always said")
	}

	// the same again: a result, not a refusal
	again := postSave(t, client, endpoint, map[string]any{"reason": "again", "credential": c.pushGrant()})
	require.Equal(t, http.StatusOK, again.status, again.text)
	assert.Equal(t, true, again.json["saved"])
	assert.Equal(t, false, again.json["checkpoint"])
	assert.Equal(t, false, again.json["pushed"])
	assert.Equal(t, a.json["head"], again.json["head"])

	// the daemon's record of it: the route, how long, no body
	log := c.log.String()
	assert.Contains(t, log, "route=/control/save")
	assert.Contains(t, log, "ms=")
	assert.NotContains(t, log, "the host is stopping", "nothing of the body")
	assert.NotContains(t, log, "notes.txt")
	require.NoError(t, stop())
}

// A protected path is left out of the commit and named; one the owner hides
// from reading is left out and counted, and named nowhere; the answer says the
// tree still holds both.
func TestTheSaveRouteLeavesProtectedAndHiddenPathsOutAndNamesOnlyTheProtected(t *testing.T) {
	c := newSavePlace(t, "branch", nil)
	endpoint, client, stop := c.start(t)
	writeNote(t, c.root, "notes.txt")
	require.NoError(t, os.MkdirAll(filepath.Join(c.root, ".husky"), 0o755))
	writeNote(t, c.root, ".husky/pre-commit")
	writeNote(t, c.root, "server.pem")

	a := postSave(t, client, endpoint, map[string]any{"reason": "stopping", "credential": c.pushGrant()})
	require.Equal(t, http.StatusOK, a.status, a.text)
	assert.Equal(t, false, a.json["saved"], "paths were left out: not saved, whatever the branch holds")
	assert.Equal(t, true, a.json["branch_saved"])
	assert.EqualValues(t, 2, a.json["left_out_total"])
	assert.EqualValues(t, 1, a.json["left_out_hidden"])
	var named []string
	for _, v := range a.json["left_out"].([]any) {
		entry := v.(map[string]any)
		named = append(named, entry["path"].(string))
		assert.NotEmpty(t, entry["change"])
		assert.NotEmpty(t, entry["why"])
	}
	assert.ElementsMatch(t, []string{".husky/pre-commit"}, named)
	said := strings.Join(a.strings("not_saved"), "\n")
	assert.Contains(t, said, ".husky/pre-commit", "a new host would not have it, and the answer says so by name")
	assert.Contains(t, said, "1 path(s) the owner hides from reading")
	assert.NotContains(t, a.text, "server.pem", "a hidden path is named nowhere")
	assert.NotContains(t, a.text, "*.pem")
	branch := a.json["branch"].(string)
	files := enginetest.Git(t, c.bare, "ls-tree", "-r", "--name-only", "refs/heads/"+branch)
	assert.Contains(t, files, "notes.txt")
	assert.NotContains(t, files, "pre-commit")
	assert.NotContains(t, files, "server.pem")
	assert.FileExists(t, filepath.Join(c.root, "server.pem"))
	require.NoError(t, stop())
}

// The token is asked for before anything else: a save without it commits
// nothing, pushes nothing and learns the caller nothing. In a container the
// Host is checked after it, as for every other request.
func TestTheSaveRouteNeedsTheTokenAndInAContainerAnAllowedHost(t *testing.T) {
	c := newSavePlace(t, "branch", nil)
	endpoint, client, stop := c.start(t)
	writeNote(t, c.root, "notes.txt")
	before := head(t, c.root)
	for name, cl := range map[string]*http.Client{
		"no token":    http.DefaultClient,
		"wrong token": {Transport: bearer{"wrong"}},
	} {
		a := postSave(t, cl, endpoint, map[string]any{"reason": "x", "credential": c.pushGrant()})
		assert.Equal(t, http.StatusUnauthorized, a.status, name)
		assert.NotContains(t, a.text, enginetest.MadeUpToken, name)
		req, err := http.NewRequest(http.MethodPost, endpoint+"/control/unknown", strings.NewReader("{}"))
		require.NoError(t, err)
		res, err := cl.Do(req)
		require.NoError(t, err)
		res.Body.Close()
		assert.Equal(t, http.StatusUnauthorized, res.StatusCode, "%s: an unknown control route is 401 before it is 404", name)
	}
	assert.Equal(t, before, head(t, c.root), "nothing was committed")
	assert.Empty(t, c.server.Sent(), "nothing was sent anywhere")
	unknown, err := http.NewRequest(http.MethodPost, endpoint+"/control/unknown", strings.NewReader("{}"))
	require.NoError(t, err)
	res, err := client.Do(unknown)
	require.NoError(t, err)
	res.Body.Close()
	assert.Equal(t, http.StatusNotFound, res.StatusCode, "with the token, a control route there is none of is 404")
	assert.Contains(t, enginetest.Git(t, c.root, "status", "--porcelain"), "?? notes.txt")
	require.NoError(t, stop())

	// in a container: the token, then the Host
	p := newPlace(t)
	base, token := p.startWith(t, "platform: container\n")
	authed := &http.Client{Transport: bearer{token}}
	ok := postSaveAs(t, authed, base, "localhost:49152", map[string]any{"reason": "x"})
	assert.NotEqual(t, http.StatusUnauthorized, ok.status)
	assert.NotEqual(t, http.StatusForbidden, ok.status, "an allowed Host reaches the route: %s", ok.text)
	refused(t, ok, "unavailable.remote") // this place has no remote, which is its own answer
	bad := postSaveAs(t, authed, base, "evil.example:8000", map[string]any{"reason": "x"})
	assert.Equal(t, http.StatusForbidden, bad.status)
	assert.Contains(t, bad.text, "allowed_hosts")
	noToken := postSaveAs(t, http.DefaultClient, base, "evil.example:8000", map[string]any{"reason": "x"})
	assert.Equal(t, http.StatusUnauthorized, noToken.status, "no token: 401 before the Host is looked at")
	assert.NotContains(t, noToken.text, "allowed_hosts")
}

// A save is a route and not a tool: a model never sees it, the list says no
// word of it, and the contract and its checker do not know it.
func TestSaveIsNotATool(t *testing.T) {
	c := newSavePlace(t, "branch", nil)
	endpoint, client, stop := c.start(t)
	session := connectTo(t, endpoint, client)
	for _, def := range listedTools(t, session) {
		assert.NotContains(t, strings.ToLower(def.Name), "save", def.Name)
		assert.NotContains(t, strings.ToLower(def.Description), "/control", def.Name+": a model is told of no route")
	}
	for _, name := range contract.Tools() {
		assert.NotContains(t, strings.ToLower(name), "save", "the contract has no such tool")
	}
	res, err := session.CallTool(context.Background(), &sdk.CallToolParams{Name: "save", Arguments: map[string]any{}})
	assert.True(t, err != nil || res.IsError, "a call to a tool called save is refused: there is none")
	report, err := conformance.Run(context.Background(), conformance.Options{Endpoint: endpoint, Scratch: ".conformance-save", ID: "test", Version: "test",
		HTTPClient: client, Only: []string{"ListingIsWithinBudget", "DescriptionsNameListedTools"}})
	require.NoError(t, err)
	require.NotEmpty(t, report.Checks)
	for _, check := range report.Checks {
		assert.Equal(t, conformance.Passed, check.Status, "%s: %v", check.Name, check.Failures)
	}
	require.NoError(t, stop())
}

// The credential is the caller's in this mode and judged as a tool call's
// is: another remote, one that is not for the push, one that has ended, one
// that lasts too long, and a part nobody named are each refused, with
// nothing committed and nothing sent.
func TestTheSaveRouteJudgesTheBodysCredentialAsAToolCallsIs(t *testing.T) {
	c := newSavePlace(t, "branch", nil)
	endpoint, client, stop := c.start(t)
	writeNote(t, c.root, "notes.txt")
	before := head(t, c.root)
	at := func(d time.Duration) func(map[string]any) {
		return func(m map[string]any) { m["expires_at"] = c.clock.Now().Add(d).UTC().Format(time.RFC3339) }
	}
	for name, tc := range map[string]struct {
		change func(map[string]any)
		status int
		code   string
	}{
		"another remote":    {func(m map[string]any) { m["remote"] = "https://other.invalid/app.git" }, http.StatusBadRequest, "req.invalid.params"},
		"a fetch only":      {func(m map[string]any) { m["operations"] = []any{"git_fetch"} }, http.StatusBadRequest, "req.invalid.params"},
		"ended":             {at(-time.Minute), http.StatusPreconditionFailed, "unavailable.credential"},
		"too long":          {at(5 * time.Hour), http.StatusBadRequest, "req.invalid.params"},
		"an unnamed part":   {func(m map[string]any) { m["refresh"] = "x" }, http.StatusBadRequest, "req.invalid.params"},
		"a token with user": {func(m map[string]any) { m["token"] = "user:" + enginetest.MadeUpToken }, http.StatusBadRequest, "req.invalid.params"},
	} {
		a := postSave(t, client, endpoint, map[string]any{"reason": "x", "credential": c.pushGrant(tc.change)})
		assert.Equal(t, tc.status, a.status, "%s: %s", name, a.text)
		ref := refused(t, a, tc.code)
		assert.Contains(t, ref.Now, "nothing", name)
		assert.NotContains(t, a.text, enginetest.MadeUpToken, name)
		assert.NotContains(t, a.text, "_meta", "%s: this is no tool call, and the refusal does not say it is", name)
	}
	assert.Equal(t, before, head(t, c.root), "nothing was committed")
	assert.Empty(t, c.server.Sent(), "nothing was sent")
	require.NoError(t, stop())
}

// Where the daemon holds its own credential (a file, the keychain) it uses
// that source and a credential in the body is refused, with nothing done;
// and a save with no body credential is made with its own.
func TestTheSaveRouteTakesNoCredentialWhereTheDaemonHoldsItsOwn(t *testing.T) {
	g := newGitPlace(t, enginetest.MadeUpCredential, nil)
	endpoint, client, stop := g.start(t)
	writeNote(t, g.root, "notes.txt")
	before := head(t, g.root)
	cred := map[string]any{"remote": g.server.URL, "token": enginetest.MadeUpToken, "operations": []any{"git_push"},
		"expires_at": enginetest.T0.Add(time.Hour).UTC().Format(time.RFC3339)}
	a := postSave(t, client, endpoint, map[string]any{"reason": "x", "credential": cred})
	assert.Equal(t, http.StatusBadRequest, a.status, a.text)
	ref := refused(t, a, "req.invalid.params")
	assert.Equal(t, "credential", ref.Details["field"])
	assert.NotContains(t, a.text, enginetest.MadeUpToken)
	assert.Equal(t, before, head(t, g.root), "nothing was committed")
	assert.Empty(t, g.server.Sent())

	b := postSave(t, client, endpoint, map[string]any{"reason": "own credential"})
	require.Equal(t, http.StatusOK, b.status, b.text)
	assert.Equal(t, true, b.json["saved"])
	assert.Equal(t, head(t, g.root), enginetest.Git(t, g.bare, "rev-parse", "refs/heads/"+b.json["branch"].(string)))
	require.NoError(t, stop())
}

// The request is checked in its shape before anything is done: no query
// (a credential is never in a URL), nothing the route does not name, a
// reason that is a line.
func TestTheSaveRouteChecksTheShapeOfTheRequest(t *testing.T) {
	c := newSavePlace(t, "branch", nil)
	endpoint, client, stop := c.start(t)
	writeNote(t, c.root, "notes.txt")
	before := head(t, c.root)
	grant := c.pushGrant()

	q := postTo(t, client, endpoint+"/control/save?credential="+url.QueryEscape(enginetest.MadeUpToken), "", map[string]any{"reason": "x", "credential": grant})
	assert.Equal(t, http.StatusBadRequest, q.status, q.text)
	refused(t, q, "req.invalid.params")
	assert.NotContains(t, q.text, enginetest.MadeUpToken, "what was in the URL is not said back")

	for name, body := range map[string]any{
		"an unnamed field":  map[string]any{"reason": "x", "branch": "other", "credential": grant},
		"a reason of lines": map[string]any{"reason": "a\nb", "credential": grant},
		"a long reason":     map[string]any{"reason": strings.Repeat("x", 300), "credential": grant},
		"not an object":     `["x"]`,
		"not json":          `{"reason":`,
		"a credential text": map[string]any{"reason": "x", "credential": enginetest.MadeUpToken},
	} {
		a := postSave(t, client, endpoint, body)
		assert.Equal(t, http.StatusBadRequest, a.status, "%s: %s", name, a.text)
		refused(t, a, "req.invalid.params")
		assert.NotContains(t, a.text, enginetest.MadeUpToken, name)
	}
	req, err := http.NewRequest(http.MethodGet, endpoint+"/control/save", nil)
	require.NoError(t, err)
	res, err := client.Do(req)
	require.NoError(t, err)
	res.Body.Close()
	assert.Equal(t, http.StatusMethodNotAllowed, res.StatusCode)
	assert.Equal(t, before, head(t, c.root))
	assert.Empty(t, c.server.Sent())
	require.NoError(t, stop())
}

// No credential: the commit is kept and the answer says so, in the
// contract's refusal fields, with what happened beside them.
func TestTheSaveRouteWithoutACredentialKeepsTheCommitAndSaysSo(t *testing.T) {
	c := newSavePlace(t, "branch", nil)
	endpoint, client, stop := c.start(t)
	writeNote(t, c.root, "notes.txt")
	a := postSave(t, client, endpoint, map[string]any{"reason": "stopping"})
	assert.Equal(t, http.StatusPreconditionFailed, a.status, a.text)
	ref := refused(t, a, "needs.credential")
	assert.Equal(t, tool.RetryNo, ref.Retry)
	assert.Contains(t, ref.Now, "kept", "the local commit is kept, and the refusal says so")
	res, ok := a.json["result"].(map[string]any)
	require.True(t, ok, a.text)
	assert.Equal(t, false, res["saved"])
	assert.Equal(t, true, res["checkpoint"])
	assert.Equal(t, false, res["pushed"])
	assert.Equal(t, head(t, c.root), res["head"])
	assert.Contains(t, enginetest.Git(t, c.root, "log", "-1", "--format=%s"), "stopping")
	assert.NotContains(t, a.text, c.server.URL, "the remote is not said")
	require.NoError(t, stop())
}

// A remote that cannot be reached is unavailable, to be tried again, and the
// commit is kept.
func TestTheSaveRouteWithTheRemoteUnreachableIsUnavailableAndRetryable(t *testing.T) {
	c := newSavePlace(t, "branch", nil)
	endpoint, client, stop := c.start(t)
	writeNote(t, c.root, "notes.txt")
	require.NoError(t, os.Rename(c.bare, c.bare+".gone"))
	a := postSave(t, client, endpoint, map[string]any{"reason": "stopping", "credential": c.pushGrant()})
	assert.Equal(t, http.StatusServiceUnavailable, a.status, a.text)
	ref := refused(t, a, "unavailable.remote")
	assert.Equal(t, tool.RetryYes, ref.Retry)
	assert.Contains(t, ref.Now, "kept")
	assert.Equal(t, true, a.result()["checkpoint"])
	assert.Equal(t, false, a.result()["saved"])
	assert.NotContains(t, a.text, enginetest.MadeUpToken)
	require.NoError(t, stop())
}

// A branch that moved on the remote is not forced, merged or rebased: the
// answer is a conflict, retry no, with both heads and how far apart they
// are, and the local checkpoint is kept.
func TestTheSaveRouteWhenTheRemoteBranchMovedIsAConflictThatSaysWhereBothStand(t *testing.T) {
	c := newSavePlace(t, "branch", nil)
	endpoint, client, stop := c.start(t)
	writeNote(t, c.root, "first.txt")
	first := postSave(t, client, endpoint, map[string]any{"reason": "first", "credential": c.pushGrant()})
	require.Equal(t, http.StatusOK, first.status, first.text)
	branch := first.json["branch"].(string)

	scratch := filepath.Join(enginetest.RealDir(t), "scratch")
	enginetest.Git(t, filepath.Dir(scratch), "clone", "-q", "-b", branch, c.bare, scratch)
	writeNote(t, scratch, "theirs.txt")
	enginetest.Git(t, scratch, "add", "-A")
	enginetest.Git(t, scratch, "commit", "-q", "-m", "theirs")
	enginetest.Git(t, scratch, "push", "-q", "origin", "HEAD:refs/heads/"+branch)
	theirs := head(t, scratch)

	writeNote(t, c.root, "mine.txt")
	a := postSave(t, client, endpoint, map[string]any{"reason": "second", "credential": c.pushGrant()})
	assert.Equal(t, http.StatusConflict, a.status, a.text)
	ref := refused(t, a, "conflict.git")
	assert.Equal(t, tool.RetryNo, ref.Retry)
	mine := head(t, c.root)
	for _, want := range []string{theirs, mine, "not known", "kept"} {
		assert.Contains(t, ref.Now, want)
	}
	assert.Equal(t, theirs, remoteHead(t, c, branch), "the remote's branch is where it was")
	res := a.json["result"].(map[string]any)
	assert.Equal(t, false, res["saved"])
	assert.Equal(t, true, res["checkpoint"])
	assert.Equal(t, false, res["pushed"])
	assert.Equal(t, first.json["head"], enginetest.Git(t, c.root, "rev-parse", "HEAD~1"), "nothing was merged or rebased")
	require.NoError(t, stop())
}

// A tree that cannot be committed says the git's own words as any commit
// does; where earlier commits wait unpushed they are still pushed, and the
// answer is not saved.
func TestTheSaveRouteWithATreeThatCannotBeCommittedStillPushesWhatIsCommitted(t *testing.T) {
	c := newSavePlace(t, "branch", nil)
	endpoint, client, stop := c.start(t)
	writeNote(t, c.root, "committed.txt")
	enginetest.Git(t, c.root, "add", "-A")
	enginetest.Git(t, c.root, "commit", "-q", "-m", "earlier")
	committed := head(t, c.root)
	writeNote(t, c.root, "notes.txt")
	lock := enginetest.Git(t, c.root, "rev-parse", "--path-format=absolute", "--git-path", "index.lock")
	require.NoError(t, os.WriteFile(lock, nil, 0o644))

	a := postSave(t, client, endpoint, map[string]any{"reason": "stopping", "credential": c.pushGrant()})
	assert.Equal(t, http.StatusConflict, a.status, a.text)
	ref := refused(t, a, "conflict.git")
	assert.Contains(t, ref.Reason, "index.lock")
	res := a.json["result"].(map[string]any)
	assert.Equal(t, false, res["saved"], "the tree holds what no commit has")
	assert.Equal(t, false, res["checkpoint"])
	assert.Equal(t, true, res["pushed"], "what was committed went")
	assert.Equal(t, committed, res["head"])
	branch := res["branch"].(string)
	assert.Equal(t, committed, enginetest.Git(t, c.bare, "rev-parse", "refs/heads/"+branch))
	require.NoError(t, stop())
}

// Snapshots hold the whole tree on hidden refs; the remote gets the branch
// and nothing else.
func TestTheSaveRouteSendsTheBranchAndNoSnapshotRef(t *testing.T) {
	c := newSavePlace(t, "branch", nil)
	endpoint, client, stop := c.start(t)
	session := connectTo(t, endpoint, client)
	out, isErr := called(t, session, "shell", map[string]any{"command": "echo ran > ran.log"})
	require.False(t, isErr, out)
	require.NotEmpty(t, enginetest.Git(t, c.root, "for-each-ref", "refs/workspace/"), "a command took a snapshot first")
	a := postSave(t, client, endpoint, map[string]any{"reason": "stopping", "credential": c.pushGrant()})
	require.Equal(t, http.StatusOK, a.status, a.text)
	for _, ref := range strings.Split(enginetest.Git(t, c.bare, "for-each-ref", "--format=%(refname)"), "\n") {
		assert.True(t, strings.HasPrefix(ref, "refs/heads/"), "the remote holds %s", ref)
	}
	require.NoError(t, stop())
}

// A workspace whose model may not push (git.push: none lists no git_push) is
// still saved by its embedder.
func TestTheSaveRouteSavesAWorkspaceWhoseModelMayNotPush(t *testing.T) {
	c := newSavePlace(t, "none", nil)
	endpoint, client, stop := c.start(t)
	session := connectTo(t, endpoint, client)
	for _, def := range listedTools(t, session) {
		assert.NotEqual(t, "git_push", def.Name, "a model has no push here")
	}
	writeNote(t, c.root, "notes.txt")
	a := postSave(t, client, endpoint, map[string]any{"reason": "stopping", "credential": c.pushGrant()})
	require.Equal(t, http.StatusOK, a.status, a.text)
	assert.Equal(t, true, a.json["saved"])
	assert.Equal(t, true, a.json["branch_saved"])
	assert.Equal(t, true, a.json["pushed"])
	assert.Equal(t, head(t, c.root), remoteHead(t, c, a.json["branch"].(string)))
	require.NoError(t, stop())
}

// Two saves at once are made one after the other: the second waits, says so
// in the log, and commits only when the first has finished.
func TestTwoSavesAtOnceAreMadeOneAfterTheOther(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	hold := func(enginetest.GitRequest) {
		once.Do(func() {
			close(entered)
			<-release
		})
	}
	c := newSavePlace(t, "branch", hold)
	endpoint, client, stop := c.start(t)
	writeNote(t, c.root, "one.txt")

	answers := make(chan answer, 2)
	go func() {
		answers <- postSave(t, client, endpoint, map[string]any{"reason": "one", "credential": c.pushGrant()})
	}()
	guard := time.After(60 * time.Second)
	select {
	case <-entered:
	case <-guard:
		t.Fatal("the first save never reached the remote")
	}
	first := head(t, c.root)
	assert.Contains(t, enginetest.Git(t, c.root, "log", "-1", "--format=%s"), "one", "the first save has committed, and waits on the remote")
	writeNote(t, c.root, "two.txt")
	go func() {
		answers <- postSave(t, client, endpoint, map[string]any{"reason": "two", "credential": c.pushGrant()})
	}()
	for !strings.Contains(c.log.String(), "a save waits") {
		select {
		case <-guard:
			t.Fatalf("the second save never said it waits:\n%s", c.log.String())
		default:
			runtime.Gosched()
		}
	}
	assert.Equal(t, first, head(t, c.root), "the second save has made no commit while the first holds the workspace")
	close(release)
	var got []answer
	for range 2 {
		select {
		case a := <-answers:
			got = append(got, a)
		case <-guard:
			t.Fatal("a save never answered")
		}
	}
	changed := 0
	for _, a := range got {
		require.Equal(t, http.StatusOK, a.status, a.text)
		assert.Equal(t, true, a.json["branch_saved"])
		if a.json["changed_during"] != nil {
			// the file the test wrote while the first was held on the remote
			changed++
			assert.Equal(t, false, a.json["saved"])
		} else {
			assert.Equal(t, true, a.json["saved"])
		}
	}
	assert.Equal(t, 1, changed, "exactly the first save found the tree changed under it")
	assert.Equal(t, first, enginetest.Git(t, c.root, "rev-parse", "HEAD~1"), "the second checkpoint sits on the first")
	assert.Equal(t, head(t, c.root), remoteHead(t, c, got[0].json["branch"].(string)))
	require.NoError(t, stop())
}

// The credential in a save's body is in no answer, no log line and no file,
// whatever the save came to: the same search as for a caller's credential on
// a tool call.
func TestTheSaveBodysCredentialIsNowhereAfterwards(t *testing.T) {
	c := newSavePlace(t, "branch", nil)
	endpoint, client, stop := c.start(t)
	var seen strings.Builder
	save := func(body any) {
		a := postSave(t, client, endpoint, body)
		seen.WriteString(a.text + "\n")
	}
	writeNote(t, c.root, "one.txt")
	save(map[string]any{"reason": "ok", "credential": c.pushGrant()})
	save(map[string]any{"reason": "again", "credential": c.pushGrant()})
	writeNote(t, c.root, "two.txt")
	save(map[string]any{"reason": "no credential"})
	save(map[string]any{"reason": "another remote", "credential": c.pushGrant(func(m map[string]any) { m["remote"] = "https://other.invalid/x.git" })})
	save(map[string]any{"reason": "ended", "credential": c.pushGrant(func(m map[string]any) { m["expires_at"] = "2020-01-01T00:00:00Z" })})
	save(map[string]any{"reason": "unnamed", "credential": c.pushGrant(func(m map[string]any) { m["refresh"] = enginetest.MadeUpToken })})
	save(map[string]any{"reason": "wrong token", "credential": c.pushGrant(func(m map[string]any) { m["token"] = "wrong-" + enginetest.MadeUpToken })})
	save(`{"credential":{"token":"` + enginetest.MadeUpToken + `"`)
	save(map[string]any{"reason": "x", "credential": enginetest.MadeUpToken})
	require.NoError(t, stop())

	forms := append(conformance.Forms(enginetest.MadeUpToken), conformance.Forms(enginetest.MadeUpCredential)...)
	forms = append(forms, url.QueryEscape(enginetest.MadeUpToken), "wrong-"+enginetest.MadeUpToken)
	look := func(what, text string) {
		t.Helper()
		for _, f := range forms {
			assert.NotContains(t, text, f, "%s holds the credential (%.8s…)", what, f)
		}
	}
	look("what a caller was answered", seen.String())
	look("the daemon's log", c.log.String())
	for _, dir := range []string{c.root, c.data, filepath.Dir(c.root)} {
		require.NoError(t, filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
			if err != nil || !d.Type().IsRegular() {
				return nil
			}
			raw, _ := os.ReadFile(path)
			look(path, string(raw))
			return nil
		}))
	}
	// and what the remote was sent holds it only as the credential it asked for
	for _, req := range c.server.Sent() {
		if req.Authorization != "" {
			assert.Contains(t, []string{enginetest.MadeUpUser + ":" + enginetest.MadeUpToken, enginetest.MadeUpUser + ":wrong-" + enginetest.MadeUpToken},
				basic(t, req.Authorization), "what the remote was sent is the token of the request, as git sends it")
		}
	}
}

// A detached head is no branch to save: the save refuses, with nothing
// committed and nothing sent.
func TestTheSaveRouteRefusesATreeOnNoBranch(t *testing.T) {
	c := newSavePlace(t, "branch", nil)
	endpoint, client, stop := c.start(t)
	enginetest.Git(t, c.root, "checkout", "-q", "--detach")
	writeNote(t, c.root, "notes.txt")
	before := head(t, c.root)
	a := postSave(t, client, endpoint, map[string]any{"reason": "x", "credential": c.pushGrant()})
	assert.Equal(t, http.StatusConflict, a.status, a.text)
	ref := refused(t, a, "conflict.git")
	assert.Contains(t, ref.Reason, "branch")
	assert.Equal(t, before, head(t, c.root), "nothing was committed")
	assert.Empty(t, c.server.Sent())
	require.NoError(t, stop())
}

// A commit made outside the engine that carries a hidden or protected path is
// refused at the push, and the route counts a hidden path and names none.
func TestTheSaveRouteNamesThePathsAPushWasRefusedFor(t *testing.T) {
	c := newSavePlace(t, "branch", nil)
	endpoint, client, stop := c.start(t)
	writeNote(t, c.root, "server.pem")
	enginetest.Git(t, c.root, "add", "-A")
	enginetest.Git(t, c.root, "commit", "-q", "-m", "by hand")
	a := postSave(t, client, endpoint, map[string]any{"reason": "x", "credential": c.pushGrant()})
	assert.Equal(t, http.StatusUnprocessableEntity, a.status, a.text)
	ref := refused(t, a, "auth.forbidden.write")
	assert.NotContains(t, a.text, "server.pem", "a hidden path is named nowhere")
	assert.NotContains(t, a.text, "*.pem")
	assert.Contains(t, ref.Reason, "1 path(s) the owner hides from reading")
	assert.Contains(t, ref.Now, "kept")
	assert.Equal(t, false, a.result()["saved"])
	assert.NotEqual(t, head(t, c.root), remoteHead(t, c, a.result()["branch"].(string)), "nothing was sent")
	require.NoError(t, stop())
}

// A daemon whose tree was on no branch when it started has no branch of its
// own: a save refuses, saying so, with nothing committed.
func TestTheSaveRouteNeedsABranchTheWorkspaceWasStartedOn(t *testing.T) {
	c := newSavePlace(t, "branch", nil)
	enginetest.Git(t, c.root, "checkout", "-q", "--detach")
	endpoint, client, stop := c.start(t)
	writeNote(t, c.root, "notes.txt")
	before := head(t, c.root)
	a := postSave(t, client, endpoint, map[string]any{"reason": "x", "credential": c.pushGrant()})
	assert.Equal(t, http.StatusConflict, a.status, a.text)
	ref := refused(t, a, "conflict.git")
	assert.Contains(t, ref.Reason, "no branch of its own")
	assert.Equal(t, before, head(t, c.root))
	assert.Empty(t, c.server.Sent())
	require.NoError(t, stop())
}
