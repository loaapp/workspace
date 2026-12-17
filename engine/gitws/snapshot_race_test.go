package gitws_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/engine/fault"
	"github.com/loaapp/workspace/engine/gitws"
)

// The tree is allowed to change under a snapshot: a command is outside the
// engine's change lock, so a write of the file tools may be in flight as a
// command's snapshot is taken, and a process of the workspace (a bundler, a
// test runner) makes and removes files of its own while one is. git lists
// the files and then reads each, and a file gone in between failed the
// whole snapshot. These tests make that happen on a real filesystem.

// churnDirs is how many directories the churn writes in, and churnMost the
// most files it makes: a bound on its loop, which in practice ends long
// before, when the test has taken its snapshots.
const (
	churnDirs = 8
	churnMost = 1 << 22
)

// raceSnapshots is how many snapshots a race test takes while the churn
// runs. On the owner's Mac, before the fix, about half of all snapshots
// taken against the churn failed, so twenty fail nearly every run, and they
// take well under a second.
const raceSnapshots = 20

// churn makes files under clone and takes them away again as fast as it
// can, until the func it answers is called, which waits for its end. made
// names the n-th file (its directory is chosen for it) and gone says what
// becomes of it: renamed onto keep, or removed. It is a busy loop on
// purpose: the race is between git's listing of a file and its read of it,
// both inside git, and nothing but a filesystem that changes all the time
// meets it.
func churn(t *testing.T, clone string, made func(n int) string, keep string) (stop func()) {
	t.Helper()
	for d := 0; d < churnDirs; d++ {
		require.NoError(t, os.MkdirAll(filepath.Join(clone, fmt.Sprintf("d%d", d)), 0o755))
	}
	var done atomic.Bool
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for n := 0; n < churnMost && !done.Load(); n++ {
			dir := filepath.Join(clone, fmt.Sprintf("d%d", n%churnDirs))
			p := filepath.Join(dir, made(n))
			if os.WriteFile(p, []byte("churn\n"), 0o644) != nil {
				continue
			}
			if keep != "" {
				_ = os.Rename(p, filepath.Join(dir, keep))
			} else {
				_ = os.Remove(p)
			}
		}
	}()
	return func() { done.Store(true); wg.Wait() }
}

// The engine's own writes are atomic: a temporary file beside the target,
// renamed over it. A snapshot leaves those temporary files out, before git
// looks at them, so a write in flight never fails a snapshot, and no
// snapshot holds one.
func TestASnapshotLeavesOutTheEnginesTemporaryFiles(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	_, clone, _ := f.open(t, "repo")
	stop := churn(t, clone, func(n int) string { return fmt.Sprintf(".held.txt%s%d", gitws.WriteTemporaryInfix, n) }, "held.txt")
	var failed []string
	for i := 0; i < raceSnapshots; i++ {
		if _, err := f.g.Snapshot(ctx, clone, "before a command", gitws.SnapshotOptions{}); err != nil {
			failed = append(failed, err.Error())
		}
	}
	stop()
	assert.Empty(t, failed, "a snapshot failed while the engine's writes came and went")

	// a check's candidate, made beside its file, is left out too; a user's
	// file that only looks like an older temporary name is not
	put(t, clone, "d0/"+gitws.CheckTemporaryPrefix+"7.go", "package d0\n")
	put(t, clone, "d0/.notes.txt.tmp-1", "a user's own file\n")
	put(t, clone, ".top.txt"+gitws.WriteTemporaryInfix+"9", "left over\n")
	s, err := f.g.Snapshot(ctx, clone, "after the churn", gitws.SnapshotOptions{})
	require.NoError(t, err)
	held := sh(t, clone, "ls-tree", "-r", "--name-only", s.Commit)
	assert.NotContains(t, held, gitws.WriteTemporaryInfix, "no snapshot holds a write's temporary file")
	assert.NotContains(t, held, gitws.CheckTemporaryPrefix, "nor a check's candidate")
	assert.Contains(t, strings.Split(held, "\n"), "d0/.notes.txt.tmp-1", "a user's file of the older shape is the user's, and is held")
	assert.Contains(t, strings.Split(held, "\n"), "d0/held.txt")
}

