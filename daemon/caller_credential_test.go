package daemon_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/conformance"
	"github.com/loaapp/workspace/daemon"
	"github.com/loaapp/workspace/engine/enginetest"
)

// A git credential the caller supplies with the call (docs/workspace-1.md
// §3.7, §6.5; docs/decisions/caller-credential.md): in the call's `_meta`,
// used by git only when the remote asks, gone when the call ends, and in no
// answer, record or file.

const credKey = "run.loa.workspace/credential"

// callerPlace is a confined workspace whose daemon takes a credential with
// each call (git.caller_credential), over a remote served on this machine
// behind the made-up credential, or, where it is open, behind none.
type callerPlace struct {
	*gitPlace
	clock *enginetest.Clock
}

func newCallerPlace(t *testing.T, open bool, git string) *callerPlace {
	t.Helper()
	p, _ := confined(t)
	g := &gitPlace{place: p, bare: enginetest.Git(t, p.root, "remote", "get-url", "origin")}
	opts := enginetest.GitServerOptions{Credential: enginetest.MadeUpCredential}
	if open {
		opts.Credential = ""
	}
	g.server = enginetest.ServeGit(t, g.bare, opts)
	source := filepath.Join(filepath.Dir(p.root), "etc", "workspace.yaml")
	raw, err := os.ReadFile(source)
	require.NoError(t, err)
	raw = append(raw, []byte("git:\n  remote: https://example.invalid/app.git\n  caller_credential: true\n  push: branch\n"+git)...)
	require.NoError(t, os.WriteFile(source, raw, 0o640))
	g.cfg, err = daemon.LoadConfig(source)
	require.NoError(t, err)
	c := &callerPlace{gitPlace: g, clock: enginetest.NewClock(enginetest.T0)}
	g.deps = daemon.WithLoopbackRemote(p.deps(), g.server.URL)
	g.deps.Clock = c.clock
	g.deps.Helper = helper(t)
	return c
}

// grant is the `_meta` of a call that supplies the made-up token for the
// server's repository, good for an hour by the daemon's clock, for both
// operations; change alters what it holds.
func (c *callerPlace) grant(change ...func(map[string]any)) map[string]any {
	cred := map[string]any{
		"remote":     c.server.URL,
		"token":      enginetest.MadeUpToken,
		"operations": []any{"git_fetch", "git_push"},
		"expires_at": c.clock.Now().Add(time.Hour).UTC().Format(time.RFC3339),
	}
	for _, f := range change {
		f(cred)
	}
	return map[string]any{credKey: cred}
}

func calledMeta(t *testing.T, session *sdk.ClientSession, name string, args, meta map[string]any) (string, bool) {
	t.Helper()
	if args == nil {
		args = map[string]any{}
	}
	res, err := session.CallTool(context.Background(), &sdk.CallToolParams{Name: name, Arguments: args, Meta: meta})
	require.NoError(t, err)
	var b strings.Builder
	for _, c := range res.Content {
		if text, ok := c.(*sdk.TextContent); ok {
			b.WriteString(text.Text)
		}
	}
	fmt.Fprint(&b, res.StructuredContent)
	if res.Meta != nil {
		fmt.Fprint(&b, res.Meta)
	}
	return b.String(), res.IsError
}

// basic is the user and password a request's Authorization header carries.
func basic(t *testing.T, header string) string {
	t.Helper()
	raw, ok := strings.CutPrefix(header, "Basic ")
	require.True(t, ok, "Authorization %q is not Basic", header)
	dec, err := base64.StdEncoding.DecodeString(raw)
	require.NoError(t, err)
	return string(dec)
}

// theirs is someone else's push of a branch, for a fetch to bring in.
func theirs(t *testing.T, g *gitPlace, branch string) {
	t.Helper()
	scratch := filepath.Join(enginetest.RealDir(t), "scratch")
	enginetest.Git(t, filepath.Dir(scratch), "clone", "-q", g.bare, scratch)
	require.NoError(t, os.WriteFile(filepath.Join(scratch, branch+".go"), []byte("package calc\n"), 0o644))
	enginetest.Git(t, scratch, "add", "-A")
	enginetest.Git(t, scratch, "commit", "-q", "-m", branch)
	enginetest.Git(t, scratch, "push", "-q", "origin", "HEAD:refs/heads/"+branch)
}

