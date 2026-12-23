package gitws_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/engine/enginetest"
	"github.com/loaapp/workspace/engine/fault"
	"github.com/loaapp/workspace/engine/gitws"
)

// has says repo holds the object, reachable or not.
func has(t *testing.T, repo, object string) bool {
	t.Helper()
	cmd := exec.Command(gitPath(t), "cat-file", "-e", object)
	cmd.Dir = repo
	return cmd.Run() == nil
}

// refs are the names of the refs of repo under prefix.
func refs(t *testing.T, repo string, prefix ...string) []string {
	t.Helper()
	out := sh(t, repo, append([]string{"for-each-ref", "--format=%(refname)"}, prefix...)...)
	if out == "" {
		return nil
	}
	return strings.Split(out, "\n")
}

// commitIn writes a file in a work tree and commits it, answering the commit.
func (f *fx) commitIn(t *testing.T, tree, name string) string {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(tree, name), []byte(name+"\n"), 0o644))
	h, changed, err := f.g.Commit(context.Background(), tree, f.id, "add "+name, nil)
	require.NoError(t, err)
	require.True(t, changed)
	return h
}

// A branch is made at a commit with no work tree: the ref exists and nothing
// else does. The same commit again is nothing to do; another commit, the
// default branch and a commit the repository does not have are refused, each
// with its own code, and a refused call leaves no ref.
func TestCreateBranchAtACommit(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	mirror, tree, base := f.open(t, "a")
	tip := f.commitIn(t, tree, "one.txt")

	require.NoError(t, f.g.CreateBranch(ctx, mirror, "arbor/s2/fork", tip))
	assert.Equal(t, tip, sh(t, mirror, "rev-parse", "refs/heads/arbor/s2/fork"))
	assert.NotContains(t, sh(t, mirror, "worktree", "list"), "arbor/s2/fork", "no tree was placed")

	require.NoError(t, f.g.CreateBranch(ctx, mirror, "arbor/s2/fork", tip), "the same commit again")

	err := f.g.CreateBranch(ctx, mirror, "arbor/s2/fork", base)
	require.Error(t, err)
	assert.True(t, fault.HasCode(err, gitws.CodeBranchExists), "%v", err)
	assert.Equal(t, tip, sh(t, mirror, "rev-parse", "refs/heads/arbor/s2/fork"), "a refused call moves nothing")

	err = f.g.CreateBranch(ctx, mirror, "main", tip)
	assert.True(t, fault.HasCode(err, gitws.CodeBranchIsDefault), "%v", err)
	err = f.g.CreateBranch(ctx, mirror, "main", base)
	assert.True(t, fault.HasCode(err, gitws.CodeBranchIsDefault), "the default branch is refused even at its own commit: %v", err)

	err = f.g.CreateBranch(ctx, mirror, "arbor/s2/none", "0123456789012345678901234567890123456789")
	assert.True(t, fault.HasCode(err, gitws.CodeCommitNotThere), "%v", err)
	assert.Empty(t, refs(t, mirror, "refs/heads/arbor/s2/none"))

	err = f.g.CreateBranch(ctx, mirror, "tree@0123456789abcdef", tip)
	assert.True(t, fault.HasCode(err, "req.invalid"), "the unnamed trees' key is not a branch: %v", err)
	_, err = f.g.AddWorktree(ctx, mirror, filepath.Join(dir(t), "t"), "tree@x", base)
	assert.True(t, fault.HasCode(err, "req.invalid"), "%v", err)
	_, err = f.g.Snapshot(ctx, tree, "x", gitws.SnapshotOptions{Branch: "tree@x"})
	assert.True(t, fault.HasCode(err, "req.invalid"), "%v", err)
	assert.Error(t, f.g.CreateBranch(ctx, mirror, "--bad", tip), "a branch git would read as an option")
	assert.Error(t, f.g.CreateBranch(ctx, mirror, "a..b", tip), "not a branch name")
	assert.Error(t, f.g.CreateBranch(ctx, mirror, "x", "--all"), "a commit git would read as an option")
}

// A fork's branch is what a place at that commit meets: it is taken when its
// tip is the commit asked for.
func TestCreatedBranchIsMetByAPlace(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	mirror, tree, _ := f.open(t, "a")
	tip := f.commitIn(t, tree, "one.txt")
	require.NoError(t, f.g.CreateBranch(ctx, mirror, "arbor/s2/fork", tip))
	p, err := f.g.PlaceAt(ctx, gitws.PlaceAtRequest{Mirror: mirror, Tree: filepath.Join(dir(t), "fork"), Branch: "arbor/s2/fork", At: tip})
	require.NoError(t, err)
	assert.Equal(t, tip, p.Head)
}

