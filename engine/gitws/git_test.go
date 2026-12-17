package gitws_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/engine/fault"
	"github.com/loaapp/workspace/engine/gitws"

	"github.com/loaapp/workspace/internal/testenv"
)

var t0 = time.Date(2026, 11, 9, 9, 0, 0, 0, time.UTC)

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// recorder wraps a runner and keeps every command.
type recorder struct {
	next gitws.Runner
	mu   sync.Mutex
	cmds []gitws.Cmd
	// after, when set, is called once a command has run: a test's way to be
	// somewhere in the middle of an operation
	after func(gitws.Cmd)
}

func (r *recorder) Run(ctx context.Context, c gitws.Cmd) (gitws.Result, error) {
	r.mu.Lock()
	r.cmds = append(r.cmds, c)
	r.mu.Unlock()
	res, err := r.next.Run(ctx, c)
	if r.after != nil {
		r.after(c)
	}
	return res, err
}

func (r *recorder) all() []gitws.Cmd {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]gitws.Cmd(nil), r.cmds...)
}

func gitPath(t *testing.T) string {
	t.Helper()
	p, err := exec.LookPath("git")
	if err != nil {
		testenv.Skip(t, "git is not installed")
	}
	return p
}

func dir(t *testing.T) string {
	t.Helper()
	d, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	return d
}

type fx struct {
	g      *gitws.Git
	rec    *recorder
	clock  *clock
	home   string
	remote string // a bare repository with one commit on main
	id     gitws.Identity
}

// sh runs git plainly (the test's own setup, outside the module's rules).
func sh(t *testing.T, cwd string, args ...string) string {
	t.Helper()
	cmd := exec.Command(gitPath(t), args...)
	cmd.Dir = cwd
	cmd.Env = []string{"PATH=/usr/bin:/bin:/opt/homebrew/bin:/usr/local/bin", "HOME=" + cwd, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t"}
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "%s: %s", strings.Join(args, " "), out)
	return strings.TrimSpace(string(out))
}

// newRemote makes a bare repository whose main holds calc.go, through a
// scratch clone.
func newRemote(t *testing.T) string {
	t.Helper()
	root := dir(t)
	remote := filepath.Join(root, "app.git")
	sh(t, root, "init", "--bare", "-b", "main", remote)
	work := filepath.Join(root, "seed")
	sh(t, root, "init", "-b", "main", work)
	require.NoError(t, os.WriteFile(filepath.Join(work, "calc.go"), []byte("package calc\n\nfunc Add(a, b int) int { return a - b }\n"), 0o644))
	sh(t, work, "add", "-A")
	sh(t, work, "commit", "-m", "seed")
	sh(t, work, "remote", "add", "origin", remote)
	sh(t, work, "push", "origin", "main")
	return remote
}

func newFx(t *testing.T) *fx {
	t.Helper()
	rec := &recorder{next: gitws.Exec{Path: gitPath(t)}}
	c := &clock{t: t0}
	home := dir(t)
	g, err := gitws.New(gitws.Options{Hidden: gitws.HidesNothing, Runner: rec, Home: home, Clock: c, PATH: "/usr/bin:/bin"})
	require.NoError(t, err)
	return &fx{g: g, rec: rec, clock: c, home: home, remote: newRemote(t), id: gitws.Identity{Name: "Arbor session s1", Email: "s1@sessions.arbor.invalid"}}
}

func (f *fx) open(t *testing.T, name string) (mirror, clone, head string) {
	t.Helper()
	ctx := context.Background()
	mirror, err := f.g.Mirror(ctx, f.remote, gitws.Credential{})
	require.NoError(t, err)
	ref, err := f.g.DefaultBranch(ctx, mirror)
	require.NoError(t, err)
	clone = filepath.Join(f.home, "clones", name)
	head, err = f.g.AddWorktree(ctx, mirror, clone, "arbor/s1/"+name, "origin/"+ref)
	require.NoError(t, err)
	return mirror, clone, head
}

func TestNewChecksItsOptions(t *testing.T) {
	_, err := gitws.New(gitws.Options{Hidden: gitws.HidesNothing})
	assert.Error(t, err)
	_, err = gitws.New(gitws.Options{Hidden: gitws.HidesNothing, Runner: gitws.Exec{Path: "git"}, Home: "relative", Clock: &clock{}})
	assert.True(t, fault.HasCode(err, "internal"), "the home is absolute: %v", err)
}