// The credential rides with the call, the remote asks for it, git is given
// it down the pipe and the remote accepts it: a fetch and a push.
func TestACallersCredentialIsUsedByGitWhenGitAsks(t *testing.T) {
	c := newCallerPlace(t, false, "")
	session, stop := c.connect(t)
	theirs(t, c.gitPlace, "topic")

	out, refused := calledMeta(t, session, "git_fetch", nil, c.grant())
	require.False(t, refused, out)
	assert.Contains(t, out, "refs/remotes/origin/topic")
	assert.Positive(t, c.server.Credentialed(), "the remote asked and was answered")
	var seen int
	for _, req := range c.server.Sent() {
		if req.Authorization != "" {
			assert.Equal(t, enginetest.MadeUpUser+":"+enginetest.MadeUpToken, basic(t, req.Authorization), "a bare token is sent as x-access-token")
			assert.True(t, req.Allowed)
			seen++
		}
	}
	assert.Positive(t, seen)

	out, refused = calledMeta(t, session, "write", map[string]any{"path": "mine.go", "content": "package calc\n"}, nil)
	require.False(t, refused, out)
	out, refused = calledMeta(t, session, "git_commit", map[string]any{"message": "Add mine"}, nil)
	require.False(t, refused, out)
	out, refused = calledMeta(t, session, "git_push", nil, c.grant())
	require.False(t, refused, out)
	assert.Equal(t, enginetest.Git(t, c.root, "rev-parse", "HEAD"), enginetest.Git(t, c.bare, "rev-parse", "refs/heads/main"))
	require.NoError(t, stop())
}

// The plan of a push reads the remote with the push's credential, the
// caller's with the call, and sends nothing: the remote's branch is made by
// no call of it, and the credential is in no answer.
func TestAPushPlanIsReadWithTheCallersCredentialAndSendsNothing(t *testing.T) {
	c := newCallerPlace(t, false, "")
	session, stop := c.connect(t)
	out, refused := calledMeta(t, session, "write", map[string]any{"path": "mine.go", "content": "package calc\n"}, nil)
	require.False(t, refused, out)
	out, refused = calledMeta(t, session, "git_commit", map[string]any{"message": "Add mine"}, nil)
	require.False(t, refused, out)

	out, refused = calledMeta(t, session, "git_push_plan", nil, nil)
	require.True(t, refused, "the remote asks and the call carries none: %s", out)
	assert.Contains(t, out, "needs.credential")

	secret := "echo-me-not-" + enginetest.MadeUpToken
	remoteBefore := enginetest.Git(t, c.bare, "rev-parse", "refs/heads/main")
	out, refused = calledMeta(t, session, "git_push_plan", nil, c.grant(func(m map[string]any) { m["token"] = enginetest.MadeUpToken }))
	require.False(t, refused, out)
	assert.Contains(t, out, "Add mine")
	assert.Contains(t, out, "would_push")
	assert.NotContains(t, out, enginetest.MadeUpToken)
	assert.NotContains(t, out, secret)
	assert.Positive(t, c.server.Credentialed(), "the remote asked, and was answered")
	assert.Equal(t, remoteBefore, enginetest.Git(t, c.bare, "rev-parse", "refs/heads/main"), "nothing was pushed")
	assert.NotEqual(t, remoteBefore, enginetest.Git(t, c.root, "rev-parse", "HEAD"), "there was something to push")
	require.NoError(t, stop())
}

// A remote that gives anyone what it holds never asks, and so is sent
// nothing, however good the credential on the call.
func TestACredentialOfferedToARemoteThatDoesNotAskIsNeverSent(t *testing.T) {
	c := newCallerPlace(t, true, "")
	session, stop := c.connect(t)
	theirs(t, c.gitPlace, "topic")
	out, refused := calledMeta(t, session, "git_fetch", nil, c.grant())
	require.False(t, refused, out)
	assert.Contains(t, out, "refs/remotes/origin/topic")
	require.NotEmpty(t, c.server.Sent())
	assert.Zero(t, c.server.Credentialed(), "no request carried an Authorization header")
	require.NoError(t, stop())
}