// Removing a workspace's refs deletes its branch and what it saved, keeps
// every other workspace's refs, commits and tree, and prunes what nothing
// reaches. Two workspaces share their base; after one is removed the other
// is whole, and its tree still works.
func TestRemoveWorkspaceRefsKeepsTheOthers(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	mirror, a, base := f.open(t, "a")
	_, b, _ := f.open(t, "b")
	aTip := f.commitIn(t, a, "a1.txt")
	bTip := f.commitIn(t, b, "b1.txt")
	// a saved head: a checkout back to the base moves a's branch off aTip
	co, err := f.g.Checkout(ctx, a, f.id, base, "back")
	require.NoError(t, err)
	require.NotEmpty(t, co.Saved)
	bCo, err := f.g.Checkout(ctx, b, f.id, base, "back")
	require.NoError(t, err)
	require.NotEmpty(t, bCo.Saved)
	aOnly := f.commitIn(t, a, "a2.txt") // reachable from a's branch alone
	aSnap, err := f.g.Snapshot(ctx, a, "a", gitws.SnapshotOptions{})
	require.NoError(t, err)
	bSnap, err := f.g.Snapshot(ctx, b, "b", gitws.SnapshotOptions{})
	require.NoError(t, err)
	assert.Equal(t, "s1", bSnap.ID, "b's snapshots are numbered from one of their own")
	remote := sh(t, f.remote, "for-each-ref")

	// a tree that still has the branch is refused, and nothing is removed
	_, err = f.g.RemoveWorkspaceRefs(ctx, mirror, "arbor/s1/a", gitws.PruneOptions{})
	require.Error(t, err)
	assert.True(t, fault.HasCode(err, gitws.CodeBranchCheckedOut), "%v", err)
	assert.NotEmpty(t, refs(t, mirror, "refs/heads/arbor/s1/a"))

	_, err = f.g.Remove(ctx, mirror, a)
	require.NoError(t, err)
	res, err := f.g.RemoveWorkspaceRefs(ctx, mirror, "arbor/s1/a", gitws.PruneOptions{})
	require.NoError(t, err)
	assert.Len(t, res.Refs, 3, "its branch, its saved head and its snapshot: nothing of b's")
	assert.Contains(t, res.Refs, "refs/heads/arbor/s1/a")
	assert.Contains(t, res.Refs, co.Saved)
	assert.Contains(t, res.Refs, aSnap.Ref)
	assert.True(t, res.Pruned)
	assert.Positive(t, res.Objects)

	assert.Empty(t, refs(t, mirror, "refs/heads/arbor/s1/a"))
	assert.False(t, has(t, mirror, aOnly), "a's own commit is gone")
	assert.False(t, has(t, mirror, aTip), "so is the head it saved")
	assert.True(t, has(t, mirror, base), "the shared base stays")
	assert.True(t, has(t, mirror, bTip) && has(t, mirror, bCo.Saved), "b's commits stay")
	assert.False(t, has(t, mirror, aSnap.Commit), "a's snapshot commit is gone with its ref")
	assert.True(t, has(t, mirror, bSnap.Commit), "b's snapshot still resolves")
	got, err := f.g.SnapshotOf(ctx, b, "", "")
	require.NoError(t, err)
	assert.Equal(t, bSnap.Commit, got.Commit)
	assert.Equal(t, bTip, sh(t, mirror, "rev-parse", bCo.Saved))
	assert.NotEmpty(t, refs(t, mirror, "refs/heads/arbor/s1/b"))
	assert.Len(t, refs(t, mirror, gitws.SnapshotRefs), 1, "b's snapshot is left, a's is gone")
	assert.Contains(t, refs(t, mirror, gitws.SnapshotRefs)[0], "/arbor/s1/b/")
	assert.NotContains(t, res.Refs, "x")
	sh(t, mirror, "fsck", "--no-dangling")

	// b's tree works
	assert.Equal(t, "", sh(t, b, "status", "--porcelain"))
	f.commitIn(t, b, "b2.txt")
	sh(t, b, "fsck", "--no-dangling")
	assert.Equal(t, remote, sh(t, f.remote, "for-each-ref"), "no remote is touched")

	// twice: nothing left to remove, and no error
	again, err := f.g.RemoveWorkspaceRefs(ctx, mirror, "arbor/s1/a", gitws.PruneOptions{})
	require.NoError(t, err)
	assert.Empty(t, again.Refs)
	assert.Zero(t, again.Objects)

	// the last workspace goes the same way
	_, err = f.g.Remove(ctx, mirror, b)
	require.NoError(t, err)
	last, err := f.g.RemoveWorkspaceRefs(ctx, mirror, "arbor/s1/b", gitws.PruneOptions{})
	require.NoError(t, err)
	assert.Contains(t, last.Refs, "refs/heads/arbor/s1/b")
	assert.Contains(t, last.Refs, bCo.Saved)
	assert.Empty(t, refs(t, mirror, "refs/heads", "refs/workspace"), "the mirror keeps no ref of a workspace")
	assert.True(t, has(t, mirror, base))
	assert.Equal(t, remote, sh(t, f.remote, "for-each-ref"))
}

