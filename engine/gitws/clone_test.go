package gitws_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/engine/enginetest"
	"github.com/loaapp/workspace/engine/fault"
	"github.com/loaapp/workspace/engine/gitws"
)

// A plain clone (docs/serve.md, "Setup at first use"): the repository's own
// clone at a directory the caller made empty, on the branch of the
// workspace's own. No mirror, no work tree of another repository: nothing
// of git's home is what the tree depends on.

// emptyDir is an empty directory for a clone to go to.
func emptyDir(t *testing.T) string {
	t.Helper()
	d := filepath.Join(dir(t), "tree")
	require.NoError(t, os.MkdirAll(d, 0o755))
	return d
}

// withBranch puts a branch on the bare remote, one commit past main, as a
// saved workspace leaves it.
func withBranch(t *testing.T, bare, branch string) string {
	t.Helper()
	scratch := filepath.Join(enginetest.RealDir(t), "scratch")
	enginetest.Git(t, filepath.Dir(scratch), "clone", "-q", bare, scratch)
	enginetest.Git(t, scratch, "checkout", "-q", "-b", branch)
	head := commit(t, scratch, "saved.go")
	enginetest.Git(t, scratch, "push", "-q", "origin", branch)
	return head
}

// served is the bare remote served over HTTP on this machine, to anyone: a
// clone is made from a URL, as every gated operation is.
func served(t *testing.T, bare string) gitws.Remote {
	t.Helper()
	return gitws.Remote{URL: enginetest.ServeGit(t, bare, enginetest.GitServerOptions{}).URL, PlainHTTP: true}
}

// With no branch of that name on the remote the branch opens at the ref
// (the remote's default when none is named), and the tree holds the ref's
// files on a branch of the workspace's own.
func TestCloneFromOpensAtTheRefWhenTheRemoteHasNoSuchBranch(t *testing.T) {
	f := newFx(t)
	tree := emptyDir(t)
	got, err := f.g.CloneFrom(context.Background(), served(t, f.remote), gitws.CloneRequest{Dir: tree, Branch: "arbor/s_1/api"})
	require.NoError(t, err)
	assert.Equal(t, gitws.OpenedFromRef, got.OpenedFrom)
	assert.Equal(t, "arbor/s_1/api", got.Branch)
	assert.Equal(t, enginetest.Git(t, tree, "rev-parse", "HEAD"), got.Head)
	assert.Equal(t, got.Head, got.Base)
	assert.Equal(t, "arbor/s_1/api", enginetest.Git(t, tree, "rev-parse", "--abbrev-ref", "HEAD"))
	assert.Equal(t, enginetest.Git(t, f.remote, "rev-parse", "main"), got.Head)
	_, err = os.Stat(filepath.Join(tree, "calc.go"))
	require.NoError(t, err, "the tree is checked out")
	assert.Empty(t, enginetest.Git(t, tree, "status", "--porcelain"), "nothing is staged or missing: the tree is clean")
	assert.Contains(t, enginetest.Git(t, tree, "remote", "get-url", "origin"), "http://127.0.0.1:")
}

// A named ref that is a branch of the remote is where it opens.
func TestCloneFromOpensAtANamedRef(t *testing.T) {
	f := newFx(t)
	release := withBranch(t, f.remote, "release")
	tree := emptyDir(t)
	got, err := f.g.CloneFrom(context.Background(), served(t, f.remote), gitws.CloneRequest{Dir: tree, Ref: "release", Branch: "work/one"})
	require.NoError(t, err)
	assert.Equal(t, gitws.OpenedFromRef, got.OpenedFrom)
	assert.Equal(t, release, got.Head)
	_, err = os.Stat(filepath.Join(tree, "saved.go"))
	require.NoError(t, err)
}