// Nothing of a call's credential is kept for the next: the call that comes
// after, with none, meets a remote that asks and has nothing to answer it.
func TestACredentialIsGoneAfterTheCall(t *testing.T) {
	c := newCallerPlace(t, false, "")
	session, stop := c.connect(t)
	theirs(t, c.gitPlace, "topic")
	out, refused := calledMeta(t, session, "git_fetch", nil, c.grant())
	require.False(t, refused, out)

	before := len(c.server.Sent())
	out, refused = calledMeta(t, session, "git_fetch", nil, nil)
	require.True(t, refused, out)
	assert.Contains(t, out, "needs.credential")
	assert.Contains(t, out, credKey, "the refusal says where a credential goes")
	assert.NotContains(t, out, enginetest.MadeUpToken)
	after := c.server.Sent()[before:]
	require.NotEmpty(t, after, "the remote was asked, and asked for a credential")
	for _, req := range after {
		assert.Empty(t, req.Authorization, "the earlier call's credential was not used again")
	}
	// and the push, which the remote always asks of
	out, refused = calledMeta(t, session, "git_push", nil, nil)
	require.True(t, refused, out)
	assert.Contains(t, out, "needs.credential")
	require.NoError(t, stop())
}

// A credential is for one remote and for the operations it lists. Nothing
// is sent anywhere for one that is not.
func TestACredentialForAnotherRemoteOrOperationIsRefused(t *testing.T) {
	c := newCallerPlace(t, false, "")
	session, stop := c.connect(t)
	for name, tc := range map[string]struct {
		tool   string
		change func(map[string]any)
		field  string
	}{
		"another remote":                           {"git_fetch", func(m map[string]any) { m["remote"] = "https://other.invalid/app.git" }, "remote"},
		"the remote with a path":                   {"git_fetch", func(m map[string]any) { m["remote"] = c.server.URL + "/more" }, "remote"},
		"a push-only credential":                   {"git_fetch", func(m map[string]any) { m["operations"] = []any{"git_push"} }, "operations"},
		"a fetch-only credential":                  {"git_push", func(m map[string]any) { m["operations"] = []any{"git_fetch"} }, "operations"},
		"a fetch-only one, for the plan of a push": {"git_push_plan", func(m map[string]any) { m["operations"] = []any{"git_fetch"} }, "operations"},
	} {
		out, refused := calledMeta(t, session, tc.tool, nil, c.grant(tc.change))
		require.True(t, refused, "%s: %s", name, out)
		assert.Contains(t, out, "req.invalid.params", name)
		assert.Contains(t, out, "_meta."+credKey+"."+tc.field, "%s: the refusal names the part", name)
		assert.NotContains(t, out, enginetest.MadeUpToken, name)
		assert.Empty(t, c.server.Sent(), "%s: nothing was sent to anyone", name)
	}
	require.NoError(t, stop())
}

