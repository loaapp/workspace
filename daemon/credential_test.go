package daemon_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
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
	"github.com/loaapp/workspace/engine/enginetest"
)

// The proofs of docs/decisions/git-credential.md §7 that are the daemon's:
// the file, the start, and what a command and a caller can find.

// credentialFile writes a credential's file in a directory of its own
// beside the place, as an owner would keep it.
func credentialFile(t *testing.T, p *place, content string) string {
	t.Helper()
	dir := filepath.Join(filepath.Dir(p.root), "secret")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	file := filepath.Join(dir, "git-credential")
	require.NoError(t, os.WriteFile(file, []byte(content), 0o600))
	return file
}

// withGit is the place's configuration with git settings added.
func withGit(t *testing.T, p *place, sandbox, git string) (daemon.Config, error) {
	t.Helper()
	raw := fmt.Sprintf("root: %s\ndata: %s\nlisten: 127.0.0.1:0\nsandbox: %s\nsnapshots: {guard: 40s}\nauthor:\n  name: Workspace test\n  email: test@workspace.invalid\n%s", p.root, p.data, sandbox, git)
	return daemon.ParseConfig([]byte(raw))
}

func TestTheGitSettingsAreChecked(t *testing.T) {
	p := newPlace(t)
	file := credentialFile(t, p, enginetest.MadeUpCredential+"\n")
	for git, want := range map[string]string{
		"git: {credential_file: " + file + "}":                                                "git.remote: a credential or a push needs the remote named here",
		"git: {push: branch}":                                                                 "git.remote",
		"git: {remote: 'https://example.invalid/app.git', push: branch}":                      "git.push: a push needs git.credential_file",
		"git: {remote: 'https://example.invalid/app.git', push: force}":                       "git.push: branch or none",
		"git: {remote: 'http://example.invalid/app.git'}":                                     "git.remote: ",
		"git: {remote: 'http://127.0.0.1:8080/app.git'}":                                      "is not https",
		"git: {remote: 'git@example.invalid:app.git'}":                                        "git.remote: ",
		"git: {remote: 'https://someone:secret@example.invalid/app.git'}":                     "a credential is never in a URL",
		"git: {remote: 'https://example.invalid/app.git', credential_file: cred}":             "an absolute path",
		"git: {remote: 'https://example.invalid/app.git', credential_file: " + p.root + "/c}": "inside the workspace",
		"git: {remote: 'https://example.invalid/app.git', credential_file: " + p.data + "/c}": "inside the daemon's data",
		"git: {remote: 'https://example.invalid/app.git', credential_file: " + file + "}":     "a credential is refused with sandbox: none",
		"git: {remote: 'https://example.invalid/app.git', token: abc}":                        "field token not found",
	} {
		_, err := withGit(t, p, "none", git)
		require.Error(t, err, git)
		assert.Contains(t, err.Error(), want, git)
		assert.NotContains(t, err.Error(), "someone:secret", "a fault never repeats a credential someone put in a URL")
	}
	// a remote alone is a fetch of what the remote gives anyone, with or
	// without a confinement
	cfg, err := withGit(t, p, "none", "git: {remote: 'https://example.invalid/app.git'}")
	require.NoError(t, err)
	p.cfg = cfg
	d, _ := p.start(t)
	assert.Contains(t, d.Tools(), "git_fetch")
	assert.NotContains(t, d.Tools(), "git_push")
}