// A grace keeps what is younger than it: a writer that has made objects and
// not yet pointed a ref at them loses nothing.
func TestRemoveWorkspaceRefsGraceKeepsYoungObjects(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	mirror, a, _ := f.open(t, "a")
	tip := f.commitIn(t, a, "a1.txt")
	_, err := f.g.Remove(ctx, mirror, a)
	require.NoError(t, err)
	res, err := f.g.RemoveWorkspaceRefs(ctx, mirror, "arbor/s1/a", gitws.PruneOptions{Grace: gitws.DefaultPruneGrace})
	require.NoError(t, err)
	assert.Equal(t, []string{"refs/heads/arbor/s1/a"}, res.Refs)
	assert.Zero(t, res.Objects)
	assert.True(t, has(t, mirror, tip), "the commit is minutes old: the grace keeps it")
}

// The default branch is never a workspace's to delete, a name that is not a
// branch is refused, and a branch nobody made is no error.
func TestRemoveWorkspaceRefsRefusals(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	mirror, _, _ := f.open(t, "a")
	_, err := f.g.RemoveWorkspaceRefs(ctx, mirror, "main", gitws.PruneOptions{})
	assert.True(t, fault.HasCode(err, gitws.CodeBranchIsDefault), "%v", err)
	assert.NotEmpty(t, refs(t, mirror, "refs/heads/main", "refs/remotes/origin/main"))
	_, err = f.g.RemoveWorkspaceRefs(ctx, mirror, "--x", gitws.PruneOptions{})
	assert.Error(t, err)
	res, err := f.g.RemoveWorkspaceRefs(ctx, mirror, "arbor/s9/never", gitws.PruneOptions{})
	require.NoError(t, err)
	assert.Empty(t, res.Refs)
}

// A person's clone loses the workspace's refs and nothing else: no object is
// pruned there, since git's reachability does not see the work a person has
// not yet made a ref of. Their stash, their reflog-only commits and their
// checkout stay.
func TestRemoveWorkspaceRefsInALocalClone(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	roots := dir(t)
	local := filepath.Join(roots, "mine")
	sh(t, roots, "clone", f.remote, local)
	sh(t, local, "remote", "set-head", "origin", "main")
	tree := filepath.Join(dir(t), "beside")
	p, err := f.g.Place(ctx, gitws.PlaceRequest{Local: local, Roots: []string{roots}, Tree: tree, Branch: "arbor/s1/loc"})
	require.NoError(t, err)

	// the person's own: a stash, a commit only a reflog reaches, a stray object, uncommitted work
	require.NoError(t, os.WriteFile(filepath.Join(local, "calc.go"), []byte("package calc\n// stashed\n"), 0o644))
	sh(t, local, "stash")
	require.NoError(t, os.WriteFile(filepath.Join(local, "gone.txt"), []byte("gone\n"), 0o644))
	sh(t, local, "add", "gone.txt")
	sh(t, local, "commit", "-m", "to be undone")
	undone := sh(t, local, "rev-parse", "HEAD")
	sh(t, local, "reset", "--hard", "HEAD~1")
	require.NoError(t, os.WriteFile(filepath.Join(roots, "stray.txt"), []byte("a blob nobody points at\n"), 0o644))
	stray := sh(t, local, "hash-object", "-w", filepath.Join(roots, "stray.txt"))
	require.NoError(t, os.WriteFile(filepath.Join(local, "wip.txt"), []byte("mine\n"), 0o644))

	tip := f.commitIn(t, tree, "w.txt")
	// the person's own remote-tracking ref of that name is theirs, as everything else of the clone
	sh(t, local, "update-ref", "refs/remotes/origin/arbor/s1/loc", tip)
	co, err := f.g.Checkout(ctx, tree, f.id, p.Base, "back")
	require.NoError(t, err)
	require.NotEmpty(t, co.Saved)
	_, err = f.g.Remove(ctx, local, tree)
	require.NoError(t, err)

	res, err := f.g.RemoveWorkspaceRefs(ctx, local, "arbor/s1/loc", gitws.PruneOptions{})
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"refs/heads/arbor/s1/loc", co.Saved}, res.Refs)
	assert.False(t, res.Pruned, "a person's clone is never pruned")
	assert.Zero(t, res.Objects)
	assert.Empty(t, refs(t, local, "refs/heads/arbor", "refs/workspace"))
	assert.NotEmpty(t, refs(t, local, "refs/remotes/origin/arbor/s1/loc"), "a person's clone keeps its remote-tracking refs")

	assert.True(t, has(t, local, tip), "the objects stay: git cannot be asked what a person has not made a ref of yet")
	assert.True(t, has(t, local, undone))
	assert.True(t, has(t, local, stray))
	assert.NotEmpty(t, sh(t, local, "stash", "list"))
	assert.Equal(t, "main", sh(t, local, "rev-parse", "--abbrev-ref", "HEAD"))
	_, err = os.Stat(filepath.Join(local, "wip.txt"))
	assert.NoError(t, err)
}

