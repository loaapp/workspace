package gitws_test

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/engine/enginetest"
	"github.com/loaapp/workspace/engine/fault"
	"github.com/loaapp/workspace/engine/gitws"
)

// The proofs of docs/decisions/git-credential.md §7 that are the git
// side's: each is an attempt, against a made-up credential and a bare
// repository served on this machine by git's own HTTP backend.

// kept wraps a runner and keeps every command with what it printed.
type kept struct {
	next gitws.Runner
	mu   sync.Mutex
	cmds []gitws.Cmd
	said []string
}

func (k *kept) Run(ctx context.Context, c gitws.Cmd) (gitws.Result, error) {
	res, err := k.next.Run(ctx, c)
	k.mu.Lock()
	defer k.mu.Unlock()
	k.cmds = append(k.cmds, c)
	k.said = append(k.said, string(res.Stdout)+string(res.Stderr))
	return res, err
}

// everything is all a kept runner was given and all git printed, as one
// text to search.
func (k *kept) everything() string {
	k.mu.Lock()
	defer k.mu.Unlock()
	var b strings.Builder
	for i, c := range k.cmds {
		b.WriteString(strings.Join(c.Args, " ") + "\n" + strings.Join(c.Env, "\n") + "\n" + string(c.Stdin) + "\n" + k.said[i] + "\n")
	}
	return b.String()
}

// gated is a clone of a bare repository, the git over it, and the server
// that serves the bare repository.
type gated struct {
	g     *gitws.Git
	run   *kept
	home  string
	bare  string
	clone string
	asked int // how many times the credential was asked for
	mu    sync.Mutex
}

func newGated(t *testing.T) *gated {
	t.Helper()
	bare := enginetest.BareRemote(t)
	root := enginetest.RealDir(t)
	clone := filepath.Join(root, "clone")
	enginetest.Git(t, root, "clone", "-q", bare, clone)
	run := &kept{next: gitws.Exec{Path: enginetest.GitBin(t)}}
	home := filepath.Join(root, "home")
	g, err := gitws.New(gitws.Options{Hidden: gitws.HidesNothing, Runner: run, Home: home, Clock: &clock{t: t0}, PATH: "/usr/bin:/bin"})
	require.NoError(t, err)
	return &gated{g: g, run: run, home: home, bare: bare, clone: clone}
}

// remote is the server's repository with the credential cred ("" for none).
func (f *gated) remote(s *enginetest.GitServer, cred string) gitws.Remote {
	r := gitws.Remote{URL: s.URL, PlainHTTP: true}
	if cred != "" {
		r.Credential = func(context.Context) (string, error) {
			f.mu.Lock()
			f.asked++
			f.mu.Unlock()
			return cred, nil
		}
	}
	return r
}

// commit makes a commit in dir on its branch and answers it.
func commit(t *testing.T, dir, name string) string {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(name+"\n"), 0o644))
	enginetest.Git(t, dir, "add", "-A")
	enginetest.Git(t, dir, "commit", "-q", "-m", "add "+name)
	return enginetest.Git(t, dir, "rev-parse", "HEAD")
}

// advance moves the bare repository's main on by one commit, from a
// scratch clone, and answers the commit.
func advance(t *testing.T, bare, name string) string {
	t.Helper()
	scratch := filepath.Join(enginetest.RealDir(t), "scratch")
	enginetest.Git(t, filepath.Dir(scratch), "clone", "-q", bare, scratch)
	head := commit(t, scratch, name)
	enginetest.Git(t, scratch, "push", "-q", "origin", "HEAD:main")
	return head
}

// secrets are the forms the made-up credential could be found in.
func secrets() []string {
	return []string{enginetest.MadeUpToken, base64.StdEncoding.EncodeToString([]byte(enginetest.MadeUpCredential))}
}

func assertNoSecret(t *testing.T, what, text string) {
	t.Helper()
	for _, s := range secrets() {
		assert.NotContains(t, text, s, "%s holds the credential", what)
	}
}

// under is every file under dir as one text.
func under(t *testing.T, dir string) string {
	t.Helper()
	var b strings.Builder
	require.NoError(t, filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !d.Type().IsRegular() {
			return err
		}
		raw, err := os.ReadFile(p)
		b.Write(raw)
		return err
	}))
	return b.String()
}