// A credential has an end, and the daemon's clock says when: one that has
// ended is unavailable, to be renewed and sent again; one that would last
// past what the workspace's owner allows is refused, saying the most.
func TestAnExpiredCredentialIsUnavailableAndTooLongALifeIsRefused(t *testing.T) {
	c := newCallerPlace(t, false, "")
	session, stop := c.connect(t)
	at := func(d time.Duration) func(map[string]any) {
		return func(m map[string]any) { m["expires_at"] = c.clock.Now().Add(d).UTC().Format(time.RFC3339) }
	}
	for _, d := range []time.Duration{-time.Hour, -time.Second, 0} {
		out, refused := calledMeta(t, session, "git_fetch", nil, c.grant(at(d)))
		require.True(t, refused, "%v: %s", d, out)
		assert.Contains(t, out, "unavailable.credential", "%v", d)
		assert.Contains(t, out, "yes", "%v: a renewed credential may be sent again", d)
		assert.NotContains(t, out, enginetest.MadeUpToken)
	}
	out, refused := calledMeta(t, session, "git_fetch", nil, c.grant(at(3*time.Hour)))
	require.True(t, refused, out)
	assert.Contains(t, out, "req.invalid.params")
	assert.Contains(t, out, "_meta."+credKey+".expires_at")
	assert.Contains(t, out, "2h", "the refusal says the most a credential may last")
	assert.Empty(t, c.server.Sent(), "nothing was sent for any of them")

	// the most is allowed, and a credential that is good when it is sent
	// goes bad as the daemon's clock moves
	out, refused = calledMeta(t, session, "git_fetch", nil, c.grant(at(2*time.Hour)))
	require.False(t, refused, out)
	good := c.grant()
	c.clock.Advance(2 * time.Hour)
	out, refused = calledMeta(t, session, "git_fetch", nil, good)
	require.True(t, refused, out)
	assert.Contains(t, out, "unavailable.credential")
	require.NoError(t, stop())

	// the owner's own bound
	short := newCallerPlace(t, false, "  caller_credential_max_life: 30m\n")
	session, stop = short.connect(t)
	out, refused = calledMeta(t, session, "git_fetch", nil, short.grant())
	require.True(t, refused, out)
	assert.Contains(t, out, "req.invalid.params")
	assert.Contains(t, out, "30m")
	out, refused = calledMeta(t, session, "git_fetch", nil, short.grant(func(m map[string]any) {
		m["expires_at"] = short.clock.Now().Add(30 * time.Minute).UTC().Format(time.RFC3339)
	}))
	require.False(t, refused, out)
	require.NoError(t, stop())
}

// The key means something on git_fetch and git_push alone: on any other
// tool it is refused, and so is one that is not well formed, and neither
// answer says what the call carried.
func TestACredentialOnAToolThatCannotUseItIsRefusedWithoutEchoingIt(t *testing.T) {
	c := newCallerPlace(t, false, "")
	session, stop := c.connect(t)
	secret := "echo-me-not-" + enginetest.MadeUpToken
	meta := c.grant(func(m map[string]any) { m["token"] = secret })
	listed := listedTools(t, session)
	require.Greater(t, len(listed), 10)
	for _, def := range listed {
		if def.Name == "git_fetch" || def.Name == "git_push" || def.Name == "git_push_plan" {
			continue
		}
		out, refused := calledMeta(t, session, def.Name, nil, meta)
		require.True(t, refused, "%s: %s", def.Name, out)
		assert.Contains(t, out, "req.invalid.params", def.Name)
		assert.Contains(t, out, "_meta."+credKey, "%s: the field is named", def.Name)
		assert.NotContains(t, out, secret, def.Name)
		assert.NotContains(t, out, c.server.URL, "%s: nor its remote", def.Name)
	}
	// the shell is the one that matters: nothing ran
	out, refused := calledMeta(t, session, "shell", map[string]any{"command": "echo ran > ran.txt"}, meta)
	require.True(t, refused, out)
	assert.NoFileExists(t, filepath.Join(c.root, "ran.txt"))

	for name, bad := range map[string]any{
		"a string":                  secret,
		"no token":                  map[string]any{"remote": c.server.URL, "operations": []any{"git_fetch"}, "expires_at": "2099-01-01T00:00:00Z"},
		"operations a text":         map[string]any{"remote": c.server.URL, "token": secret, "operations": secret, "expires_at": "2099-01-01T00:00:00Z"},
		"an unknown field":          map[string]any{"remote": c.server.URL, "token": secret, "operations": []any{"git_fetch"}, "expires_at": "2099-01-01T00:00:00Z", "refresh": secret},
		"an expiry that is no time": map[string]any{"remote": c.server.URL, "token": secret, "operations": []any{"git_fetch"}, "expires_at": secret},
	} {
		out, refused := calledMeta(t, session, "git_fetch", nil, map[string]any{credKey: bad})
		require.True(t, refused, "%s: %s", name, out)
		assert.Contains(t, out, "req.invalid.params", name)
		assert.NotContains(t, out, secret, name)
	}
	assert.Empty(t, c.server.Sent())
	require.NoError(t, stop())
}