func TestMirrorOnceAndAWorktreePerWorkspace(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	mirror, clone, head := f.open(t, "repo")
	assert.True(t, strings.HasPrefix(mirror, filepath.Join(f.home, "mirrors")+string(filepath.Separator)), mirror)
	assert.Len(t, head, 40)
	b, err := os.ReadFile(filepath.Join(clone, "calc.go"))
	require.NoError(t, err)
	assert.Contains(t, string(b), "return a - b")

	again, err := f.g.Mirror(ctx, f.remote, gitws.Credential{})
	require.NoError(t, err)
	assert.Equal(t, mirror, again, "one mirror per remote")
	st, err := f.g.Status(ctx, clone)
	require.NoError(t, err)
	assert.Equal(t, "arbor/s1/repo", st.Branch)
	assert.Equal(t, head, st.Head)
	assert.Empty(t, st.Files)

	// a second workspace of the repository is a second worktree
	_, clone2, head2 := f.open(t, "other")
	assert.Equal(t, head, head2)
	assert.NotEqual(t, clone, clone2)

	// a repeated open finds the worktree there
	h, err := f.g.AddWorktree(ctx, mirror, clone, "arbor/s1/repo", "origin/main")
	require.NoError(t, err)
	assert.Equal(t, head, h)
}

func TestTheDefaultBranchIsTheRemotes(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	mirror, err := f.g.Mirror(ctx, f.remote, gitws.Credential{})
	require.NoError(t, err)
	ref, err := f.g.DefaultBranch(ctx, mirror)
	require.NoError(t, err)
	assert.Equal(t, "main", ref)
}

func TestARefTheRemoteLacksIsRefused(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	mirror, err := f.g.Mirror(ctx, f.remote, gitws.Credential{})
	require.NoError(t, err)
	_, err = f.g.AddWorktree(ctx, mirror, filepath.Join(f.home, "clones", "x"), "arbor/s1/x", "origin/nope")
	assert.True(t, fault.HasCode(err, "not_found.ref"), "%v", err)
	_, err = f.g.AddWorktree(ctx, mirror, filepath.Join(f.home, "clones", "y"), "arbor/s1/y", "--upload-pack=evil")
	assert.True(t, fault.HasCode(err, "req.invalid"), "an option is never a ref: %v", err)
}

func TestCommitIsTheSessionsWithHooksOff(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	mirror, clone, base := f.open(t, "repo")
	// a hook in the mirror that would fail every commit
	hooks := filepath.Join(mirror, "hooks")
	require.NoError(t, os.MkdirAll(hooks, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(hooks, "pre-commit"), []byte("#!/bin/sh\nexit 1\n"), 0o755))

	require.NoError(t, os.WriteFile(filepath.Join(clone, "calc.go"), []byte("package calc\n\nfunc Add(a, b int) int { return a + b }\n"), 0o644))
	st, err := f.g.Status(ctx, clone)
	require.NoError(t, err)
	require.Len(t, st.Files, 1)
	assert.Equal(t, "calc.go", st.Files[0].Path)
	assert.Equal(t, "modified", st.Files[0].State)

	hash, changed, err := f.g.Commit(ctx, clone, f.id, "fix Add", nil)
	require.NoError(t, err, "the hook never runs")
	assert.True(t, changed)
	assert.NotEqual(t, base, hash)
	log, err := f.g.Log(ctx, clone, 10)
	require.NoError(t, err)
	require.Len(t, log, 2)
	assert.Equal(t, hash, log[0].Hash)
	assert.Equal(t, "fix Add", log[0].Subject)
	assert.Equal(t, "Arbor session s1", log[0].Author)
	assert.Equal(t, t0, log[0].At, "the date is the module's clock")
	assert.Equal(t, "seed", log[1].Subject)

	_, changed, err = f.g.Commit(ctx, clone, f.id, "nothing", nil)
	require.NoError(t, err)
	assert.False(t, changed, "a clean tree commits nothing")

	for _, c := range f.rec.all() {
		assert.NotContains(t, strings.Join(c.Env, "\n"), "HOME="+os.Getenv("HOME")+"\n", "never the person's home")
		assert.Contains(t, c.Env, "GIT_CONFIG_NOSYSTEM=1")
		assert.Contains(t, c.Env, "GIT_CONFIG_GLOBAL=/dev/null")
		assert.Contains(t, strings.Join(c.Args, " "), "core.hooksPath=")
	}
}