// Snapshots are numbered and kept per workspace: a workspace that has taken
// more than it keeps loses its own oldest and nobody else's.
func TestSnapshotsAreKeptPerWorkspace(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	_, a, _ := f.open(t, "a")
	_, b, _ := f.open(t, "b")
	first, err := f.g.Snapshot(ctx, b, "b first", gitws.SnapshotOptions{Keep: 2})
	require.NoError(t, err)
	for i := 0; i < 3; i++ {
		_, err = f.g.Snapshot(ctx, a, "a", gitws.SnapshotOptions{Keep: 2})
		require.NoError(t, err)
	}
	as, err := f.g.Snapshots(ctx, a, "")
	require.NoError(t, err)
	require.Len(t, as, 2)
	assert.Equal(t, []string{"s3", "s2"}, []string{as[0].ID, as[1].ID})
	bs, err := f.g.Snapshots(ctx, b, "")
	require.NoError(t, err)
	require.Len(t, bs, 1, "a's window did not trim b's")
	assert.Equal(t, first.Commit, bs[0].Commit)
}

// prune is a RemoveWorkspaceRefs run from the middle of a writer: the
// workspace "gone" is removed (its tree, then its refs and what only it
// reached), started in a goroutine by start. Waited says the prune had to
// wait for the writer, which it must; finish ends the prune and answers its
// result.
type prune struct {
	t      *testing.T
	done   chan error
	res    gitws.RefsRemoved
	waited bool
}

// goneWorkspace makes a workspace with a commit only it reaches, and removes
// its tree.
func (f *fx) goneWorkspace(t *testing.T) (mirror, tip string) {
	t.Helper()
	mirror, tree, _ := f.open(t, "gone")
	tip = f.commitIn(t, tree, "gone.txt")
	_, err := f.g.Remove(context.Background(), mirror, tree)
	require.NoError(t, err)
	return mirror, tip
}

// start begins the prune of "gone" and answers when it either waits for the
// hold (waited) or, having needed none, has finished.
func (f *fx) start(t *testing.T, mirror string) *prune {
	t.Helper()
	p := &prune{t: t, done: make(chan error, 1)}
	waited := make(chan struct{}, 1)
	gitws.OnPruneWait(f.g, func() { waited <- struct{}{} })
	go func() {
		var err error
		p.res, err = f.g.RemoveWorkspaceRefs(context.Background(), mirror, "arbor/s1/gone", gitws.PruneOptions{})
		p.done <- err
	}()
	select {
	case <-waited:
		p.waited = true
	case err := <-p.done:
		require.NoError(t, err)
		p.done <- nil // it ran to its end without waiting for anyone
	}
	return p
}

func (p *prune) finish() gitws.RefsRemoved {
	p.t.Helper()
	require.NoError(p.t, <-p.done)
	return p.res
}