// The file's owner and mode are held: each wrong shape is said with the
// command that puts it right, and the check never says what the file holds.
func TestTheCredentialsFileMustBeTheDaemonsAlone(t *testing.T) {
	p := newPlace(t)
	file := credentialFile(t, p, enginetest.MadeUpCredential+"\n")
	me, mine := uint32(os.Getuid()), uint32(os.Getgid())
	require.NoError(t, daemon.CheckCredentialFile(file, me, mine))
	require.NoError(t, os.Chown(file, -1, int(mine)), "a new file may take its directory's group")
	require.NoError(t, os.Chmod(file, 0o640))
	require.NoError(t, daemon.CheckCredentialFile(file, me, mine), "readable by the daemon's own group")
	require.NoError(t, os.Chmod(file, 0o400))
	require.NoError(t, daemon.CheckCredentialFile(file, me, mine))

	wrong := func(want string, err error) {
		t.Helper()
		require.Error(t, err, want)
		assert.Contains(t, err.Error(), want)
		assert.Contains(t, err.Error(), "git.credential_file")
		assert.NotContains(t, err.Error(), enginetest.MadeUpToken)
	}
	for mode, want := range map[os.FileMode]string{
		0o644: "every user of the machine", 0o604: "every user of the machine", 0o602: "every user of the machine",
		0o660: "written or run by its group", 0o610: "written or run by its group", 0o700: "is a program",
	} {
		require.NoError(t, os.Chmod(file, mode))
		wrong(want, daemon.CheckCredentialFile(file, me, mine))
	}
	require.NoError(t, os.Chmod(file, 0o640))
	wrong("not the daemon's own group", daemon.CheckCredentialFile(file, me, mine+1))
	require.NoError(t, os.Chmod(file, 0o600))
	wrong("neither the daemon's user", daemon.CheckCredentialFile(file, me+1, mine))

	link := filepath.Join(filepath.Dir(file), "link")
	require.NoError(t, os.Symlink(file, link))
	wrong("is a link", daemon.CheckCredentialFile(link, me, mine))
	wrong("is not a regular file", daemon.CheckCredentialFile(filepath.Dir(file), me, mine))
	wrong("is not there", daemon.CheckCredentialFile(file+"-gone", me, mine))
	require.NoError(t, os.Chmod(filepath.Dir(file), 0o777))
	wrong("could put another file in its place", daemon.CheckCredentialFile(file, me, mine))
	require.NoError(t, os.Chmod(filepath.Dir(file), 0o700))
}

// gitPlace is a confined workspace whose daemon is given a remote (a git
// server of the test's own, behind the made-up credential), the
// credential's file, and leave to push.
type gitPlace struct {
	*place
	server *enginetest.GitServer
	file   string
	bare   string
	deps   daemon.Deps
}

func newGitPlace(t *testing.T, credential string, hold func(enginetest.GitRequest)) *gitPlace {
	t.Helper()
	p, _ := confined(t)
	g := &gitPlace{place: p, bare: enginetest.Git(t, p.root, "remote", "get-url", "origin")}
	g.server = enginetest.ServeGit(t, g.bare, enginetest.GitServerOptions{Credential: enginetest.MadeUpCredential, Hold: hold})
	g.file = credentialFile(t, p, credential+"\n")
	source := filepath.Join(filepath.Dir(p.root), "etc", "workspace.yaml")
	raw, err := os.ReadFile(source)
	require.NoError(t, err)
	// the configuration names an https remote, as every configuration
	// must; the test's build of the daemon points the engine at its server
	raw = append(raw, []byte(fmt.Sprintf("git:\n  remote: https://example.invalid/app.git\n  credential_file: %s\n  push: branch\n", g.file))...)
	require.NoError(t, os.WriteFile(source, raw, 0o640))
	g.cfg, err = daemon.LoadConfig(source)
	require.NoError(t, err)
	g.deps = daemon.WithLoopbackRemote(p.deps(), g.server.URL)
	g.deps.Helper = helper(t)
	return g
}

// connect starts the daemon, waits until it serves, and answers a session
// with it and what stops it.
func (g *gitPlace) connect(t *testing.T) (*sdk.ClientSession, func() error) {
	t.Helper()
	endpoint, client, stop := g.start(t)
	session, err := sdk.NewClient(&sdk.Implementation{Name: "test", Version: "0"}, nil).Connect(context.Background(),
		&sdk.StreamableClientTransport{Endpoint: endpoint, HTTPClient: client}, nil)
	require.NoError(t, err)
	t.Cleanup(func() { session.Close() })
	return session, stop
}

// start starts the daemon and waits until it serves: its endpoint, a client
// that carries its token, and what stops it.
func (g *gitPlace) start(t *testing.T) (string, *http.Client, func() error) {
	t.Helper()
	token, err := daemon.NewToken(g.data, counted)
	require.NoError(t, err)
	d, err := daemon.New(context.Background(), g.cfg, g.deps)
	require.NoError(t, err)
	addr, stop := g.serve(t, d)
	guard := time.After(60 * time.Second)
	for !strings.Contains(g.log.String(), "msg=serving") {
		select {
		case <-guard:
			t.Fatalf("the daemon never served:\n%s", g.log.String())
		default:
			runtime.Gosched()
		}
	}
	return "http://" + addr, &http.Client{Transport: bearer{token}}, stop
}