// A branch the remote already has is where the workspace opens, whatever the
// ref says: it is the saved work of a workspace whose host was lost.
func TestCloneFromOpensAtTheSavedBranchWhenTheRemoteHasIt(t *testing.T) {
	f := newFx(t)
	saved := withBranch(t, f.remote, "arbor/s_1/api")
	tree := emptyDir(t)
	got, err := f.g.CloneFrom(context.Background(), served(t, f.remote), gitws.CloneRequest{Dir: tree, Branch: "arbor/s_1/api", Existing: gitws.ExistingOpen})
	require.NoError(t, err)
	assert.Equal(t, gitws.OpenedFromRemoteBranch, got.OpenedFrom)
	assert.Equal(t, saved, got.Head)
	assert.False(t, got.HeadTime.IsZero(), "when the saved commit was made")
	assert.Equal(t, enginetest.Git(t, tree, "log", "-1", "--format=%ct"), fmt.Sprint(got.HeadTime.Unix()))
	assert.Equal(t, saved, enginetest.Git(t, tree, "rev-parse", "HEAD"))
	assert.Equal(t, "arbor/s_1/api", enginetest.Git(t, tree, "rev-parse", "--abbrev-ref", "HEAD"))
	assert.Equal(t, enginetest.Git(t, f.remote, "rev-parse", "main"), got.Base, "the base is where the work began: the remote's default branch")
	_, err = os.Stat(filepath.Join(tree, "saved.go"))
	require.NoError(t, err)
	assert.Empty(t, enginetest.Git(t, tree, "status", "--porcelain"))
}

// A workspace works on a branch of its own, as Place says: not on the ref it
// opens from, named or the remote's default.
func TestCloneFromRefusesABranchThatIsTheRef(t *testing.T) {
	f := newFx(t)
	for name, in := range map[string]gitws.CloneRequest{
		"the default":    {Branch: "main"},
		"a named ref":    {Ref: "main", Branch: "main"},
		"a full ref":     {Ref: "refs/heads/main", Branch: "main"},
		"an option":      {Branch: "--upload-pack=x"},
		"an option, ref": {Ref: "--upload-pack=x", Branch: "work"},
		"no branch":      {},
	} {
		in.Dir = emptyDir(t)
		_, err := f.g.CloneFrom(context.Background(), served(t, f.remote), in)
		require.Error(t, err, name)
		if name == "the default" || name == "a named ref" || name == "a full ref" {
			assert.True(t, fault.HasCode(err, gitws.CodeBranchIsRef), "%s: %v", name, err)
			assert.Equal(t, "main", detail(t, err, "is_ref"))
		}
		entries, rerr := os.ReadDir(in.Dir)
		require.NoError(t, rerr)
		assert.Empty(t, entries, "%s: a refusal leaves the directory empty, as it was", name)
	}
}

// The directory must be empty: a clone is never made over anything.
func TestCloneFromRefusesADirectoryThatIsNotEmpty(t *testing.T) {
	f := newFx(t)
	tree := emptyDir(t)
	require.NoError(t, os.WriteFile(filepath.Join(tree, "mine.txt"), []byte("mine\n"), 0o644))
	_, err := f.g.CloneFrom(context.Background(), served(t, f.remote), gitws.CloneRequest{Dir: tree, Branch: "work"})
	require.Error(t, err)
	assert.True(t, fault.HasCode(err, gitws.CodeTreeExists), "%v", err)
	raw, rerr := os.ReadFile(filepath.Join(tree, "mine.txt"))
	require.NoError(t, rerr)
	assert.Equal(t, "mine\n", string(raw), "what was there is left alone")
}

// failingClone runs git as it is run, but a clone fails after it has
// written what it has: a connection lost, a host stopped.
type failingClone struct {
	next   gitws.Runner
	failed bool
}

func (f *failingClone) Run(ctx context.Context, c gitws.Cmd) (gitws.Result, error) {
	res, err := f.next.Run(ctx, c)
	for _, a := range c.Args {
		if a == "clone" && !f.failed {
			f.failed = true
			return res, errors.New("the connection was lost")
		}
	}
	return res, err
}