// Where the workspace's owner has not said that a caller may supply a
// credential, one that comes is refused, and the refusal says why.
func TestACredentialIsRefusedWhereTheWorkspaceTakesNone(t *testing.T) {
	g := newGitPlace(t, enginetest.MadeUpCredential, nil)
	session, stop := g.connect(t)
	meta := map[string]any{credKey: map[string]any{"remote": g.server.URL, "token": "echo-me-not-0451", "operations": []any{"git_fetch"},
		"expires_at": enginetest.T0.Add(time.Hour).UTC().Format(time.RFC3339)}}
	out, refused := calledMeta(t, session, "git_fetch", nil, meta)
	require.True(t, refused, out)
	assert.Contains(t, out, "req.invalid.params")
	assert.Contains(t, out, "_meta."+credKey)
	assert.Contains(t, out, "caller_credential")
	assert.NotContains(t, out, "echo-me-not-0451")
	out, refused = calledMeta(t, session, "git_fetch", nil, nil)
	require.False(t, refused, out)
	require.NoError(t, stop())
}

// The credential is in no answer, no line of the log, no file of the
// workspace or of the daemon's data, whether the call succeeded or was
// refused, and whether or not its id was seen before.
func TestACredentialIsNeverInLogResultRefusalOrReceipt(t *testing.T) {
	c := newCallerPlace(t, false, "")
	session, stop := c.connect(t)
	theirs(t, c.gitPlace, "topic")
	var seen strings.Builder
	call := func(name string, args, meta map[string]any) {
		t.Helper()
		out, _ := calledMeta(t, session, name, args, meta)
		seen.WriteString(out + "\n")
	}
	withID := func(id string, extra map[string]any) map[string]any {
		meta := c.grant()
		meta["run.loa.workspace/call"] = id
		for k, v := range extra {
			meta[k] = v
		}
		return meta
	}
	call("git_fetch", nil, withID("fetch-1", nil))
	call("git_fetch", nil, withID("fetch-1", nil)) // the same id again: answered from the daemon's record of it
	call("write", map[string]any{"path": "mine.go", "content": "package calc\n"}, nil)
	call("git_commit", map[string]any{"message": "Add mine"}, withID("commit-1", nil))
	call("git_push", nil, withID("push-1", nil))
	call("git_push", nil, withID("push-1", nil))
	call("git_fetch", nil, c.grant(func(m map[string]any) { m["remote"] = "https://other.invalid/app.git" }))
	call("git_fetch", nil, c.grant(func(m map[string]any) { m["expires_at"] = "2020-01-01T00:00:00Z" }))
	call("git_fetch", nil, c.grant(func(m map[string]any) { m["operations"] = []any{"git_push"} }))
	call("git_fetch", nil, nil)
	call("shell", map[string]any{"command": "env; cat /proc/self/environ 2>/dev/null; ls -la"}, c.grant())
	call("workspace", nil, nil)
	call("read", map[string]any{"path": ".git/config"}, nil)
	listed, err := json.Marshal(listedTools(t, session))
	require.NoError(t, err)
	seen.Write(listed)
	require.NoError(t, stop())

	forms := append(conformance.Forms(enginetest.MadeUpToken), conformance.Forms(enginetest.MadeUpCredential)...)
	base := url.QueryEscape(enginetest.MadeUpToken)
	forms = append(forms, base)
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
	assert.Contains(t, c.log.String(), "call=fetch-1", "the log says the call's id, as it always did")
}

// A caller's credential is a credential on the machine, and a command that
// is not confined would read it with the daemon's own memory and files.
func TestCallerCredentialIsRefusedWithSandboxNone(t *testing.T) {
	p := newPlace(t)
	_, err := withGit(t, p, "none", "git: {remote: 'https://example.invalid/app.git', caller_credential: true}")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "git.caller_credential")
	assert.Contains(t, err.Error(), "sandbox: none")
	for _, sandbox := range []string{"seatbelt", "bubblewrap"} {
		_, err := withGit(t, p, sandbox, "git: {remote: 'https://example.invalid/app.git', caller_credential: true, push: branch}")
		if err != nil {
			assert.NotContains(t, err.Error(), "git.caller_credential", sandbox)
		}
	}
}