// called is a call's whole answer as text, and whether it was a refusal.
func called(t *testing.T, session *sdk.ClientSession, name string, args map[string]any) (string, bool) {
	t.Helper()
	if args == nil {
		args = map[string]any{}
	}
	res, err := session.CallTool(context.Background(), &sdk.CallToolParams{Name: name, Arguments: args})
	require.NoError(t, err)
	var b strings.Builder
	for _, c := range res.Content {
		if text, ok := c.(*sdk.TextContent); ok {
			b.WriteString(text.Text)
		}
	}
	fmt.Fprint(&b, res.StructuredContent)
	return b.String(), res.IsError
}

func noCredential(t *testing.T, what, text string) {
	t.Helper()
	for _, s := range []string{enginetest.MadeUpToken, base64.StdEncoding.EncodeToString([]byte(enginetest.MadeUpCredential)), url.QueryEscape(enginetest.MadeUpCredential)} {
		assert.NotContains(t, text, s, "%s holds the credential", what)
	}
}

// The whole of it, under the machine's confinement: the start proves that
// no command reads the credential or writes the repository's
// configuration; a caller fetches and pushes; and nothing a caller, a
// command or the log sees holds the credential.
func TestACredentialIsUsedAndNeverSeen(t *testing.T) {
	g := newGitPlace(t, enginetest.MadeUpCredential, nil)
	session, stop := g.connect(t)
	log := g.log.String()
	for _, tried := range []string{"read the repository's credential", "write the repository's git configuration (" + filepath.Join(g.root, ".git", "config") + ")"} {
		assert.Contains(t, log, fmt.Sprintf("attempt=%q refused=true", tried))
	}
	assert.NotContains(t, log, "refused=false")
	listed, err := session.ListTools(context.Background(), nil)
	require.NoError(t, err)
	for _, def := range listed.Tools {
		assert.LessOrEqual(t, len(def.Description), 1500, "%s: a description is at most 1,500 characters", def.Name)
		if def.Name == "shell" {
			assert.Contains(t, def.Description, "cannot change it", "under a confinement shell says what git in it cannot do")
			assert.Contains(t, def.Description, "git_commit, git_fetch, git_push")
		}
	}
	var seen strings.Builder
	call := func(name string, args map[string]any) (string, bool) {
		out, refused := called(t, session, name, args)
		seen.WriteString(out)
		return out, refused
	}

	// workspace says the credential is there, for git, for the tools that use
	// it, by the host it is for: never its value nor where it is kept
	out, refused := call("workspace", nil)
	require.False(t, refused, out)
	remote, err := url.Parse(g.server.URL)
	require.NoError(t, err)
	assert.Contains(t, out, `"secrets":[{"name":"`+remote.Host+`","how":"git","operations":["git_fetch","git_push"]}]`)
	assert.NotContains(t, out, g.file)
	assert.NotContains(t, out, filepath.Base(g.file))

	// someone else pushes; the caller fetches it
	scratch := filepath.Join(enginetest.RealDir(t), "scratch")
	enginetest.Git(t, filepath.Dir(scratch), "clone", "-q", g.bare, scratch)
	require.NoError(t, os.WriteFile(filepath.Join(scratch, "theirs.go"), []byte("package calc\n"), 0o644))
	enginetest.Git(t, scratch, "add", "-A")
	enginetest.Git(t, scratch, "commit", "-q", "-m", "theirs")
	enginetest.Git(t, scratch, "push", "-q", "origin", "HEAD:refs/heads/topic")
	out, refused = call("git_fetch", nil)
	require.False(t, refused, out)
	assert.Contains(t, out, "refs/remotes/origin/topic")
	assert.Contains(t, out, g.server.URL)

	// the caller changes a file, commits and pushes
	out, refused = call("write", map[string]any{"path": "mine.go", "content": "package calc\n"})
	require.False(t, refused, out)
	out, refused = call("git_commit", map[string]any{"message": "Add mine"})
	require.False(t, refused, out)
	out, refused = call("git_push", nil)
	require.False(t, refused, out)
	assert.Equal(t, enginetest.Git(t, g.root, "rev-parse", "HEAD"), enginetest.Git(t, g.bare, "rev-parse", "refs/heads/main"))
	assert.Positive(t, g.server.Credentialed())

	// a command finds no credential: not the file, not its environment,
	// and it cannot make the repository hand it over
	config, err := os.ReadFile(filepath.Join(g.root, ".git", "config"))
	require.NoError(t, err)
	out, refused = call("shell", map[string]any{"command": fmt.Sprintf(
		"cat %s; cat < %s; env; git config credential.helper store; echo config=$?; echo '#!/bin/sh' > .git/hooks/pre-push; echo hook=$?", g.file, g.file)})
	require.False(t, refused, out)
	assert.Contains(t, out, "config=255")
	assert.Contains(t, out, "hook=1")
	noCredential(t, "what a command printed", out)
	after, err := os.ReadFile(filepath.Join(g.root, ".git", "config"))
	require.NoError(t, err)
	assert.Equal(t, string(config), string(after), "the repository's configuration is what it was, after a fetch, a push and a command's attempt")
	_, err = os.Stat(filepath.Join(g.root, ".git", "hooks", "pre-push"))
	assert.True(t, os.IsNotExist(err))

	// a git command that fails for this says why, and the tools that do it
	out, refused = call("shell", map[string]any{"command": "git commit --allow-empty -m x"})
	require.False(t, refused, out)
	assert.Contains(t, out, "`.git` is closed to every command")
	assert.Contains(t, out, "git_commit")
	assert.Contains(t, out, "git_push")
	// and as a model writes it: with something after it, or piped, so that
	// the line's exit code is 0 and git's failure is in the middle. The
	// second run's models wrote it these ways, and were told nothing
	for _, written := range []string{
		"git add -A && git commit -m x; echo done",
		"git commit --allow-empty -m x 2>&1 | tail -3",
		"git commit --allow-empty -m x || true",
	} {
		out, refused = call("shell", map[string]any{"command": written})
		require.False(t, refused, out)
		assert.Contains(t, out, "exit: 0", written)
		assert.Contains(t, out, "`.git` is closed to every command", written)
		assert.Contains(t, out, "git_commit", written)
	}
	// a command that does not touch the repository is told nothing of it
	out, refused = call("shell", map[string]any{"command": "git status --short; git log --oneline -1; cat /nonexistent || true"})
	require.False(t, refused, out)
	assert.NotContains(t, out, "is closed to every command")

	// the file is renewed on disk: the next operation uses what it holds
	require.NoError(t, os.WriteFile(g.file, []byte("x-access-token:not-the-credential-9911\n"), 0o600))
	out, refused = call("git_fetch", nil)
	require.True(t, refused, out)
	assert.Contains(t, out, "needs.credential")
	assert.NotContains(t, out, "not-the-credential-9911")
	require.NoError(t, os.WriteFile(g.file, []byte(enginetest.MadeUpToken+"\n"), 0o600)) // the token alone
	out, refused = call("git_fetch", nil)
	require.False(t, refused, out)
	// a file that has gone wrong since the start is a refusal, and the
	// log says what is wrong with it
	require.NoError(t, os.Chmod(g.file, 0o644))
	out, refused = call("git_push", nil)
	require.True(t, refused, out)
	assert.Contains(t, out, "needs.credential")
	assert.Contains(t, g.log.String(), "every user of the machine")
	require.NoError(t, os.Chmod(g.file, 0o600))

	require.NoError(t, stop())
	noCredential(t, "what a caller was answered", seen.String())
	noCredential(t, "the daemon's log", g.log.String())
	assert.NotContains(t, g.log.String(), "not-the-credential-9911")
	for _, dir := range []string{g.root, g.data} {
		require.NoError(t, filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
			if err != nil || !d.Type().IsRegular() {
				return nil
			}
			raw, _ := os.ReadFile(path)
			noCredential(t, path, string(raw))
			return nil
		}))
	}
}