// A clone cut short leaves nothing behind, so the clone made again succeeds:
// the directory was empty when the first began and is empty again.
func TestACloneCutShortIsMadeAgain(t *testing.T) {
	remote := enginetest.BareRemote(t)
	run := &failingClone{next: gitws.Exec{Path: enginetest.GitBin(t)}}
	g, err := gitws.New(gitws.Options{Hidden: gitws.HidesNothing, Runner: run, Home: dir(t), Clock: &clock{t: t0}, PATH: "/usr/bin:/bin"})
	require.NoError(t, err)
	tree := emptyDir(t)
	_, err = g.CloneFrom(context.Background(), served(t, remote), gitws.CloneRequest{Dir: tree, Branch: "work"})
	require.Error(t, err)
	entries, rerr := os.ReadDir(tree)
	require.NoError(t, rerr)
	assert.Empty(t, entries, "what the cut clone wrote is taken away")
	got, err := g.CloneFrom(context.Background(), served(t, remote), gitws.CloneRequest{Dir: tree, Branch: "work"})
	require.NoError(t, err)
	assert.Equal(t, gitws.OpenedFromRef, got.OpenedFrom)
	assert.Equal(t, "work", enginetest.Git(t, tree, "rev-parse", "--abbrev-ref", "HEAD"))
}

// A credential reaches the one git that asks, down the pipe: it is in no
// argument, no environment and no file of the clone, and what the clone's
// configuration holds is the URL and its branches.
func TestCloneFromSendsTheCredentialDownThePipeAndKeepsNone(t *testing.T) {
	bare := enginetest.BareRemote(t)
	server := enginetest.ServeGit(t, bare, enginetest.GitServerOptions{Credential: enginetest.MadeUpCredential})
	root := enginetest.RealDir(t)
	run := &kept{next: gitws.Exec{Path: enginetest.GitBin(t)}}
	g, err := gitws.New(gitws.Options{Hidden: gitws.HidesNothing, Runner: run, Home: filepath.Join(root, "home"), Clock: &clock{t: t0}, PATH: "/usr/bin:/bin"})
	require.NoError(t, err)
	tree := filepath.Join(root, "tree")
	require.NoError(t, os.MkdirAll(tree, 0o755))
	asked := 0
	r := gitws.Remote{URL: server.URL, PlainHTTP: true, Credential: func(ctx context.Context) (string, error) {
		asked++
		assert.Equal(t, gitws.OperationFetch, gitws.OperationOf(ctx), "a clone asks as a fetch does")
		return enginetest.MadeUpToken, nil
	}}
	got, err := g.CloneFrom(context.Background(), r, gitws.CloneRequest{Dir: tree, Branch: "work"})
	require.NoError(t, err)
	assert.Equal(t, gitws.OpenedFromRef, got.OpenedFrom)
	assert.Positive(t, asked)
	assert.Positive(t, server.Credentialed())
	assertNoSecret(t, "what git was given or printed", run.everything())
	assertNoSecret(t, "the clone", under(t, tree))
	config := enginetest.Git(t, tree, "config", "--local", "--list")
	assertNoSecret(t, "the clone's configuration", config)
	assert.NotContains(t, config, "credential", "no helper is left in the clone's configuration")
	assert.NotContains(t, config, "followredirects", "what a clone was told on its command line is not kept")
	assert.Equal(t, server.URL, enginetest.Git(t, tree, "remote", "get-url", "origin"))
}

// A clone asks with the gated argument set: hooks off, redirects not
// followed, no helper of anyone's. A server that redirects is not followed.
func TestCloneFromFollowsNoRedirect(t *testing.T) {
	bare := enginetest.BareRemote(t)
	other := enginetest.ServeGit(t, bare, enginetest.GitServerOptions{})
	redirecting := enginetest.ServeGit(t, bare, enginetest.GitServerOptions{RedirectTo: other.Base})
	g := newGated(t)
	tree := emptyDir(t)
	_, err := g.g.CloneFrom(context.Background(), gitws.Remote{URL: redirecting.URL, PlainHTTP: true}, gitws.CloneRequest{Dir: tree, Branch: "work"})
	require.Error(t, err)
	assert.Empty(t, other.Sent(), "the other server was never reached")
	all := g.run.everything()
	for _, want := range []string{"http.followRedirects=false", "core.hooksPath=", "credential.helper="} {
		assert.Contains(t, all, want)
	}
	assert.True(t, strings.Contains(all, "clone"), "the clone ran")
	entries, rerr := os.ReadDir(tree)
	require.NoError(t, rerr)
	assert.Empty(t, entries)
}