// A process of the workspace's own makes and removes files while
// snapshots are taken, as a bundler does. A snapshot is tried again when
// git met a file that vanished as it read it; one that still cannot be
// taken is said to be because the files were changing, and is never git's
// failure: a snapshot that left out a file still there would be a wrong
// picture, so none is better than a partial one.
func TestASnapshotWhileAProcessMakesAndRemovesFiles(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	_, clone, _ := f.open(t, "repo")
	stop := churn(t, clone, func(n int) string { return fmt.Sprintf("bundle-%d.js", n) }, "")
	var other []string
	taken := 0
	for i := 0; i < raceSnapshots; i++ {
		_, err := f.g.Snapshot(ctx, clone, "before a command", gitws.SnapshotOptions{})
		switch {
		case err == nil:
			taken++
		case fault.HasCode(err, gitws.CodeTreeChanging):
			assert.NotContains(t, err.Error(), "bundle-", "the reason names no path: a hidden one may be the one that vanished")
		default:
			other = append(other, err.Error())
		}
	}
	stop()
	assert.Empty(t, other, "every snapshot was taken or said the files were changing")
	t.Logf("%d of %d snapshots taken against the churn", taken, raceSnapshots)

	// once the files are still, a snapshot is taken, and holds none of what came and went
	s, err := f.g.Snapshot(ctx, clone, "after the churn", gitws.SnapshotOptions{})
	require.NoError(t, err)
	assert.NotContains(t, sh(t, clone, "ls-tree", "-r", "--name-only", s.Commit), "bundle-")
}

// failing is a runner that answers the first few `add`s with what git says
// of a file that vanished between its listing and its read, and runs the
// rest as they are. what is git's message, said of a path.
type failing struct {
	next  gitws.Runner
	what  string
	exit  int
	times int

	mu   sync.Mutex
	adds int
}

func (r *failing) Run(ctx context.Context, c gitws.Cmd) (gitws.Result, error) {
	if !isAdd(c.Args) {
		return r.next.Run(ctx, c)
	}
	r.mu.Lock()
	r.adds++
	n := r.adds
	r.mu.Unlock()
	if n <= r.times {
		return gitws.Result{Exit: r.exit, Stderr: []byte(r.what)}, nil
	}
	return r.next.Run(ctx, c)
}

func (r *failing) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.adds
}

// isAdd says git's arguments, past the -c flags, are an add.
func isAdd(args []string) bool {
	for i := 0; i < len(args); i++ {
		if args[i] == "-c" {
			i++
			continue
		}
		return args[i] == "add"
	}
	return false
}

func failingFx(t *testing.T, what string, exit, times int) (*fx, *failing, string) {
	t.Helper()
	f := newFx(t)
	_, clone, _ := f.open(t, "repo")
	r := &failing{next: gitws.Exec{Path: gitPath(t)}, what: what, exit: exit, times: times}
	g, err := gitws.New(gitws.Options{Hidden: gitws.HidesNothing, Runner: r, Home: f.home, Clock: f.clock, PATH: "/usr/bin:/bin"})
	require.NoError(t, err)
	f.g = g
	return f, r, clone
}

// git's words for a file that vanished or changed as it read it, each
// found by making it happen on the versions of gitws.ChangedUnderTried
// (TestARealGitSaysAVanishedFileInTheFormMatched makes the first happen
// wherever the suite runs): between the listing and the
// stat, between the stat and the open, and a file rewritten in place as it
// was read.
var changedUnder = map[string]string{
	"stat": "fatal: unable to stat 'd3/bundle-41.js': No such file or directory\n",
	"open": "error: open(\"d3/bundle-41.js\"): No such file or directory\nerror: unable to index file 'd3/bundle-41.js'\nfatal: adding files failed\n",
	"read": "error: short read while indexing d6/grow.txt\nerror: d6/grow.txt: failed to insert into database\nerror: unable to index file 'd6/grow.txt'\nfatal: updating files failed\n",
}