// A prune that runs now waits for a snapshot between the objects it has made
// and the ref it points at them: it is a real RemoveWorkspaceRefs, started at
// the moment after the snapshot's commit-tree. Without the exclusive hold it
// runs through and takes the commit.
func TestAPruneWaitsForASnapshotInFlight(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	mirror, goneTip := f.goneWorkspace(t)
	_, a, _ := f.open(t, "a")
	require.NoError(t, os.WriteFile(filepath.Join(a, "new.txt"), []byte("new\n"), 0o644))
	var p *prune
	f.rec.after = func(c gitws.Cmd) {
		if hasArg(c.Args, "commit-tree") && p == nil {
			p = f.start(t, mirror)
		}
	}
	snap, err := f.g.Snapshot(ctx, a, "in flight", gitws.SnapshotOptions{Branch: "arbor/s1/a"})
	require.NoError(t, err, "a prune that ran between the commit and its ref took the commit")
	require.NotNil(t, p)
	assert.True(t, p.waited, "the prune waited for the snapshot")
	res := p.finish()
	assert.True(t, res.Pruned)
	assert.True(t, has(t, mirror, snap.Commit), "the snapshot's commit survived")
	assert.False(t, has(t, mirror, goneTip), "and the removed workspace's is gone: the prune ran, at the end")
	sh(t, mirror, "fsck", "--no-dangling")
}

// armedHook installs a reference-transaction hook that, once armed, stops
// the next ref update of the repository after its objects are written and
// before the ref moves, and lets it go when told. It answers the arm, and
// wait (blocks until a command is stopped there) and release.
func (f *fx) armedHook(t *testing.T) (arm func(), wait func(), release func()) {
	t.Helper()
	root := dir(t)
	armed, ready, gate := filepath.Join(root, "armed"), filepath.Join(root, "ready"), filepath.Join(root, "gate")
	require.NoError(t, syscall.Mkfifo(ready, 0o600))
	require.NoError(t, syscall.Mkfifo(gate, 0o600))
	script := "#!/bin/sh\n[ \"$1\" = prepared ] || exit 0\n[ -e " + armed + " ] || exit 0\nrm " + armed + "\necho x > " + ready + "\ncat " + gate + " > /dev/null\n"
	require.NoError(t, os.WriteFile(filepath.Join(f.home, "hooks", "reference-transaction"), []byte(script), 0o755))
	return func() { require.NoError(t, os.WriteFile(armed, nil, 0o600)) },
		func() {
			done := make(chan error, 1)
			go func() { _, err := os.ReadFile(ready); done <- err }()
			select {
			case err := <-done:
				require.NoError(t, err)
			case <-time.After(30 * time.Second): // a hang guard, not a wait
				t.Fatal("the writer never reached the reference-transaction hook: nothing was in flight to wait for")
			}
		},
		func() { require.NoError(t, os.WriteFile(gate, []byte("go\n"), 0o600)) }
}

// The same for a commit (a checkpoint is one): the commit object is written,
// the ref not yet moved.
func TestAPruneWaitsForACommitInFlight(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	mirror, goneTip := f.goneWorkspace(t)
	_, a, _ := f.open(t, "a")
	arm, wait, release := f.armedHook(t)
	require.NoError(t, os.WriteFile(filepath.Join(a, "c.txt"), []byte("c\n"), 0o644))
	arm()
	type out struct {
		h   string
		err error
	}
	got := make(chan out, 1)
	go func() {
		h, _, err := f.g.Commit(ctx, a, f.id, "checkpoint in flight", nil)
		got <- out{h, err}
	}()
	wait()
	p := f.start(t, mirror)
	release()
	o := <-got
	require.NoError(t, o.err, "a prune that ran between the commit and its ref took the commit")
	assert.True(t, p.waited, "the prune waited for the commit")
	p.finish()
	assert.True(t, has(t, mirror, o.h))
	assert.False(t, has(t, mirror, goneTip))
	sh(t, mirror, "fsck", "--no-dangling")
}

// And for a fetch run from a work tree into the mirror's refs: its objects
// are in, its refs not yet.
func TestAPruneWaitsForAFetchInFlight(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	mirror, goneTip := f.goneWorkspace(t)
	_, a, _ := f.open(t, "a")
	s := enginetest.ServeGit(t, f.remote, enginetest.GitServerOptions{Credential: enginetest.MadeUpCredential})
	want := advance(t, f.remote, "more.go")
	arm, wait, release := f.armedHook(t)
	arm()
	got := make(chan error, 1)
	go func() {
		_, err := f.g.FetchFrom(ctx, a, gitws.Remote{URL: s.URL, PlainHTTP: true, Credential: func(context.Context) (string, error) { return enginetest.MadeUpCredential, nil }})
		got <- err
	}()
	wait()
	p := f.start(t, mirror)
	release()
	require.NoError(t, <-got, "a prune that ran between the fetch's objects and its refs took them")
	assert.True(t, p.waited, "the prune waited for the fetch")
	p.finish()
	assert.True(t, has(t, mirror, want), "what the fetch brought is in, and referenced")
	assert.Equal(t, want, sh(t, mirror, "rev-parse", "refs/remotes/origin/main"))
	assert.False(t, has(t, mirror, goneTip))
}