// The remote's default branch is never the workspace's own, whether or not a
// ref is named: a ref that is a tag, with the branch the default, would
// otherwise open the tree at the default branch and ignore the ref.
func TestCloneFromRefusesTheDefaultBranchWhateverTheRef(t *testing.T) {
	f := newFx(t)
	withBranch(t, f.remote, "release")
	for name, ref := range map[string]string{"another branch": "release", "a commit": enginetest.Git(t, f.remote, "rev-parse", "main")} {
		tree := emptyDir(t)
		_, err := f.g.CloneFrom(context.Background(), served(t, f.remote), gitws.CloneRequest{Dir: tree, Ref: ref, Branch: "main"})
		require.Error(t, err, name)
		assert.True(t, fault.HasCode(err, gitws.CodeBranchIsRef), "%s: %v", name, err)
		entries, rerr := os.ReadDir(tree)
		require.NoError(t, rerr)
		assert.Empty(t, entries, name)
	}
}

// A ref that names nothing is an error even where the branch is there: the
// ref was asked for, and the branch the remote has is not what it names.
func TestCloneFromRefusesARefThatNamesNothingEvenWhereTheBranchIsThere(t *testing.T) {
	f := newFx(t)
	withBranch(t, f.remote, "arbor/s_1/api")
	tree := emptyDir(t)
	_, err := f.g.CloneFrom(context.Background(), served(t, f.remote), gitws.CloneRequest{Dir: tree, Ref: "nonesuch", Branch: "arbor/s_1/api"})
	require.Error(t, err)
	assert.True(t, fault.HasCode(err, gitws.CodeRefNotFound), "%v", err)
	assert.Equal(t, "not_found", detailCode(t, err, "ref"), "the detail says which part, and not its value")
	assert.NotContains(t, err.Error(), "nonesuch", "a ref's value is not said back")
	entries, rerr := os.ReadDir(tree)
	require.NoError(t, rerr)
	assert.Empty(t, entries)
}

func detailCode(t *testing.T, err error, field string) string {
	t.Helper()
	e := fault.As(err)
	require.NotNil(t, e, "%v", err)
	for _, d := range e.Details {
		if d.Field == field {
			return d.Code
		}
	}
	t.Fatalf("no detail for %q on %v (%+v)", field, err, e.Details)
	return ""
}

// The clone makes a local branch of the remote's default; the workspace has
// its own branch, and the default is not left beside it.
func TestCloneFromLeavesNoLocalDefaultBranchBesideTheWorkspacesOwn(t *testing.T) {
	f := newFx(t)
	tree := emptyDir(t)
	_, err := f.g.CloneFrom(context.Background(), served(t, f.remote), gitws.CloneRequest{Dir: tree, Branch: "work/one"})
	require.NoError(t, err)
	assert.Equal(t, "work/one", enginetest.Git(t, tree, "for-each-ref", "--format=%(refname:short)", "refs/heads"))
	assert.Contains(t, enginetest.Git(t, tree, "for-each-ref", "--format=%(refname:short)", "refs/remotes"), "origin/main", "the remote's branches stay")
}

// A remote with nothing in it has nothing to open at: a refusal, and the
// directory as it was.
func TestCloneFromAnEmptyRemoteIsRefusedAndLeavesTheDirectoryEmpty(t *testing.T) {
	root := enginetest.RealDir(t)
	bare := filepath.Join(root, "empty.git")
	enginetest.Git(t, root, "init", "--bare", "-b", "main", bare)
	f := newFx(t)
	for name, ref := range map[string]string{"no ref": "", "a ref": "main"} {
		tree := emptyDir(t)
		_, err := f.g.CloneFrom(context.Background(), served(t, bare), gitws.CloneRequest{Dir: tree, Ref: ref, Branch: "work"})
		require.Error(t, err, name)
		assert.True(t, fault.HasCode(err, gitws.CodeRefNotFound), "%s: %v", name, err)
		entries, rerr := os.ReadDir(tree)
		require.NoError(t, rerr)
		assert.Empty(t, entries, name)
	}
}