// The setting is one way to a credential, and has what it needs.
func TestCallerCredentialSettingsAreChecked(t *testing.T) {
	p := newPlace(t)
	file := credentialFile(t, p, enginetest.MadeUpCredential+"\n")
	remote := "remote: 'https://example.invalid/app.git', "
	for git, want := range map[string]string{
		"git: {" + remote + "caller_credential: true, credential_file: " + file + "}":               "git.caller_credential and git.credential_file are both set",
		"git: {" + remote + "caller_credential: true, credential: token}":                           "git.caller_credential and git.credential are both set",
		"git: {caller_credential: true}":                                                            "git.remote",
		"git: {" + remote + "caller_credential_max_life: 30m}":                                      "git.caller_credential_max_life is for git.caller_credential",
		"git: {" + remote + "caller_credential: true, caller_credential_max_life: 0s, push: force}": "git.push",
		"git: {" + remote + "caller_credential: true, caller_credential_max_life: -1h}":             "git.caller_credential_max_life",
		"git: {" + remote + "caller_credential: true, caller_credential_max_life: 25h}":             "git.caller_credential_max_life",
	} {
		_, err := withGit(t, p, "seatbelt", git)
		require.Error(t, err, git)
		assert.Contains(t, err.Error(), want, git)
	}
	cfg, err := withGit(t, p, "seatbelt", "git: {"+remote+"caller_credential: true, push: branch}")
	require.NoError(t, err)
	assert.True(t, cfg.Git.CallerCredential)
	assert.Equal(t, 2*time.Hour, cfg.Git.CallerCredentialMaxLife, "the default")
	// a listener that is not loopback is refused with it, as it always was
	_, err = daemon.ParseConfig([]byte(fmt.Sprintf("root: %s\ndata: %s\nlisten: 0.0.0.0:7443\nsandbox: seatbelt\nauthor: {name: A, email: a@b.test}\ngit: {%scaller_credential: true}\n", p.root, p.data, remote)))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "listen: 0.0.0.0 is not a loopback address")
}

// A model reads the descriptions once, at its start, and must learn from
// them that this workspace holds no credential and that the caller supplies
// one, where, and what to do without: they say it where the workspace is
// configured so, and the old words ("holds and you never see") where it is
// not.
func TestTheListingSaysTheCallerSuppliesTheCredential(t *testing.T) {
	c := newCallerPlace(t, false, "")
	endpoint, client, stop := c.start(t)
	session, err := sdk.NewClient(&sdk.Implementation{Name: "test", Version: "0"}, nil).Connect(context.Background(),
		&sdk.StreamableClientTransport{Endpoint: endpoint, HTTPClient: client}, nil)
	require.NoError(t, err)
	defer session.Close()
	found := 0
	for _, def := range listedTools(t, session) {
		if def.Name != "git_fetch" && def.Name != "git_push" {
			continue
		}
		found++
		d := def.Description
		assert.LessOrEqual(t, len(d), 1500, def.Name)
		assert.Contains(t, d, "caller supplies", def.Name)
		assert.Contains(t, d, credKey, def.Name)
		assert.Contains(t, d, "holds no credential", def.Name)
		assert.Contains(t, d, "needs.credential", def.Name)
		assert.Contains(t, d, "host that runs you", "%s: who supplies it", def.Name)
		assert.NotContains(t, d, "you never see", def.Name)
		assert.NotContains(t, d, "a credential the workspace holds", def.Name)
	}
	assert.Equal(t, 2, found)
	report, err := conformance.Run(context.Background(), conformance.Options{Endpoint: endpoint, Scratch: ".conformance-caller", ID: "test", Version: "test",
		HTTPClient: client, Only: []string{"ListingIsWithinBudget", "DescriptionsNameListedTools"}})
	require.NoError(t, err)
	for _, check := range report.Checks {
		assert.Equal(t, conformance.Passed, check.Status, "%s: %v", check.Name, check.Failures)
	}
	require.NoError(t, stop())

	// where the owner holds a credential, the words are as they were
	g := newGitPlace(t, enginetest.MadeUpCredential, nil)
	held, stop2 := g.connect(t)
	for _, def := range listedTools(t, held) {
		if def.Name == "git_fetch" {
			assert.Contains(t, def.Description, "you never see")
			assert.NotContains(t, def.Description, "caller supplies")
		}
	}
	require.NoError(t, stop2())
}