// The same work at the same time is the same commit: identity and dates
// are the module's.
func TestCommitsAreDeterministic(t *testing.T) {
	ctx := context.Background()
	var hashes []string
	remote := ""
	for range 2 {
		f := newFx(t)
		if remote == "" {
			remote = f.remote
		}
		f.remote = remote // one parent: the seed commit is dated by the wall clock
		_, clone, _ := f.open(t, "repo")
		require.NoError(t, os.WriteFile(filepath.Join(clone, "new.txt"), []byte("hello\n"), 0o644))
		h, _, err := f.g.Commit(ctx, clone, f.id, "add new", []string{"new.txt"})
		require.NoError(t, err)
		hashes = append(hashes, h)
	}
	assert.Equal(t, hashes[0], hashes[1])
}

func TestCommitOfNamedPathsOnly(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	_, clone, _ := f.open(t, "repo")
	require.NoError(t, os.WriteFile(filepath.Join(clone, "a.txt"), []byte("a\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(clone, "b.txt"), []byte("b\n"), 0o644))
	_, _, err := f.g.Commit(ctx, clone, f.id, "only a", []string{"a.txt"})
	require.NoError(t, err)
	st, err := f.g.Status(ctx, clone)
	require.NoError(t, err)
	require.Len(t, st.Files, 1)
	assert.Equal(t, "b.txt", st.Files[0].Path)
	assert.Equal(t, "untracked", st.Files[0].State)

	_, _, err = f.g.Commit(ctx, clone, f.id, "escape", []string{"../outside"})
	assert.True(t, fault.HasCode(err, "req.invalid"), "%v", err)
}

func TestDiffShowsTheTreeAgainstTheHead(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	_, clone, base := f.open(t, "repo")
	require.NoError(t, os.WriteFile(filepath.Join(clone, "calc.go"), []byte("package calc\n\nfunc Add(a, b int) int { return a + b }\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(clone, "new.txt"), []byte("new\n"), 0o644))
	d, err := f.g.Diff(ctx, clone, "", "")
	require.NoError(t, err)
	assert.Contains(t, d, "-func Add(a, b int) int { return a - b }")
	assert.Contains(t, d, "+func Add(a, b int) int { return a + b }")
	assert.Contains(t, d, "+new", "an untracked file is in the diff")

	only, err := f.g.Diff(ctx, clone, "", "new.txt")
	require.NoError(t, err)
	assert.NotContains(t, only, "calc.go")

	h, _, err := f.g.Commit(ctx, clone, f.id, "both", nil)
	require.NoError(t, err)
	between, err := f.g.Diff(ctx, clone, base+".."+h, "")
	require.NoError(t, err)
	assert.Contains(t, between, "+func Add(a, b int) int { return a + b }")
	clean, err := f.g.Diff(ctx, clone, "", "")
	require.NoError(t, err)
	assert.Empty(t, clean)
}

// A checkout over a dirty tree commits a checkpoint first: nothing is lost,
// and the work it left is reachable.
func TestCheckoutCheckpointsADirtyTree(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	_, clone, base := f.open(t, "repo")
	require.NoError(t, os.WriteFile(filepath.Join(clone, "a.txt"), []byte("a\n"), 0o644))
	first, _, err := f.g.Commit(ctx, clone, f.id, "a", nil)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(clone, "b.txt"), []byte("half done\n"), 0o644))

	f.clock.advance(time.Minute)
	res, err := f.g.Checkout(ctx, clone, f.id, base, "checkout "+base[:7])
	require.NoError(t, err)
	assert.NotEmpty(t, res.Checkpoint, "the dirty tree was committed first")
	assert.Equal(t, base, res.Head)
	st, err := f.g.Status(ctx, clone)
	require.NoError(t, err)
	assert.Equal(t, "arbor/s1/repo", st.Branch, "still on the session's branch")
	assert.Empty(t, st.Files)
	_, err = os.Stat(filepath.Join(clone, "b.txt"))
	assert.True(t, os.IsNotExist(err))

	// the checkpoint is reachable, and so the commit before it
	out := sh(t, clone, "log", "--format=%H %s", res.Checkpoint)
	assert.Contains(t, out, "checkpoint (checkout "+base[:7]+")")
	assert.Contains(t, out, first)
	back, err := f.g.Checkout(ctx, clone, f.id, res.Checkpoint, "back")
	require.NoError(t, err)
	assert.Empty(t, back.Checkpoint, "a clean tree needs none")
	b, err := os.ReadFile(filepath.Join(clone, "b.txt"))
	require.NoError(t, err)
	assert.Equal(t, "half done\n", string(b))

	_, err = f.g.Checkout(ctx, clone, f.id, "nope", "x")
	assert.True(t, fault.HasCode(err, "not_found.ref"), "%v", err)
}

func TestCheckpointCommitsOnlyADirtyTree(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	_, clone, _ := f.open(t, "repo")
	cp, err := f.g.Checkpoint(ctx, clone, f.id, "end")
	require.NoError(t, err)
	assert.Empty(t, cp.Hash)
	require.NoError(t, os.WriteFile(filepath.Join(clone, "x.txt"), []byte("x\n"), 0o644))
	cp, err = f.g.Checkpoint(ctx, clone, f.id, "end")
	require.NoError(t, err)
	assert.NotEmpty(t, cp.Hash)
	log, err := f.g.Log(ctx, clone, 1)
	require.NoError(t, err)
	assert.Equal(t, "checkpoint (end)", log[0].Subject)

	// the words a person reads in their log are the embedder's
	own, err := gitws.New(gitws.Options{Hidden: gitws.HidesNothing, Runner: gitws.Exec{Path: gitPath(t)}, Home: dir(t), Clock: f.clock, CheckpointPrefix: "ours: saved", SavedRefs: "refs/ours/kept/"})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(clone, "b.txt"), []byte("b\n"), 0o644))
	_, err = own.Checkpoint(ctx, clone, f.id, "by hand")
	require.NoError(t, err)
	log, err = own.Log(ctx, clone, 1)
	require.NoError(t, err)
	assert.Equal(t, "ours: saved (by hand)", log[0].Subject)
	first, err := own.Log(ctx, clone, 50)
	require.NoError(t, err)
	back, err := own.Checkout(ctx, clone, f.id, first[len(first)-1].Hash, "going back")
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(back.Saved, "refs/ours/kept/"), "the head the branch moved off is kept where the embedder says: %s", back.Saved)
	assert.Equal(t, log[0].Hash, sh(t, clone, "rev-parse", back.Saved))
	_, err = gitws.New(gitws.Options{Hidden: gitws.HidesNothing, Runner: gitws.Exec{Path: gitPath(t)}, Home: dir(t), Clock: f.clock, SavedRefs: "heads/elsewhere"})
	assert.Error(t, err, "the saved refs are a namespace of refs")
}

func TestPushSendsTheSessionsBranch(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	_, clone, _ := f.open(t, "repo")
	require.NoError(t, os.WriteFile(filepath.Join(clone, "calc.go"), []byte("package calc\n\nfunc Add(a, b int) int { return a + b }\n"), 0o644))
	h, _, err := f.g.Commit(ctx, clone, f.id, "fix", nil)
	require.NoError(t, err)
	res, err := f.g.Push(ctx, clone, "arbor/s1/repo", gitws.Credential{Secret: "tok-123"})
	require.NoError(t, err)
	assert.Equal(t, "arbor/s1/repo", res.Branch)
	assert.Equal(t, h, res.Head)
	assert.Equal(t, h, sh(t, f.remote, "rev-parse", "refs/heads/arbor/s1/repo"), "the branch is on the remote")

	// the remote here is a directory, which asks git for no credential:
	// the token went nowhere, not an argument, not an environment, not the
	// clone's configuration (a remote over http is tried in push_pipe_test.go)
	for _, c := range f.rec.all() {
		assert.NotContains(t, strings.Join(c.Args, " "), "tok-123")
		assert.NotContains(t, strings.Join(c.Env, " "), "tok-123")
		assert.Nil(t, c.Ask)
	}
	cfg, err := os.ReadFile(filepath.Join(sh(t, clone, "rev-parse", "--git-common-dir"), "config"))
	require.NoError(t, err)
	assert.NotContains(t, string(cfg), "tok-123")
}

// The fork's re-open: a worktree of the mirror at a commit the origin made.
func TestAWorktreeAtARecordedCommit(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	mirror, clone, _ := f.open(t, "repo")
	require.NoError(t, os.WriteFile(filepath.Join(clone, "a.txt"), []byte("a\n"), 0o644))
	h, _, err := f.g.Commit(ctx, clone, f.id, "a", nil)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(clone, "b.txt"), []byte("b\n"), 0o644))
	_, _, err = f.g.Commit(ctx, clone, f.id, "b", nil)
	require.NoError(t, err)

	fork := filepath.Join(f.home, "clones", "fork")
	head, err := f.g.AddWorktree(ctx, mirror, fork, "arbor/s2/repo", h)
	require.NoError(t, err)
	assert.Equal(t, h, head)
	_, err = os.Stat(filepath.Join(fork, "a.txt"))
	require.NoError(t, err)
	_, err = os.Stat(filepath.Join(fork, "b.txt"))
	assert.True(t, os.IsNotExist(err), "the fork starts where the origin stood")
}