// Without the plain-http leave a remote is https, as every gated operation's
// is: a clone is no way round it.
func TestCloneFromTakesHTTPSAlone(t *testing.T) {
	f := newFx(t)
	tree := emptyDir(t)
	_, err := f.g.CloneFrom(context.Background(), gitws.Remote{URL: "http://127.0.0.1:1/app.git"}, gitws.CloneRequest{Dir: tree, Branch: "work"})
	require.Error(t, err)
	assert.True(t, fault.HasCode(err, "req.invalid"), "%v", err)
	assert.Empty(t, f.rec.cmds, "git was not run")
}

// The helper that answers the credential is scoped to the remote's own URL, as
// the remote is named: the key of its configuration is that URL.
func TestCloneFromScopesTheCredentialHelperToTheRemotesURL(t *testing.T) {
	bare := enginetest.BareRemote(t)
	server := enginetest.ServeGit(t, bare, enginetest.GitServerOptions{Credential: enginetest.MadeUpCredential})
	g := newGated(t)
	tree := emptyDir(t)
	_, err := g.g.CloneFrom(context.Background(), gitws.Remote{URL: server.URL, PlainHTTP: true, Credential: func(context.Context) (string, error) { return enginetest.MadeUpToken, nil }},
		gitws.CloneRequest{Dir: tree, Branch: "work"})
	require.NoError(t, err)
	assert.Contains(t, g.run.everything(), "credential."+server.URL+".helper=")
	assert.Contains(t, g.run.everything(), "credential.useHttpPath=true")
}

// A failed clone's refusal says which part was wrong and not what it held: a
// branch name is the caller's text.
func TestACloneRefusalDoesNotSayTheBranchBack(t *testing.T) {
	f := newFx(t)
	tree := emptyDir(t)
	_, err := f.g.CloneFrom(context.Background(), served(t, f.remote), gitws.CloneRequest{Dir: tree, Branch: "bad~name"})
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "bad~name")
}

// A run of git whose context has ended does not wait on the pipes of what git
// started: a remote helper held by a server that does not answer keeps them
// open for as long as it likes.
func TestAGitRunDoesNotWaitOnWhatItStartedPastItsContext(t *testing.T) {
	bin := filepath.Join(dir(t), "git")
	// a "git" that starts a child holding its output for a long while and waits for it
	require.NoError(t, os.WriteFile(bin, []byte("#!/bin/sh\nsleep 20 &\nsleep 20\n"), 0o755))
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	began := time.Now()
	_, err := gitws.Exec{Path: bin}.Run(ctx, gitws.Cmd{Dir: dir(t), Args: []string{"x"}, Env: []string{"PATH=/usr/bin:/bin"}})
	assert.Error(t, err)
	assert.Less(t, time.Since(began), 10*time.Second, "the run ended with its context")
}

// A branch the remote already has is opened only where the caller said to: the
// default is a refusal, with the directory as it was.
func TestCloneFromRefusesABranchTheRemoteAlreadyHasUnlessToldToOpenIt(t *testing.T) {
	f := newFx(t)
	withBranch(t, f.remote, "release")
	tree := emptyDir(t)
	_, err := f.g.CloneFrom(context.Background(), served(t, f.remote), gitws.CloneRequest{Dir: tree, Branch: "release"})
	require.Error(t, err)
	assert.True(t, fault.HasCode(err, gitws.CodeBranchExists), "%v", err)
	entries, rerr := os.ReadDir(tree)
	require.NoError(t, rerr)
	assert.Empty(t, entries)

	// told to open it, and the branch is not there: it begins at the ref, as new
	got, err := f.g.CloneFrom(context.Background(), served(t, f.remote), gitws.CloneRequest{Dir: tree, Branch: "fresh", Existing: gitws.ExistingOpen})
	require.NoError(t, err)
	assert.Equal(t, gitws.OpenedFromRef, got.OpenedFrom)
}