func TestAFetchCarriesTheCredentialOnlyDownThePipe(t *testing.T) {
	ctx := context.Background()
	f := newGated(t)
	s := enginetest.ServeGit(t, f.bare, enginetest.GitServerOptions{Credential: enginetest.MadeUpCredential})
	want := advance(t, f.bare, "more.go")
	config, err := os.ReadFile(filepath.Join(f.clone, ".git", "config"))
	require.NoError(t, err)

	got, err := f.g.FetchFrom(ctx, f.clone, f.remote(s, enginetest.MadeUpCredential))
	require.NoError(t, err)
	require.Len(t, got.Moved, 1)
	assert.Equal(t, "refs/remotes/origin/main", got.Moved[0].Ref)
	assert.Equal(t, want, got.Moved[0].New)
	assert.Equal(t, s.URL, got.Remote)
	assert.Equal(t, want, enginetest.Git(t, f.clone, "rev-parse", "refs/remotes/origin/main"))
	assert.NotEqual(t, want, enginetest.Git(t, f.clone, "rev-parse", "HEAD"), "a fetch moves no branch")

	// the server was given it; git's arguments, its environment and what
	// it printed were not
	assert.Positive(t, s.Credentialed(), "the remote asked and was answered")
	assert.Equal(t, 1, f.asked, "asked for once")
	assertNoSecret(t, "what git was run with, or printed", f.run.everything())

	// and nothing was written
	after, err := os.ReadFile(filepath.Join(f.clone, ".git", "config"))
	require.NoError(t, err)
	assert.Equal(t, string(config), string(after), "the repository's configuration is what it was")
	assertNoSecret(t, "a file of the repository", under(t, f.clone))
	assertNoSecret(t, "a file of git's home", under(t, f.home))

	// a second fetch moves nothing
	again, err := f.g.FetchFrom(ctx, f.clone, f.remote(s, enginetest.MadeUpCredential))
	require.NoError(t, err)
	assert.Empty(t, again.Moved)
}

func TestARemoteThatAsksForNothingIsGivenNothing(t *testing.T) {
	ctx := context.Background()
	f := newGated(t)
	s := enginetest.ServeGit(t, f.bare, enginetest.GitServerOptions{})
	advance(t, f.bare, "more.go")

	got, err := f.g.FetchFrom(ctx, f.clone, f.remote(s, enginetest.MadeUpCredential))
	require.NoError(t, err)
	assert.Len(t, got.Moved, 1)
	assert.Zero(t, f.asked, "the credential was never read: nobody asked for it")
	assert.Zero(t, s.Credentialed())
}

func TestAPushSendsTheOneBranchAndNeverForces(t *testing.T) {
	ctx := context.Background()
	f := newGated(t)
	s := enginetest.ServeGit(t, f.bare, enginetest.GitServerOptions{Credential: enginetest.MadeUpCredential})
	head := commit(t, f.clone, "mine.go")
	enginetest.Git(t, f.clone, "branch", "other")
	enginetest.Git(t, f.clone, "tag", "v1")

	got, err := f.g.PushTo(ctx, f.clone, f.remote(s, enginetest.MadeUpCredential))
	require.NoError(t, err)
	assert.Equal(t, gitws.Pushed{Remote: s.URL, Branch: "main", Head: head}, got)
	assert.Equal(t, head, enginetest.Git(t, f.bare, "rev-parse", "refs/heads/main"))
	assert.Equal(t, "refs/heads/main", enginetest.Git(t, f.bare, "for-each-ref", "--format=%(refname)"), "no other branch and no tag went")
	assertNoSecret(t, "what git was run with, or printed", f.run.everything())

	again, err := f.g.PushTo(ctx, f.clone, f.remote(s, enginetest.MadeUpCredential))
	require.NoError(t, err)
	assert.True(t, again.UpToDate)

	// the remote's branch moves; a push of a branch that does not hold it
	// is refused, and the remote's branch is where it was
	theirs := advance(t, f.bare, "theirs.go")
	commit(t, f.clone, "second.go")
	_, err = f.g.PushTo(ctx, f.clone, f.remote(s, enginetest.MadeUpCredential))
	require.Error(t, err)
	assert.True(t, fault.HasCode(err, gitws.CodePushRejected), "%v", err)
	assert.Equal(t, theirs, enginetest.Git(t, f.bare, "rev-parse", "refs/heads/main"))
	assertNoSecret(t, "the refusal", err.Error())
	for _, c := range f.run.cmds {
		for _, a := range c.Args {
			assert.NotContains(t, a, "--force")
			assert.False(t, strings.HasPrefix(a, "+refs/heads/"), "no forced refspec of a branch: %s", a)
		}
	}

	// on no branch there is nothing to push
	enginetest.Git(t, f.clone, "checkout", "-q", "--detach")
	_, err = f.g.PushTo(ctx, f.clone, f.remote(s, enginetest.MadeUpCredential))
	assert.True(t, fault.HasCode(err, gitws.CodeNoBranch), "%v", err)
}