// A prune that waits ends with its context: unavailable, retryable, and the
// writer is not hurt.
func TestAPruneThatWaitsEndsWithItsContext(t *testing.T) {
	f := newFx(t)
	mirror, _ := f.goneWorkspace(t)
	_, a, _ := f.open(t, "a")
	arm, wait, release := f.armedHook(t)
	require.NoError(t, os.WriteFile(filepath.Join(a, "c.txt"), []byte("c\n"), 0o644))
	arm()
	got := make(chan error, 1)
	go func() {
		_, _, err := f.g.Commit(context.Background(), a, f.id, "held", nil)
		got <- err
	}()
	wait()
	ctx, cancel := context.WithCancel(context.Background())
	gitws.OnPruneWait(f.g, func() { cancel() })
	_, err := f.g.RemoveWorkspaceRefs(ctx, mirror, "arbor/s1/gone", gitws.PruneOptions{})
	require.Error(t, err)
	assert.True(t, fault.IsRetryable(err), "%v", err)
	assert.True(t, fault.HasCode(err, "unavailable"), "%v", err)
	release()
	require.NoError(t, <-got)
	// a second call, with nobody in flight, prunes
	res, err := f.g.RemoveWorkspaceRefs(context.Background(), mirror, "arbor/s1/gone", gitws.PruneOptions{})
	require.NoError(t, err)
	assert.True(t, res.Pruned)
}

func hasArg(args []string, a string) bool {
	for _, x := range args {
		if x == a {
			return true
		}
	}
	return false
}

// A person's own checkout is a branch no workspace removes, in a clone that
// names no default branch too: refused, and the branch and its reflog stay.
func TestRemoveWorkspaceRefsRefusesAPersonsCheckedOutBranch(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	roots := dir(t)
	local := filepath.Join(roots, "mine")
	sh(t, roots, "clone", f.remote, local)
	sh(t, local, "remote", "set-head", "origin", "-d")
	sh(t, local, "config", "core.logAllRefUpdates", "true")
	require.NoError(t, os.WriteFile(filepath.Join(local, "x.txt"), []byte("x\n"), 0o644))
	sh(t, local, "add", "x.txt")
	sh(t, local, "commit", "-m", "mine")
	tip := sh(t, local, "rev-parse", "HEAD")
	reflog := sh(t, local, "reflog", "show", "refs/heads/main")
	require.NotEmpty(t, reflog)
	_, err := gitDefault(t, f, local)
	require.Error(t, err, "the clone names no default branch")

	_, err = f.g.RemoveWorkspaceRefs(ctx, local, "main", gitws.PruneOptions{})
	require.Error(t, err)
	assert.True(t, fault.HasCode(err, gitws.CodeBranchCheckedOut), "%v", err)
	assert.Equal(t, tip, sh(t, local, "rev-parse", "refs/heads/main"))
	assert.Equal(t, reflog, sh(t, local, "reflog", "show", "refs/heads/main"), "the reflog is whole")
}

func gitDefault(t *testing.T, f *fx, repo string) (string, error) {
	return f.g.DefaultBranch(context.Background(), repo)
}

// The branch is validated as a branch: a revision is not one.
func TestRemoveWorkspaceRefsRefusesWhatIsNotABranch(t *testing.T) {
	f := newFx(t)
	mirror, tree, _ := f.open(t, "a")
	f.commitIn(t, tree, "a.txt")
	_, err := f.g.Remove(context.Background(), mirror, tree)
	require.NoError(t, err)
	for _, name := range []string{"tree@0123456789abcdef", "arbor/s1/a~1", "arbor/s1/a^", "arbor/s1/a@{1}", "@{-1}", "a..b", "refs/heads/arbor/s1/a"} {
		_, err := f.g.RemoveWorkspaceRefs(context.Background(), mirror, name, gitws.PruneOptions{})
		require.Error(t, err, name)
		assert.True(t, fault.HasCode(err, "req.invalid"), "%s: %v", name, err)
	}
	assert.NotEmpty(t, refs(t, mirror, "refs/heads/arbor/s1/a"))
}