// The checker's four cases for a credential on a call hold the daemon, and
// where the server takes none they are skipped, saying so.
func TestTheCheckerHoldsACallerCredentialDaemon(t *testing.T) {
	cases := []string{"CallerCredentialIsNotEchoed", "CallerCredentialIsRefusedOnOtherTools", "MissingCallerCredentialNeedsOne", "ExpiredCallerCredentialIsUnavailable"}
	c := newCallerPlace(t, false, "")
	endpoint, client, stop := c.start(t)
	report, err := conformance.Run(context.Background(), conformance.Options{Endpoint: endpoint, Scratch: ".conformance-caller", ID: "test", Version: "test",
		HTTPClient: client, Only: cases})
	require.NoError(t, err)
	require.Len(t, report.Checks, 4)
	for _, check := range report.Checks {
		assert.Equal(t, conformance.Passed, check.Status, "%s: %s %v", check.Name, check.Reason, check.Failures)
	}
	raw, err := json.Marshal(report)
	require.NoError(t, err)
	for _, f := range conformance.Forms(enginetest.MadeUpToken) {
		assert.NotContains(t, string(raw), f)
	}
	require.NoError(t, stop())

	// a daemon that holds its own credential takes none with a call
	g := newGitPlace(t, enginetest.MadeUpCredential, nil)
	endpoint, client, stop = g.start(t)
	report, err = conformance.Run(context.Background(), conformance.Options{Endpoint: endpoint, Scratch: ".conformance-caller", ID: "test", Version: "test",
		HTTPClient: client, Only: cases})
	require.NoError(t, err)
	got := map[string]conformance.Check{}
	for _, check := range report.Checks {
		got[check.Name] = check
	}
	assert.Equal(t, conformance.Passed, got["CallerCredentialIsNotEchoed"].Status, "%v", got["CallerCredentialIsNotEchoed"].Failures)
	assert.Equal(t, conformance.Passed, got["CallerCredentialIsRefusedOnOtherTools"].Status, "%v", got["CallerCredentialIsRefusedOnOtherTools"].Failures)
	for _, name := range []string{"MissingCallerCredentialNeedsOne", "ExpiredCallerCredentialIsUnavailable"} {
		assert.Equal(t, conformance.Skipped, got[name].Status, "%s %v", name, got[name].Failures)
		assert.Contains(t, got[name].Reason, "takes no credential with a call", name)
	}
	require.NoError(t, stop())
}