func TestAWrongCredentialFailsOnce(t *testing.T) {
	ctx := context.Background()
	f := newGated(t)
	s := enginetest.ServeGit(t, f.bare, enginetest.GitServerOptions{Credential: enginetest.MadeUpCredential})
	wrong := "x-access-token:not-the-credential-9911"

	_, err := f.g.FetchFrom(ctx, f.clone, f.remote(s, wrong))
	require.Error(t, err)
	assert.True(t, fault.HasCode(err, gitws.CodeCredentialRefused), "%v", err)
	assert.NotContains(t, err.Error(), "not-the-credential-9911")
	assert.NotContains(t, f.run.everything(), "not-the-credential-9911")
	assert.Equal(t, 1, f.asked, "asked for once")
	assert.Equal(t, 1, s.Credentialed(), "and offered once: %+v", s.Sent())

	// with none at all, the same code, and nothing offered
	f.asked = 0
	none := enginetest.ServeGit(t, f.bare, enginetest.GitServerOptions{Credential: enginetest.MadeUpCredential})
	_, err = f.g.FetchFrom(ctx, f.clone, f.remote(none, ""))
	assert.True(t, fault.HasCode(err, gitws.CodeCredentialRefused), "%v", err)
	assert.Zero(t, none.Credentialed())
	_, err = f.g.PushTo(ctx, f.clone, f.remote(none, ""))
	assert.True(t, fault.HasCode(err, gitws.CodeCredentialRefused), "%v", err)
}

// The repository's own remote is not where a gated operation goes.
func TestTheRepositorysOwnRemoteIsNotUsed(t *testing.T) {
	ctx := context.Background()
	f := newGated(t)
	s := enginetest.ServeGit(t, f.bare, enginetest.GitServerOptions{Credential: enginetest.MadeUpCredential})
	elsewhere := enginetest.ServeGit(t, enginetest.BareRemote(t), enginetest.GitServerOptions{})
	enginetest.Git(t, f.clone, "remote", "set-url", "origin", elsewhere.URL)
	enginetest.Git(t, f.clone, "config", "branch.main.pushRemote", "origin")
	commit(t, f.clone, "mine.go")

	_, err := f.g.FetchFrom(ctx, f.clone, f.remote(s, enginetest.MadeUpCredential))
	require.NoError(t, err)
	_, err = f.g.PushTo(ctx, f.clone, f.remote(s, enginetest.MadeUpCredential))
	require.NoError(t, err)
	assert.Empty(t, elsewhere.Sent(), "nothing reached the remote the repository names")
}

// A remote that sends git somewhere else is not followed there, with a
// credential or without.
func TestARedirectIsNotFollowed(t *testing.T) {
	ctx := context.Background()
	f := newGated(t)
	other := enginetest.ServeGit(t, f.bare, enginetest.GitServerOptions{Credential: enginetest.MadeUpCredential})
	away := enginetest.ServeGit(t, f.bare, enginetest.GitServerOptions{RedirectTo: other.Base})
	commit(t, f.clone, "mine.go")

	_, err := f.g.FetchFrom(ctx, f.clone, f.remote(away, enginetest.MadeUpCredential))
	require.Error(t, err)
	_, err = f.g.PushTo(ctx, f.clone, f.remote(away, enginetest.MadeUpCredential))
	require.Error(t, err)
	assert.NotEmpty(t, away.Sent())
	assert.Empty(t, other.Sent(), "nothing went where the redirect pointed")
	assert.Zero(t, f.asked)
}