// The retry, made certain: git says a file vanished as it read it, and the
// snapshot is tried again, and taken. Past the bound it is said to be the
// files changing, after exactly the bound's tries. Any other failure of
// git's is not tried again.
func TestASnapshotIsTriedAgainOnlyWhenAFileChangedUnderIt(t *testing.T) {
	ctx := context.Background()
	for name, what := range changedUnder {
		t.Run(name, func(t *testing.T) {
			f, r, clone := failingFx(t, what, 128, 1)
			s, err := f.g.Snapshot(ctx, clone, "before a command", gitws.SnapshotOptions{})
			require.NoError(t, err, "tried again and taken")
			assert.Equal(t, "s1", s.ID)
			assert.Equal(t, 2, r.count(), "once failed, once taken")

			f, r, clone = failingFx(t, what, 128, 1000)
			_, err = f.g.Snapshot(ctx, clone, "before a command", gitws.SnapshotOptions{})
			require.Error(t, err)
			assert.Equal(t, gitws.CodeTreeChanging, fault.CodeOf(err))
			assert.NotContains(t, err.Error(), "bundle-", "no path of git's")
			assert.NotContains(t, err.Error(), "grow.txt", "no path of git's")
			assert.Equal(t, gitws.SnapshotTries, r.count(), "tried the bound's times, and no more")
			list, err := f.g.Snapshots(ctx, clone, "")
			require.NoError(t, err)
			assert.Empty(t, list, "no snapshot was made of a part of the tree")
		})
	}
	t.Run("another failure", func(t *testing.T) {
		f, r, clone := failingFx(t, "fatal: unable to stat 'd3/x.js': Permission denied\n", 128, 1000)
		_, err := f.g.Snapshot(ctx, clone, "before a command", gitws.SnapshotOptions{})
		require.Error(t, err)
		assert.Equal(t, gitws.CodeGit, fault.CodeOf(err), "git's own failure, as before")
		assert.Equal(t, 1, r.count(), "not tried again")
	})
}

// A diff against the work tree tells git of every untracked file, and git
// stats each: a write in flight, or a process's file, failed it as it
// failed a snapshot. The engine's temporary files are left out, and a file
// that vanished is tried again, as for a snapshot.
func TestADiffOfTheTreeWhileFilesComeAndGo(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	_, clone, _ := f.open(t, "repo")
	put(t, clone, "calc.go", "package calc\n\n// changed\n")
	stop := churn(t, clone, func(n int) string { return fmt.Sprintf(".held.txt%s%d", gitws.WriteTemporaryInfix, n) }, "held.txt")
	var failed []string
	for i := 0; i < raceSnapshots; i++ {
		if _, err := f.g.Compare(ctx, clone, "", "", ""); err != nil {
			failed = append(failed, err.Error())
		}
	}
	stop()
	assert.Empty(t, failed, "a diff failed while the engine's writes came and went")

	f, r, clone := failingFx(t, changedUnder["stat"], 128, 1)
	put(t, clone, "calc.go", "package calc\n\n// changed\n")
	c, err := f.g.Compare(ctx, clone, "", "", "")
	require.NoError(t, err)
	assert.Equal(t, 1, c.Files)
	assert.Equal(t, 2, r.count())
}

// A commit stages what the caller named and leaves out the engine's own
// temporary files, which are never the caller's. A file the caller named
// that vanished is the caller's to hear about: it is not tried again, and
// nothing is committed of less than was asked.
func TestACommitLeavesOutTheEnginesTemporaryFiles(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	_, clone, _ := f.open(t, "repo")
	put(t, clone, "src/a.go", "package src\n")
	put(t, clone, "src/.a.go"+gitws.WriteTemporaryInfix+"3", "in flight\n")
	put(t, clone, ".b.go"+gitws.WriteTemporaryInfix+"4", "in flight\n")
	_, changed, err := f.g.Commit(ctx, clone, f.id, "add a", []string{"src"})
	require.NoError(t, err)
	require.True(t, changed)
	_, changed, err = f.g.Commit(ctx, clone, f.id, "everything", nil)
	require.NoError(t, err)
	assert.False(t, changed, "nothing but the engine's temporary files differs")
	held := sh(t, clone, "ls-tree", "-r", "--name-only", "HEAD")
	assert.Contains(t, held, "src/a.go")
	assert.NotContains(t, held, gitws.WriteTemporaryInfix)

	g, r, gclone := failingFx(t, changedUnder["stat"], 128, 1)
	put(t, gclone, "x.go", "package x\n")
	_, _, err = g.g.Commit(ctx, gclone, g.id, "x", []string{"x.go"})
	require.Error(t, err)
	assert.Equal(t, gitws.CodeGit, fault.CodeOf(err), "git's words, for the caller")
	assert.Equal(t, 1, r.count(), "not tried again")
}