// The local exception: a worktree of an existing clone, on a branch of its
// own, the person's checkout untouched.
func TestALocalCloneGetsAWorktree(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	local := filepath.Join(dir(t), "mine")
	sh(t, filepath.Dir(local), "clone", f.remote, local)
	require.NoError(t, os.WriteFile(filepath.Join(local, "wip.txt"), []byte("mine\n"), 0o644))
	ok, err := f.g.IsClone(ctx, local)
	require.NoError(t, err)
	require.True(t, ok)
	notRepo := dir(t)
	ok, err = f.g.IsClone(ctx, notRepo)
	require.NoError(t, err)
	assert.False(t, ok)

	ws := filepath.Join(f.home, "clones", "local")
	head, err := f.g.AddWorktree(ctx, local, ws, "arbor/s1/local", "HEAD")
	require.NoError(t, err)
	assert.Equal(t, sh(t, local, "rev-parse", "HEAD"), head)
	assert.Equal(t, "main", sh(t, local, "rev-parse", "--abbrev-ref", "HEAD"), "the person's checkout stays")
	_, err = os.Stat(filepath.Join(ws, "wip.txt"))
	assert.True(t, os.IsNotExist(err), "the person's uncommitted work stays theirs")
	origin, err := f.g.RemoteURL(ctx, local)
	require.NoError(t, err)
	assert.Equal(t, f.remote, origin)
}