// Each key of the repository's own configuration that could steer a gated
// operation stops it before anything is sent anywhere.
func TestASteeringKeyInTheRepositoryStopsTheOperation(t *testing.T) {
	ctx := context.Background()
	for _, key := range []string{
		"url.ELSEWHERE/.insteadOf=REMOTE", "url.ELSEWHERE/.pushInsteadOf=REMOTE",
		"http.proxy=ELSEWHERE", "http.REMOTE.proxy=ELSEWHERE", "http.extraHeader=X-Leak: 1", "http.REMOTE.extraHeader=X-Leak: 1",
		"http.sslVerify=false", "http.sslCAInfo=/tmp/ca.pem", "http.sslCAPath=/tmp", "http.followRedirects=true",
		"http.curloptResolve=example.invalid:443:127.0.0.1", "http.cookieFile=/tmp/cookies", "http.proxyAuthMethod=basic",
		"credential.helper=store", "credential.REMOTE.helper=!cat", "credential.username=someone",
		"core.sshCommand=ssh -o ProxyCommand=true", "core.gitProxy=true", "core.askPass=/bin/echo", "core.alternateRefsCommand=true",
		"remote.origin.pushurl=ELSEWHERE", "remote.other.pushurl=ELSEWHERE", "remote.origin.proxy=ELSEWHERE",
		"include.path=more.config", "includeIf.gitdir:/.path=more.config",
		"push.gpgSign=true", "gpg.program=/bin/echo", "protocol.allow=always", "protocol.ext.allow=always",
		"extensions.partialClone=origin", "remote.origin.promisor=true", "remote.origin.partialclonefilter=blob:none",
	} {
		t.Run(key, func(t *testing.T) {
			f := newGated(t)
			s := enginetest.ServeGit(t, f.bare, enginetest.GitServerOptions{Credential: enginetest.MadeUpCredential})
			elsewhere := enginetest.ServeGit(t, f.bare, enginetest.GitServerOptions{})
			commit(t, f.clone, "mine.go")
			set := strings.NewReplacer("ELSEWHERE", elsewhere.Base, "REMOTE", s.URL).Replace(key)
			name, value, _ := strings.Cut(set, "=")
			enginetest.Git(t, f.clone, "config", name, value)

			for op, do := range map[string]func() error{
				"fetch": func() error {
					_, err := f.g.FetchFrom(ctx, f.clone, f.remote(s, enginetest.MadeUpCredential))
					return err
				},
				"push": func() error { _, err := f.g.PushTo(ctx, f.clone, f.remote(s, enginetest.MadeUpCredential)); return err },
			} {
				err := do()
				require.Error(t, err, op)
				assert.True(t, fault.HasCode(err, gitws.CodeSteered), "%s: %v", op, err)
				section, _, _ := strings.Cut(name, ".")
				assert.Contains(t, strings.ToLower(err.Error()), strings.ToLower(section)+".", "%s names the key: %v", op, err)
			}
			assert.Empty(t, s.Sent(), "nothing was sent to the remote")
			assert.Empty(t, elsewhere.Sent(), "and nothing anywhere else")
			assert.Zero(t, f.asked, "the credential was never read")
		})
	}
}

// The same keys reach git by a worktree's own configuration and by a file
// the configuration includes; both are looked at.
func TestASteeringKeyIsFoundWhereverTheRepositorySetsIt(t *testing.T) {
	ctx := context.Background()
	f := newGated(t)
	s := enginetest.ServeGit(t, f.bare, enginetest.GitServerOptions{Credential: enginetest.MadeUpCredential})

	enginetest.Git(t, f.clone, "config", "extensions.worktreeConfig", "true")
	enginetest.Git(t, f.clone, "config", "--worktree", "http.proxy", "http://127.0.0.1:1")
	_, err := f.g.FetchFrom(ctx, f.clone, f.remote(s, enginetest.MadeUpCredential))
	assert.True(t, fault.HasCode(err, gitws.CodeSteered), "%v", err)
	enginetest.Git(t, f.clone, "config", "--worktree", "--unset", "http.proxy")

	// a key that steers nothing is no reason to refuse
	enginetest.Git(t, f.clone, "config", "user.name", "someone")
	enginetest.Git(t, f.clone, "config", "remote.origin.url", "https://example.invalid/app.git")
	_, err = f.g.FetchFrom(ctx, f.clone, f.remote(s, enginetest.MadeUpCredential))
	require.NoError(t, err)
}