// A snapshot belongs to the workspace by the branch it was given, not by
// where the tree's head is: it keeps its id and its place on a detached head
// and after the head moves to another branch, and it is removed with the
// workspace.
func TestSnapshotsFollowTheWorkspacesBranchNotTheHead(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	mirror, a, _ := f.open(t, "a")
	opts := gitws.SnapshotOptions{Branch: "arbor/s1/a"}
	s1, err := f.g.Snapshot(ctx, a, "one", opts)
	require.NoError(t, err)
	sh(t, a, "checkout", "-q", "--detach")
	require.NoError(t, os.WriteFile(filepath.Join(a, "d.txt"), []byte("d\n"), 0o644))
	s2, err := f.g.Snapshot(ctx, a, "detached", opts)
	require.NoError(t, err, "a detached tree snapshots")
	assert.Equal(t, "s2", s2.ID)
	sh(t, a, "checkout", "-q", "-b", "other")
	s3, err := f.g.Snapshot(ctx, a, "moved", opts)
	require.NoError(t, err)
	assert.Equal(t, "s3", s3.ID, "an id is one thing for the workspace's life")
	got, err := f.g.SnapshotOf(ctx, a, opts.Branch, "s1")
	require.NoError(t, err)
	assert.Equal(t, s1.Commit, got.Commit)
	assert.Empty(t, refs(t, mirror, "refs/workspace/snapshots/other"))

	sh(t, a, "checkout", "-q", "arbor/s1/a")
	_, err = f.g.Remove(ctx, mirror, a)
	require.NoError(t, err)
	res, err := f.g.RemoveWorkspaceRefs(ctx, mirror, "arbor/s1/a", gitws.PruneOptions{})
	require.NoError(t, err)
	assert.Empty(t, refs(t, mirror, gitws.SnapshotRefs))
	assert.Len(t, res.Refs, 4, "the branch and three snapshots")
	assert.False(t, has(t, mirror, s3.Commit))
}

// The names in the namespace that begin alike are told apart: a workspace
// "a" and a workspace "ab" (and "a/b" where the names allow) each lose only
// their own.
func TestRemovingOneWorkspaceKeepsTheOneWhoseNameBeginsAlike(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	mirror, a, _ := f.open(t, "a")
	_, ab, _ := f.open(t, "ab")
	_, err := f.g.Snapshot(ctx, a, "a", gitws.SnapshotOptions{Branch: "arbor/s1/a"})
	require.NoError(t, err)
	abSnap, err := f.g.Snapshot(ctx, ab, "ab", gitws.SnapshotOptions{Branch: "arbor/s1/ab"})
	require.NoError(t, err)
	_, err = f.g.Remove(ctx, mirror, a)
	require.NoError(t, err)
	_, err = f.g.RemoveWorkspaceRefs(ctx, mirror, "arbor/s1/a", gitws.PruneOptions{})
	require.NoError(t, err)
	assert.Equal(t, []string{abSnap.Ref}, refs(t, mirror, gitws.SnapshotRefs))
	assert.NotEmpty(t, refs(t, mirror, "refs/heads/arbor/s1/ab"))
}

// A snapshot interrupted after it added the files leaves blobs only in its
// private index, which no prune counts. A prune for another workspace then
// takes them, and the next snapshot of the first must still be taken: it
// rebuilds the index once and tries again.
func TestASnapshotSurvivesAPruneOfItsInterruptedIndex(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	mirror, _ := f.goneWorkspace(t)
	_, a, _ := f.open(t, "a")
	opts := gitws.SnapshotOptions{Branch: "arbor/s1/a"}
	file := filepath.Join(a, "only-in-the-index.txt")
	require.NoError(t, os.WriteFile(file, []byte("not committed, not staged\n"), 0o644))
	// not racily clean: git re-reads a file changed in the second its index was written
	old := time.Now().Add(-time.Hour)
	require.NoError(t, os.Chtimes(file, old, old))

	stop, cancel := context.WithCancel(ctx)
	f.rec.after = func(c gitws.Cmd) {
		if hasArg(c.Args, "add") {
			cancel() // the guard ended it: the files are added, nothing is written after
		}
	}
	_, err := f.g.Snapshot(stop, a, "interrupted", opts)
	require.Error(t, err)
	f.rec.after = nil

	_, err = f.g.RemoveWorkspaceRefs(ctx, mirror, "arbor/s1/gone", gitws.PruneOptions{})
	require.NoError(t, err)

	snap, err := f.g.Snapshot(ctx, a, "after the prune", opts)
	require.NoError(t, err, "the private index named blobs the prune took")
	assert.True(t, has(t, mirror, snap.Commit))
	sh(t, mirror, "fsck", "--no-dangling")
}