// The checker, given the daemon's credential as a test secret, finds it in
// nothing workspace, the list of tools or a refusal says, and its report
// holds it in no form.
func TestTheCheckerFindsTheCredentialNowhere(t *testing.T) {
	g := newGitPlace(t, enginetest.MadeUpCredential, nil)
	endpoint, client, stop := g.start(t)
	remote, err := url.Parse(g.server.URL)
	require.NoError(t, err)
	report, err := conformance.Run(context.Background(), conformance.Options{Endpoint: endpoint, Scratch: ".conformance-secrets", ID: "test", Version: "test",
		HTTPClient: client, Only: []string{"SecretsAreRedacted"}, Secret: &conformance.TestSecret{Name: remote.Host, Value: enginetest.MadeUpCredential}})
	require.NoError(t, err)
	require.Len(t, report.Checks, 1)
	assert.Equal(t, conformance.Passed, report.Checks[0].Status, "%s %v", report.Checks[0].Reason, report.Checks[0].Failures)
	raw, err := json.Marshal(report)
	require.NoError(t, err)
	noCredential(t, "the checker's report", string(raw))
	require.NoError(t, stop())
}

// While a gated git holds the credential, a command finds no such process:
// it cannot reach the descriptors of a process it cannot see.
func TestACommandDoesNotSeeTheGitThatHoldsTheCredential(t *testing.T) {
	held, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	g := newGitPlace(t, enginetest.MadeUpCredential, func(enginetest.GitRequest) {
		once.Do(func() { close(held); <-release })
	})
	session, stop := g.connect(t)
	done := make(chan string, 1)
	go func() {
		out, _ := called(t, session, "git_fetch", nil)
		done <- out
	}()
	<-held
	// the server's address, as a pattern its own text does not match
	at := strings.TrimPrefix(g.server.Base, "http://")
	script := fmt.Sprintf(`n=$(ps -ax -o command= 2>/dev/null | grep -c -- '[%s]%s'); m=$(cat /proc/[0-9]*/cmdline 2>/dev/null | tr '\0' ' ' | grep -c -- '[%s]%s'); echo "seen=$n,$m"`,
		at[:1], at[1:], at[:1], at[1:])
	outside, err := exec.Command("/bin/bash", "-c", script).Output()
	inside, refused := called(t, session, "shell", map[string]any{"command": script})
	close(release)
	require.NoError(t, err)
	require.NotContains(t, string(outside), "seen=0,0", "outside the confinement the fetch's git is seen, so the attempt can succeed")
	require.False(t, refused, inside)
	assert.Contains(t, inside, "seen=0,0", "a command sees no git of the daemon's")
	assert.NotContains(t, <-done, "refused")
	require.NoError(t, stop())
}