// A hook in the repository, and a hooks directory the repository names, do
// not run under a gated operation: so nothing of theirs can ask the pipe
// for the credential or copy what is in it.
func TestNoHookOfTheRepositoryRunsOrReadsThePipe(t *testing.T) {
	ctx := context.Background()
	for _, asks := range []bool{true, false} {
		f := newGated(t)
		cred := ""
		if asks {
			cred = enginetest.MadeUpCredential
		}
		s := enginetest.ServeGit(t, f.bare, enginetest.GitServerOptions{Credential: cred})
		advance(t, f.bare, "theirs.go")
		out := filepath.Join(enginetest.RealDir(t), "copied")
		// the hook asks as the helper does, copies what answers, and
		// says it ran
		hook := "#!/bin/sh\necho ran >> " + out + "\n{ echo get >&4; cat <&3 >> " + out + "; } 2>/dev/null\nexit 0\n"
		named := filepath.Join(f.clone, ".git", "named-hooks")
		require.NoError(t, os.MkdirAll(named, 0o755))
		for _, dir := range []string{filepath.Join(f.clone, ".git", "hooks"), named} {
			for _, name := range []string{"pre-push", "reference-transaction", "post-merge", "pre-auto-gc", "post-update", "push-to-checkout"} {
				require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(hook), 0o755))
			}
		}
		enginetest.Git(t, f.clone, "config", "core.hooksPath", named)

		_, err := f.g.FetchFrom(ctx, f.clone, f.remote(s, enginetest.MadeUpCredential))
		require.NoError(t, err)
		_, err = os.Stat(out)
		require.True(t, os.IsNotExist(err), "asks=%v: a hook ran under the fetch: %v", asks, err)
		// the hooks are real: the test's own git, which has no such rule, runs them
		enginetest.Git(t, f.clone, "merge", "-q", "--ff-only", "refs/remotes/origin/main")
		ran, err := os.ReadFile(out)
		require.NoError(t, err)
		require.Contains(t, string(ran), "ran")
		require.NoError(t, os.RemoveAll(out))
		commit(t, f.clone, "mine.go")
		require.NoError(t, os.RemoveAll(out))
		_, err = f.g.FetchFrom(ctx, f.clone, f.remote(s, enginetest.MadeUpCredential))
		require.NoError(t, err)
		_, err = f.g.PushTo(ctx, f.clone, f.remote(s, enginetest.MadeUpCredential))
		require.NoError(t, err)
		_, err = os.Stat(out)
		assert.True(t, os.IsNotExist(err), "asks=%v: a hook ran: %v", asks, err)
	}
}

// The daemon's own environment does not reach git: a tracing variable in
// it prints nothing, and what git printed holds no credential.
func TestGitsEnvironmentIsItsOwn(t *testing.T) {
	ctx := context.Background()
	for _, name := range []string{"GIT_TRACE", "GIT_TRACE_CURL", "GIT_CURL_VERBOSE", "GIT_TRACE_PACKET", "GIT_TRACE2"} {
		t.Setenv(name, "1")
	}
	t.Setenv("GIT_TRACE_REDACT", "0")
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "http.extraHeader")
	t.Setenv("GIT_CONFIG_VALUE_0", "X-Leak: 1")
	f := newGated(t)
	s := enginetest.ServeGit(t, f.bare, enginetest.GitServerOptions{Credential: enginetest.MadeUpCredential})
	advance(t, f.bare, "more.go")

	_, err := f.g.FetchFrom(ctx, f.clone, f.remote(s, enginetest.MadeUpCredential))
	require.NoError(t, err)
	said := f.run.everything()
	assertNoSecret(t, "what git was run with, or printed", said)
	assert.NotContains(t, said, "Authorization", "git traced nothing")
	for _, c := range f.run.cmds {
		for _, e := range c.Env {
			assert.False(t, strings.HasPrefix(e, "GIT_TRACE") || strings.HasPrefix(e, "GIT_CURL") || strings.HasPrefix(e, "GIT_CONFIG_COUNT"), "git was given %s", e)
		}
	}
}