// A remote whose HEAD names no branch has no default the branch can be
// checked against: a branch it already has is then refused, since it may be
// the default; one it does not have begins at the ref named.
func TestCloneFromARemoteWithNoDefaultBranch(t *testing.T) {
	f := newFx(t)
	withBranch(t, f.remote, "release")
	enginetest.Git(t, f.remote, "symbolic-ref", "HEAD", "refs/heads/nonesuch")

	tree := emptyDir(t)
	_, err := f.g.CloneFrom(context.Background(), served(t, f.remote), gitws.CloneRequest{Dir: tree, Ref: "release", Branch: "main", Existing: gitws.ExistingOpen})
	require.Error(t, err)
	assert.True(t, fault.HasCode(err, gitws.CodeRefNotFound), "%v", err)
	assert.Equal(t, "no_default", detailCode(t, err, "ref"))
	_, err = f.g.CloneFrom(context.Background(), served(t, f.remote), gitws.CloneRequest{Dir: tree, Ref: "release", Branch: "main"})
	assert.True(t, fault.HasCode(err, gitws.CodeBranchExists), "%v", err)
	got, err := f.g.CloneFrom(context.Background(), served(t, f.remote), gitws.CloneRequest{Dir: tree, Ref: "release", Branch: "work/new"})
	require.NoError(t, err)
	assert.Equal(t, gitws.OpenedFromRef, got.OpenedFrom)
}

// The caller is told once the clone is made and before the branch is checked
// out, when the directory holds only .git; a caller's error takes the clone away.
func TestCloneFromCallsBackBetweenTheCloneAndTheCheckout(t *testing.T) {
	f := newFx(t)
	tree := emptyDir(t)
	var seen []string
	_, err := f.g.CloneFrom(context.Background(), served(t, f.remote), gitws.CloneRequest{Dir: tree, Branch: "work", AfterClone: func(dir string) error {
		entries, err := os.ReadDir(dir)
		for _, e := range entries {
			seen = append(seen, e.Name())
		}
		return err
	}})
	require.NoError(t, err)
	assert.Equal(t, []string{".git"}, seen)

	tree = emptyDir(t)
	_, err = f.g.CloneFrom(context.Background(), served(t, f.remote), gitws.CloneRequest{Dir: tree, Branch: "work", AfterClone: func(string) error { return errors.New("no") }})
	require.Error(t, err)
	entries, rerr := os.ReadDir(tree)
	require.NoError(t, rerr)
	assert.Empty(t, entries)
}

// What is taken away is taken away with .git last, and a failure stops it: a wipe
// that is interrupted leaves a tree whose .git (and the marker inside it) says
// whose it is, never files with nothing to say.
func TestEmptyOutTakesDotGitLastAndStopsAtAFailure(t *testing.T) {
	dir := emptyDir(t)
	for _, name := range []string{".git", "a.go", "b.go", "c.go"} {
		require.NoError(t, os.MkdirAll(filepath.Join(dir, name), 0o755))
	}
	var order []string
	require.NoError(t, gitws.EmptyOutWith(dir, func(p string) error { order = append(order, filepath.Base(p)); return os.RemoveAll(p) }))
	require.Len(t, order, 4)
	assert.Equal(t, ".git", order[3], "%v", order)

	for _, name := range []string{".git", "a.go", "b.go", "c.go"} {
		require.NoError(t, os.MkdirAll(filepath.Join(dir, name), 0o755))
	}
	n := 0
	err := gitws.EmptyOutWith(dir, func(p string) error {
		if n++; n == 2 {
			return errors.New("interrupted")
		}
		return os.RemoveAll(p)
	})
	require.Error(t, err)
	_, gerr := os.Stat(filepath.Join(dir, ".git"))
	assert.NoError(t, gerr, ".git is still there to say whose the tree is")
}