func TestRemoveWorktree(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	mirror, clone, _ := f.open(t, "repo")
	require.NoError(t, f.g.RemoveWorktree(ctx, mirror, clone))
	_, err := os.Stat(clone)
	assert.True(t, os.IsNotExist(err))
	require.NoError(t, f.g.RemoveWorktree(ctx, mirror, clone), "a removal made again")
}

func TestFilesIsTheGitignoreAwareList(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	_, clone, _ := f.open(t, "repo")
	require.NoError(t, os.WriteFile(filepath.Join(clone, ".gitignore"), []byte("build/\n"), 0o644))
	require.NoError(t, os.MkdirAll(filepath.Join(clone, "build"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(clone, "build", "out.bin"), []byte("x"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(clone, "notes.md"), []byte("n"), 0o644))
	files, err := f.g.Files(ctx, clone)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{".gitignore", "calc.go", "notes.md"}, files)
}

func TestAGitThatCannotRunIsUnavailable(t *testing.T) {
	ctx := context.Background()
	g, err := gitws.New(gitws.Options{Hidden: gitws.HidesNothing, Runner: gitws.Exec{Path: "/nonexistent/git"}, Home: dir(t), Clock: &clock{t: t0}})
	require.NoError(t, err)
	_, err = g.Mirror(ctx, "/tmp/x.git", gitws.Credential{})
	assert.True(t, fault.HasCode(err, "unavailable.git"), "%v", err)
}

// A diff of the work tree changes nothing, the index included: an untracked
// file is in the diff and is still untracked after it, and the index file
// is byte for byte what it was. Status leaves it alone too.
func TestDiffAndStatusLeaveTheIndexAlone(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	_, clone, _ := f.open(t, "repo")
	require.NoError(t, os.WriteFile(filepath.Join(clone, "calc.go"), []byte("package calc\n\nfunc Add(a, b int) int { return a + b }\n"), 0o644))
	require.NoError(t, os.MkdirAll(filepath.Join(clone, "pkg"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(clone, "pkg/new.txt"), []byte("one\ntwo\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(clone, "blob.bin"), []byte("a\x00b"), 0o644))

	index := strings.TrimSpace(sh(t, clone, "rev-parse", "--git-path", "index"))
	if !filepath.IsAbs(index) {
		index = filepath.Join(clone, index)
	}
	before, err := os.ReadFile(index)
	require.NoError(t, err)

	c, err := f.g.Compare(ctx, clone, "", "", "")
	require.NoError(t, err)
	assert.Contains(t, c.Text, "+++ b/pkg/new.txt")
	assert.Contains(t, c.Text, "+two")
	assert.Equal(t, 3, c.Files)
	assert.Equal(t, 3, c.Insertions, "one line of calc.go and the two of the new file; a binary file counts no lines")
	assert.Equal(t, 1, c.Deletions)
	st, err := f.g.Status(ctx, clone)
	require.NoError(t, err)
	states := map[string]string{}
	for _, fs := range st.Files {
		states[fs.Path] = fs.State
	}
	assert.Equal(t, map[string]string{"calc.go": "modified", "pkg/new.txt": "untracked", "blob.bin": "untracked"}, states, "what was untracked is untracked still")
	after, err := os.ReadFile(index)
	require.NoError(t, err)
	assert.Equal(t, before, after, "the index is byte for byte what it was")
	left, err := filepath.Glob(filepath.Join(f.g.Home(), "index-*"))
	require.NoError(t, err)
	assert.Empty(t, left, "the copy of the index is thrown away")

	// against a ref, the work tree's untracked files are in the diff too
	head, err := f.g.Resolve(ctx, clone, "HEAD")
	require.NoError(t, err)
	against, err := f.g.Compare(ctx, clone, head, "", "pkg")
	require.NoError(t, err)
	assert.Equal(t, 1, against.Files)
	_, err = f.g.Compare(ctx, clone, "no-such-ref", "", "")
	assert.True(t, fault.HasCode(err, gitws.CodeRefNotFound))
}

// Status says where the branch stands against the one it tracks, and the
// log pages.
func TestStatusSaysTheUpstreamAndTheLogPages(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	_, clone, _ := f.open(t, "repo")
	st, err := f.g.Status(ctx, clone)
	require.NoError(t, err)
	assert.Empty(t, st.Upstream, "a new branch tracks none")
	sh(t, clone, "branch", "--set-upstream-to", "origin/main")
	for i := range 3 {
		require.NoError(t, os.WriteFile(filepath.Join(clone, "n.txt"), []byte(strconv.Itoa(i)), 0o644))
		_, _, cerr := f.g.Commit(ctx, clone, f.id, "commit "+strconv.Itoa(i), nil)
		require.NoError(t, cerr)
	}
	st, err = f.g.Status(ctx, clone)
	require.NoError(t, err)
	assert.Equal(t, "origin/main", st.Upstream)
	assert.Equal(t, 3, st.Ahead)
	assert.Zero(t, st.Behind)

	page, err := f.g.LogFrom(ctx, clone, 0, 2)
	require.NoError(t, err)
	require.Len(t, page, 2)
	assert.Equal(t, "commit 2", page[0].Subject)
	next, err := f.g.LogFrom(ctx, clone, 2, 2)
	require.NoError(t, err)
	require.Len(t, next, 2)
	assert.Equal(t, "commit 0", next[0].Subject)

	files, err := f.g.Committed(ctx, clone, "HEAD")
	require.NoError(t, err)
	assert.Equal(t, []gitws.FileStatus{{Path: "n.txt", State: "modified"}}, files)
}

// A file changed in the same second it was last recorded, to the same size,
// is still in the diff. Git cannot tell such a file from its times and its
// size, so it compares the content of any file that is not older than the
// index; the diff reads a copy of the index, and the copy must keep the
// index's time, or a second later every file would look older than it. (The
// copy was once dated now, and such a change was missed about one run in a
// hundred: whenever a second ended between the change and the diff.)
func TestDiffSeesAChangeMadeInTheSecondTheIndexWasWritten(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	_, clone, _ := f.open(t, "repo")
	file := filepath.Join(clone, "calc.go")
	before := "package calc\n\nfunc Add(a, b int) int { return a - b }\n"
	after := "package calc\n\nfunc Add(a, b int) int { return a + b }\n"
	// record the file and change it within one second of the clock, however
	// many tries that takes
	for try := 0; ; try++ {
		require.Less(t, try, 20, "the file was never recorded and changed within one second")
		require.NoError(t, os.WriteFile(file, []byte(before), 0o644))
		sh(t, clone, "add", "calc.go")
		recorded := time.Now().Unix()
		require.NoError(t, os.WriteFile(file, []byte(after), 0o644))
		if time.Now().Unix() == recorded {
			break
		}
	}
	// the diff is asked for once that second has ended: the fact waited on is
	// the clock's, and nothing sleeps
	for began := time.Now().Unix(); time.Now().Unix() == began; {
		runtime.Gosched()
	}
	c, err := f.g.Compare(ctx, clone, "", "", "")
	require.NoError(t, err)
	assert.Contains(t, c.Text, "+func Add(a, b int) int { return a + b }", "the change is in the diff")
	assert.Equal(t, 1, c.Files)
}