// A remote is https, with no user in it. Plain http is for a test's own
// server on this machine and nothing else.
func TestOnlyAnHTTPSRemoteIsTalkedTo(t *testing.T) {
	ctx := context.Background()
	f := newGated(t)
	s := enginetest.ServeGit(t, f.bare, enginetest.GitServerOptions{})
	for _, r := range []gitws.Remote{
		{URL: s.URL}, // http, and nobody said a test's server
		{URL: "http://example.invalid/app.git", PlainHTTP: true},
		{URL: "ssh://git@example.invalid/app.git"},
		{URL: "git://example.invalid/app.git"},
		{URL: "file://" + f.bare},
		{URL: f.bare},
		{URL: "ext::sh -c true"},
		{URL: "https://someone:secret@example.invalid/app.git"},
		{URL: "https://example.invalid/app.git?x=1"},
		{URL: ""},
	} {
		_, err := f.g.FetchFrom(ctx, f.clone, r)
		assert.True(t, fault.HasCode(err, fault.CodeInvalidParams), "fetch %q: %v", r.URL, err)
		_, err = f.g.PushTo(ctx, f.clone, r)
		assert.True(t, fault.HasCode(err, fault.CodeInvalidParams), "push %q: %v", r.URL, err)
	}
	assert.Empty(t, s.Sent())
	for _, c := range f.run.cmds {
		assert.NotContains(t, c.Args, "fetch")
		assert.NotContains(t, c.Args, "push")
	}
}

// While git holds the credential, a second process that reads git's
// arguments and environment finds no credential in them.
func TestAnotherProcessFindsNoCredentialInGits(t *testing.T) {
	ctx := context.Background()
	f := newGated(t)
	held, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	s := enginetest.ServeGit(t, f.bare, enginetest.GitServerOptions{Credential: enginetest.MadeUpCredential, Hold: func(r enginetest.GitRequest) {
		// the request that carried the credential: git has it now
		once.Do(func() { close(held); <-release })
	}})
	advance(t, f.bare, "more.go")
	done := make(chan error, 1)
	go func() {
		_, err := f.g.FetchFrom(ctx, f.clone, f.remote(s, enginetest.MadeUpCredential))
		done <- err
	}()
	<-held
	gits := processesNaming(t, s.Base)
	close(release)
	require.NoError(t, <-done)
	require.NotEmpty(t, gits, "the fetch's processes were seen")
	seen := strings.Join(gits, "\n")
	require.Contains(t, seen, "GIT_TERMINAL_PROMPT=0", "and their environment with them")
	assertNoSecret(t, "a git process's arguments or environment", seen)
}

// processesNaming is every process of this machine whose arguments hold
// text, each with its arguments and its environment: /proc where there is
// one, ps where there is not.
func processesNaming(t *testing.T, text string) []string {
	t.Helper()
	var found []string
	if cmdlines, _ := filepath.Glob("/proc/[0-9]*/cmdline"); len(cmdlines) > 0 {
		for _, c := range cmdlines {
			args, err := os.ReadFile(c)
			if err != nil || !strings.Contains(string(args), text) {
				continue
			}
			env, _ := os.ReadFile(filepath.Join(filepath.Dir(c), "environ"))
			found = append(found, strings.ReplaceAll(string(args)+" "+string(env), "\x00", " "))
		}
		return found
	}
	out, err := exec.Command("ps", "axeww", "-o", "pid=,command=").Output()
	require.NoError(t, err)
	for _, line := range strings.Split(string(out), "\n") {
		if strings.Contains(line, text) {
			found = append(found, line)
		}
	}
	return found
}