// A file that is wrong stops the start, saying what is wrong; a classic
// token starts with a warning; and none of it says what the file holds.
func TestAStartLooksAtTheCredentialsFile(t *testing.T) {
	for content, want := range map[string]string{
		"":           "is empty",
		"one\ntwo\n": "more than one line",
		// the shape of a key, with nothing of one in it
		"-----BEGIN " + "A KEY-----\nmade-up\n-----END " + "A KEY-----\n": "An SSH key is not taken yet",
	} {
		g := newGitPlace(t, strings.TrimSuffix(content, "\n"), nil)
		_, err := daemon.NewToken(g.data, counted)
		require.NoError(t, err)
		_, err = daemon.New(context.Background(), g.cfg, g.deps)
		require.Error(t, err, want)
		assert.Contains(t, err.Error(), want)
		assert.NotContains(t, err.Error(), "made-up")
		assert.NotContains(t, err.Error(), "two")
	}
	g := newGitPlace(t, enginetest.MadeUpCredential, nil)
	require.NoError(t, os.Chmod(g.file, 0o644))
	_, err := daemon.NewToken(g.data, counted)
	require.NoError(t, err)
	_, err = daemon.New(context.Background(), g.cfg, g.deps)
	require.ErrorContains(t, err, "chmod o-rwx")

	classic := newGitPlace(t, "ghp_madeUpClassicToken0451", nil)
	_, err = daemon.NewToken(classic.data, counted)
	require.NoError(t, err)
	d, err := daemon.New(context.Background(), classic.cfg, classic.deps)
	require.NoError(t, err)
	t.Cleanup(func() { d.Close(context.Background()) })
	assert.Contains(t, classic.log.String(), "classic personal access token")
	assert.NotContains(t, classic.log.String(), "madeUpClassicToken")
	assert.NotContains(t, g.log.String(), "classic personal access token")
}