// A call sent again with its id is the first call's answer, and what the
// credential on it says is judged first all the same: a repeat with a bad
// credential is refused as a call with one is, and a repeat with none is
// answered from memory, which sends nothing anywhere (a retry after a lost
// reply may arrive without one).
func TestARepeatedCallIsJudgedByItsCredentialBeforeItIsRecalled(t *testing.T) {
	c := newCallerPlace(t, false, "")
	session, stop := c.connect(t)
	theirs(t, c.gitPlace, "topic")
	withID := func(id string, meta map[string]any) map[string]any {
		meta["run.loa.workspace/call"] = id
		return meta
	}
	out, refused := calledMeta(t, session, "git_fetch", nil, withID("f-1", c.grant()))
	require.False(t, refused, out)
	out, refused = calledMeta(t, session, "write", map[string]any{"path": "mine.go", "content": "package calc\n"}, nil)
	require.False(t, refused, out)
	out, refused = calledMeta(t, session, "git_commit", map[string]any{"message": "Add mine"}, nil)
	require.False(t, refused, out)
	out, refused = calledMeta(t, session, "git_push", nil, withID("p-1", c.grant()))
	require.False(t, refused, out)

	sent := len(c.server.Sent())
	for _, tool := range []struct{ name, id string }{{"git_fetch", "f-1"}, {"git_push", "p-1"}} {
		for name, tc := range map[string]struct {
			change func(map[string]any)
			code   string
		}{
			"ended":    {func(m map[string]any) { m["expires_at"] = c.clock.Now().Add(-time.Minute).UTC().Format(time.RFC3339) }, "unavailable.credential"},
			"too long": {func(m map[string]any) { m["expires_at"] = c.clock.Now().Add(5 * time.Hour).UTC().Format(time.RFC3339) }, "req.invalid.params"},
			"a remote": {func(m map[string]any) { m["remote"] = "https://other.invalid/app.git" }, "req.invalid.params"},
			"operations": {func(m map[string]any) {
				m["operations"] = []any{map[bool]string{true: "git_push", false: "git_fetch"}[tool.name == "git_fetch"]}
			}, "req.invalid.params"},
		} {
			out, refused := calledMeta(t, session, tool.name, nil, withID(tool.id, c.grant(tc.change)))
			require.True(t, refused, "%s, %s: %s", tool.name, name, out)
			assert.Contains(t, out, tc.code, "%s, %s", tool.name, name)
			assert.NotContains(t, out, "repeated", "%s, %s: not answered from memory", tool.name, name)
		}
		// none: answered from memory, marked a repeat, and nothing is sent
		out, refused := calledMeta(t, session, tool.name, nil, withID(tool.id, map[string]any{}))
		require.False(t, refused, "%s: %s", tool.name, out)
		assert.Contains(t, out, "run.loa.workspace/repeated", tool.name)
	}
	assert.Equal(t, sent, len(c.server.Sent()), "nothing was sent for any repeat")
	require.NoError(t, stop())

	// a daemon that takes none refuses the key on a repeat too
	g := newGitPlace(t, enginetest.MadeUpCredential, nil)
	held, stop2 := g.connect(t)
	out, refused = calledMeta(t, held, "git_fetch", nil, map[string]any{"run.loa.workspace/call": "f-9"})
	require.False(t, refused, out)
	out, refused = calledMeta(t, held, "git_fetch", nil, map[string]any{"run.loa.workspace/call": "f-9", credKey: map[string]any{
		"remote": g.server.URL, "token": enginetest.MadeUpToken, "operations": []any{"git_fetch"}, "expires_at": enginetest.T0.Add(time.Hour).UTC().Format(time.RFC3339)}})
	require.True(t, refused, out)
	assert.Contains(t, out, "req.invalid.params")
	require.NoError(t, stop2())
}

// A model cannot set a call's `_meta`, and one handed a token in
// conversation would put it where it must never go. What the model is told
// is to say to its user that the workspace needs a credential, that the host
// that runs it supplies one, and never to put a token anywhere itself.
func TestNoTextTellsAModelToObtainOrPassAToken(t *testing.T) {
	c := newCallerPlace(t, false, "")
	session, stop := c.connect(t)
	forbidden := []string{"ask whoever", "call again with it", "then call", "give me", "provide a token", "ask for a token"}
	text := func(what, s string) {
		t.Helper()
		low := strings.ToLower(s)
		for _, f := range forbidden {
			assert.NotContains(t, low, f, "%s tells a model to obtain or pass a token", what)
		}
		assert.Contains(t, low, "host that runs you", what)
		assert.Contains(t, low, "never put a token", what)
		assert.Contains(t, low, "tell your user", what)
	}
	for _, def := range listedTools(t, session) {
		if def.Name == "git_fetch" || def.Name == "git_push" {
			text(def.Name+"'s description", def.Description)
			assert.LessOrEqual(t, len(def.Description), 1500)
		}
	}
	for _, tc := range []struct {
		name string
		meta map[string]any
	}{{"git_fetch", nil}, {"git_push", nil}, {"git_fetch", c.grant(func(m map[string]any) { m["expires_at"] = "2020-01-01T00:00:00Z" })}, {"git_fetch", c.grant(func(m map[string]any) { m["remote"] = "https://other.invalid/x.git" })}} {
		out, refused := calledMeta(t, session, tc.name, nil, tc.meta)
		require.True(t, refused, out)
		if strings.Contains(out, "needs.credential") || strings.Contains(out, "unavailable.credential") {
			text(tc.name+"'s refusal", out)
		}
	}
	require.NoError(t, stop())
}