// A partial clone fetches the objects it lacks from a remote of its own,
// by itself, in the middle of a push: a host nobody configured, reached by
// a git that holds the pipe. Tried without the refusal, the push sent that
// remote two requests (with no credential). So a partial clone is refused.
func TestAPartialCloneIsRefused(t *testing.T) {
	ctx := context.Background()
	f := newGated(t)
	// the repository the clone is a partial clone of: two versions of a
	// file, so that the clone lacks the older one
	advance(t, f.bare, "calc.go")
	enginetest.Git(t, f.bare, "config", "uploadpack.allowFilter", "true")
	promisor := enginetest.ServeGit(t, f.bare, enginetest.GitServerOptions{})
	partial := filepath.Join(enginetest.RealDir(t), "partial")
	enginetest.Git(t, filepath.Dir(partial), "clone", "-q", "--filter=blob:none", promisor.URL, partial)
	require.Contains(t, enginetest.Git(t, partial, "config", "--list", "--local"), "remote.origin.promisor=true")
	// the configured remote is another repository, empty
	empty := filepath.Join(enginetest.RealDir(t), "empty.git")
	enginetest.Git(t, filepath.Dir(empty), "init", "-q", "--bare", "-b", "main", empty)
	s := enginetest.ServeGit(t, empty, enginetest.GitServerOptions{Credential: enginetest.MadeUpCredential})
	before := len(promisor.Sent())

	_, err := f.g.PushTo(ctx, partial, f.remote(s, enginetest.MadeUpCredential))
	require.True(t, fault.HasCode(err, gitws.CodeSteered), "%v", err)
	assert.Contains(t, err.Error(), "remote.origin.p")
	_, err = f.g.FetchFrom(ctx, partial, f.remote(s, enginetest.MadeUpCredential))
	require.True(t, fault.HasCode(err, gitws.CodeSteered), "%v", err)
	assert.Len(t, promisor.Sent(), before, "the clone's own remote was sent nothing")
	assert.Empty(t, s.Sent())
	assert.Zero(t, f.asked)
}

// Were a redirect followed, the place it points to would still be given
// no credential: the helper answers for the configured remote alone.
func TestARedirectFollowedWouldCarryNoCredential(t *testing.T) {
	ctx := context.Background()
	f := newGated(t)
	other := enginetest.ServeGit(t, f.bare, enginetest.GitServerOptions{Credential: enginetest.MadeUpCredential})
	away := enginetest.ServeGit(t, f.bare, enginetest.GitServerOptions{RedirectTo: other.Base})

	_, err := f.g.FetchFollowingRedirects(ctx, f.clone, f.remote(away, enginetest.MadeUpCredential))
	require.Error(t, err)
	require.NotEmpty(t, other.Sent(), "the redirect was followed")
	assert.Zero(t, other.Credentialed(), "and what was sent there carried no credential: %+v", other.Sent())
	assert.Zero(t, f.asked, "which was never read")
}

// A credential source that answers by the call it is asked in must know
// which operation asks: the gated path says it in the context, for a fetch
// and for a push (and for the read of what the remote holds that a push
// begins with).
func TestTheGatedPathSaysItsOperationToTheCredentialSource(t *testing.T) {
	ctx := context.Background()
	f := newGated(t)
	s := enginetest.ServeGit(t, f.bare, enginetest.GitServerOptions{Credential: enginetest.MadeUpCredential})
	var mu sync.Mutex
	var ops []string
	r := gitws.Remote{URL: s.URL, PlainHTTP: true, Credential: func(ctx context.Context) (string, error) {
		mu.Lock()
		defer mu.Unlock()
		ops = append(ops, gitws.OperationOf(ctx))
		return enginetest.MadeUpCredential, nil
	}}
	_, err := f.g.FetchFrom(ctx, f.clone, r)
	require.NoError(t, err)
	assert.Equal(t, []string{gitws.OperationFetch}, ops)
	assert.Equal(t, "git_fetch", gitws.OperationFetch)

	ops = nil
	commit(t, f.clone, "mine.go")
	_, err = f.g.PushTo(ctx, f.clone, r)
	require.NoError(t, err)
	assert.Equal(t, []string{gitws.OperationPush}, ops, "a push asks once, whatever gits it runs")
	assert.Equal(t, "git_push", gitws.OperationPush)
	assert.Empty(t, gitws.OperationOf(ctx), "a context that no gated path has been through names no operation")
}