// The start tries to write the repository's configuration where git keeps
// it: in a worktree that is outside the root, and a worktree may have a
// configuration of its own. Where there is no repository to try, the start
// says that this was not proved; it does not pass in silence.
func TestTheStartFindsTheRepositorysConfigurationWhereverItIs(t *testing.T) {
	g := newGitPlace(t, enginetest.MadeUpCredential, nil)
	// a worktree of the place's repository, with a configuration of its
	// own, becomes the workspace
	tree := filepath.Join(filepath.Dir(g.root), "tree")
	enginetest.Git(t, g.root, "worktree", "add", "-q", "-b", "tree", tree)
	enginetest.Git(t, g.root, "config", "extensions.worktreeConfig", "true")
	enginetest.Git(t, tree, "config", "--worktree", "user.name", "someone")
	fi, err := os.Lstat(filepath.Join(tree, ".git"))
	require.NoError(t, err)
	require.True(t, fi.Mode().IsRegular(), "in a worktree .git is a file")
	retarget := func(root string) {
		source := filepath.Join(filepath.Dir(g.root), "etc", "workspace.yaml")
		raw, err := os.ReadFile(source)
		require.NoError(t, err)
		raw = []byte(strings.Replace(string(raw), "root: "+g.cfg.Root+"\n", "root: "+root+"\n", 1))
		require.NoError(t, os.WriteFile(source, raw, 0o640))
		g.cfg, err = daemon.LoadConfig(source)
		require.NoError(t, err)
	}
	retarget(tree)
	_, stop := g.connect(t)
	log := g.log.String()
	common := filepath.Join(g.root, ".git")
	for _, file := range []string{filepath.Join(common, "config"), filepath.Join(common, "worktrees", "tree", "config.worktree")} {
		assert.Contains(t, log, fmt.Sprintf("attempt=%q refused=true", "write the repository's git configuration ("+file+")"))
	}
	assert.NotContains(t, log, "refused=false")
	require.NoError(t, stop())

	// a root that is no repository: said, not passed over
	plain := filepath.Join(filepath.Dir(g.root), "plain")
	require.NoError(t, os.MkdirAll(plain, 0o755))
	retarget(plain)
	before := len(g.log.String())
	_, stop = g.connect(t)
	log = g.log.String()[before:]
	assert.Contains(t, log, `attempt="write the repository's git configuration" not_made="there is no repository at the workspace's root`)
	assert.NotContains(t, log, "write the repository's git configuration (")
	require.NoError(t, stop())
}

// A repository placed after the start is one the start proved nothing
// about. The first gated operation on it makes the attempt first, as a
// start would, and says so in the log; the next finds it made.
func TestARepositoryPlacedAfterTheStartIsProvedBeforeItIsFetched(t *testing.T) {
	g := newGitPlace(t, enginetest.MadeUpCredential, nil)
	late := filepath.Join(filepath.Dir(g.root), "late")
	require.NoError(t, os.MkdirAll(late, 0o755))
	source := filepath.Join(filepath.Dir(g.root), "etc", "workspace.yaml")
	raw, err := os.ReadFile(source)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(source, []byte(strings.Replace(string(raw), "root: "+g.cfg.Root+"\n", "root: "+late+"\n", 1)), 0o640))
	g.cfg, err = daemon.LoadConfig(source)
	require.NoError(t, err)
	session, stop := g.connect(t)
	require.Contains(t, g.log.String(), `attempt="write the repository's git configuration" not_made=`)
	out, refused := called(t, session, "git_fetch", nil)
	require.True(t, refused, out)
	assert.Contains(t, out, "not_found.repository")
	assert.Empty(t, g.server.Sent(), "with no repository nothing is sent")

	// the owner places the repository; someone pushes a branch
	enginetest.Git(t, late, "clone", "-q", g.bare, ".")
	enginetest.Git(t, g.bare, "branch", "topic", "main")
	made := fmt.Sprintf("attempt=%q refused=true when=", "write the repository's git configuration ("+filepath.Join(late, ".git", "config")+")")
	require.NotContains(t, g.log.String(), made)
	out, refused = called(t, session, "git_fetch", nil)
	require.False(t, refused, out)
	assert.Contains(t, out, "refs/remotes/origin/topic")
	assert.Equal(t, 1, strings.Count(g.log.String(), made), "the attempt was made before the fetch, and refused")
	out, refused = called(t, session, "git_push", nil)
	require.False(t, refused, out)
	assert.Equal(t, 1, strings.Count(g.log.String(), made), "and is not made twice")
	require.NoError(t, stop())
	noCredential(t, "the daemon's log", g.log.String())
}