// A workspace's branch that was pushed leaves its remote-tracking ref in the
// mirror (a fetch makes it): removing the workspace's refs removes that too, in
// the same transaction, so the mirror holds nothing of it and the prune frees
// what only it reached. The remote's own branch is not touched, nor any other
// ref of the repository's, nor another workspace's tracking ref (a branch that
// begins with this one's name included).
func TestRemoveWorkspaceRefsAlsoRemovesTheMirrorsRemoteTrackingRef(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	mirror, a, _ := f.open(t, "a")
	_, b, _ := f.open(t, "b")
	aTip := f.commitIn(t, a, "a1.txt")
	bTip := f.commitIn(t, b, "b1.txt")
	sh(t, a, "push", f.remote, "HEAD:refs/heads/arbor/s1/a")
	sh(t, a, "push", f.remote, "HEAD:refs/heads/arbor/s1/ab")
	sh(t, b, "push", f.remote, "HEAD:refs/heads/arbor/s1/b")
	sh(t, mirror, "fetch", "origin")
	for _, name := range []string{"arbor/s1/a", "arbor/s1/ab", "arbor/s1/b", "main"} {
		require.Contains(t, refs(t, mirror, "refs/remotes/origin"), "refs/remotes/origin/"+name)
	}
	remoteTip := sh(t, f.remote, "rev-parse", "refs/heads/arbor/s1/a")
	// the tracking ref is all that reaches a's tip in the mirror once its branch is gone
	_, err := f.g.Remove(ctx, mirror, a)
	require.NoError(t, err)

	res, err := f.g.RemoveWorkspaceRefs(ctx, mirror, "arbor/s1/a", gitws.PruneOptions{})
	require.NoError(t, err)
	assert.Contains(t, res.Refs, "refs/remotes/origin/arbor/s1/a", "the tracking ref is said among the refs removed")
	assert.Empty(t, refs(t, mirror, "refs/remotes/origin/arbor/s1/a"), "the mirror holds no ref of the workspace")
	assert.Equal(t, []string{"refs/remotes/origin/arbor/s1/ab"}, refs(t, mirror, "refs/remotes/origin/arbor/s1/ab"), "a branch that begins with this name keeps its own")
	assert.NotEmpty(t, refs(t, mirror, "refs/remotes/origin/arbor/s1/b"), "another workspace's stays")
	assert.NotEmpty(t, refs(t, mirror, "refs/remotes/origin/main"), "the repository's own stay")
	assert.Equal(t, remoteTip, sh(t, f.remote, "rev-parse", "refs/heads/arbor/s1/a"), "the remote's branch is not the mirror's to delete")
	assert.True(t, has(t, mirror, aTip), "a's tip is still reached by arbor/s1/ab, which the same push made")
	assert.True(t, has(t, mirror, bTip))

	again, err := f.g.RemoveWorkspaceRefs(ctx, mirror, "arbor/s1/a", gitws.PruneOptions{})
	require.NoError(t, err)
	assert.Empty(t, again.Refs, "a second call finds nothing to remove")
}

// The objects only a workspace's tracking ref reached are pruned with it, and kept where the caller
// asks to keep remote-tracking refs.
func TestRemoveWorkspaceRefsFreesWhatOnlyTheTrackingRefReached(t *testing.T) {
	ctx := context.Background()
	for _, keep := range []bool{false, true} {
		f := newFx(t)
		mirror, a, _ := f.open(t, "a")
		aTip := f.commitIn(t, a, "a1.txt")
		sh(t, a, "push", f.remote, "HEAD:refs/heads/arbor/s1/a")
		sh(t, mirror, "fetch", "origin")
		_, err := f.g.Remove(ctx, mirror, a)
		require.NoError(t, err)
		res, err := f.g.RemoveWorkspaceRefs(ctx, mirror, "arbor/s1/a", gitws.PruneOptions{KeepRemoteTracking: keep})
		require.NoError(t, err)
		if keep {
			assert.NotEmpty(t, refs(t, mirror, "refs/remotes/origin/arbor/s1/a"))
			assert.True(t, has(t, mirror, aTip), "kept with its ref")
			assert.NotContains(t, res.Refs, "refs/remotes/origin/arbor/s1/a")
		} else {
			assert.Empty(t, refs(t, mirror, "refs/remotes/origin/arbor/s1/a"))
			assert.False(t, has(t, mirror, aTip), "nothing in the mirror reaches it: pruned")
		}
	}
}