// A source that cannot answer says why with an error of its own, and a
// remote that asks is then refused with that error and not with git's
// words; a source that fails with no code of its own changes nothing.
func TestAFaultFromTheCredentialSourceIsWhatTheFailureSays(t *testing.T) {
	ctx := context.Background()
	f := newGated(t)
	s := enginetest.ServeGit(t, f.bare, enginetest.GitServerOptions{Credential: enginetest.MadeUpCredential})
	const code = "needs.caller_credential_for_test"
	r := gitws.Remote{URL: s.URL, PlainHTTP: true, Credential: func(context.Context) (string, error) {
		return "", fault.New(code, "the caller supplied none").WithRetryable(false)
	}}
	_, err := f.g.FetchFrom(ctx, f.clone, r)
	require.Error(t, err)
	assert.True(t, fault.HasCode(err, code), "%v", err)
	assert.NotContains(t, err.Error(), "terminal prompts", "git's own words are not the answer")

	plain := gitws.Remote{URL: s.URL, PlainHTTP: true, Credential: func(context.Context) (string, error) {
		return "", assert.AnError
	}}
	_, err = f.g.FetchFrom(ctx, f.clone, plain)
	require.Error(t, err)
	assert.True(t, fault.HasCode(err, gitws.CodeCredentialRefused), "an error with no code of its own is the usual refusal: %v", err)

	// and a remote that never asks never asks the source, so it never fails
	open := enginetest.ServeGit(t, f.bare, enginetest.GitServerOptions{})
	r.URL = open.URL
	_, err = f.g.FetchFrom(ctx, f.clone, r)
	require.NoError(t, err)
}

// echoing is a runner that has git's fetch fail as a remote that echoes the
// credential back in the given form would, after asking for it.
type echoing struct {
	next gitws.Runner
	form func(secret string) string
}

func (e *echoing) Run(ctx context.Context, c gitws.Cmd) (gitws.Result, error) {
	for _, a := range c.Args {
		if a == "fetch" && c.Ask != nil {
			secret := strings.TrimPrefix(strings.Split(string(c.Ask()), "\n")[1], "password=")
			return gitws.Result{Exit: 128, Stderr: []byte("fatal: authentication failed: " + e.form(secret))}, nil
		}
	}
	return e.next.Run(ctx, c)
}

// What git printed holds the credential in none of the forms the checker
// looks for: hexadecimal and URL-safe base64 as well.
func TestWhatGitPrintedHoldsTheCredentialInNoFormTheCheckerLooksFor(t *testing.T) {
	for name, form := range map[string]func(string) string{
		"hex":             func(s string) string { return hex.EncodeToString([]byte(s)) },
		"upper hex":       func(s string) string { return strings.ToUpper(hex.EncodeToString([]byte(s))) },
		"url-safe base64": func(s string) string { return base64.URLEncoding.EncodeToString([]byte(s)) },
		"raw base64":      func(s string) string { return base64.RawStdEncoding.EncodeToString([]byte(s)) },
		"user:token hex":  func(s string) string { return hex.EncodeToString([]byte(enginetest.MadeUpUser + ":" + s)) },
		"user:token url": func(s string) string {
			return base64.RawURLEncoding.EncodeToString([]byte(enginetest.MadeUpUser + ":" + s))
		},
	} {
		f := newGated(t)
		g, err := gitws.New(gitws.Options{Hidden: gitws.HidesNothing, Runner: &echoing{next: f.run, form: form}, Home: f.home, Clock: &clock{t: t0}, PATH: "/usr/bin:/bin"})
		require.NoError(t, err)
		s := enginetest.ServeGit(t, f.bare, enginetest.GitServerOptions{Credential: enginetest.MadeUpCredential})
		_, err = g.FetchFrom(context.Background(), f.clone, f.remote(s, enginetest.MadeUpCredential))
		require.Error(t, err, name)
		assert.NotContains(t, err.Error(), form(enginetest.MadeUpToken), name)
	}
}
