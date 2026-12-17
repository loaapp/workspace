package gitws_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/engine/fault"
	"github.com/loaapp/workspace/engine/gitws"
)

// repository is everything of a repository a snapshot must leave as it was:
// its index byte for byte, its head, its branch, its refs but the hidden
// ones, and what its own status says.
func repository(t *testing.T, clone string) string {
	t.Helper()
	index := strings.TrimSpace(sh(t, clone, "rev-parse", "--git-path", "index"))
	if !filepath.IsAbs(index) {
		index = filepath.Join(clone, index)
	}
	raw, err := os.ReadFile(index)
	require.NoError(t, err)
	refs := sh(t, clone, "for-each-ref", "--format=%(refname) %(objectname)", "refs/heads", "refs/tags", "refs/remotes")
	return fmt.Sprintf("index %x\nhead %s\nbranch %s\nrefs %s\nstatus %s", raw, sh(t, clone, "rev-parse", "HEAD"),
		sh(t, clone, "rev-parse", "--abbrev-ref", "HEAD"), refs, sh(t, clone, "status", "--porcelain"))
}

func put(t *testing.T, clone, path, content string) {
	t.Helper()
	full := filepath.Join(clone, path)
	require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o755))
	require.NoError(t, os.WriteFile(full, []byte(content), 0o644))
}

// A snapshot holds the files as they are, tracked and untracked, and not
// what git ignores; and it touches nothing of the repository's own.
func TestASnapshotHoldsTheFilesAndTouchesNothingOfTheRepositorys(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	_, clone, _ := f.open(t, "repo")
	put(t, clone, ".gitignore", "node_modules/\n*.log\n")
	put(t, clone, "node_modules/dep/index.js", "module.exports = 1\n")
	put(t, clone, "build.log", "noise\n")
	put(t, clone, "src/new.go", "package src\n")
	put(t, clone, "staged.txt", "staged\n")
	sh(t, clone, "add", "staged.txt")
	before := repository(t, clone)

	s1, err := f.g.Snapshot(ctx, clone, "the start", gitws.SnapshotOptions{})
	require.NoError(t, err)
	assert.Equal(t, "s1", s1.ID)
	assert.Equal(t, "the start", s1.Why)
	assert.Equal(t, f.clock.Now().UTC().Truncate(time.Second), s1.At, "dated by the clock handed in")
	assert.Equal(t, before, repository(t, clone), "the index, the head, the branch, the refs and the status are as they were")

	held := sh(t, clone, "ls-tree", "-r", "--name-only", s1.Commit)
	assert.ElementsMatch(t, []string{".gitignore", "calc.go", "src/new.go", "staged.txt"}, strings.Split(held, "\n"), "tracked and untracked, and nothing git ignores")

	// nothing changed: the same tree, a second snapshot, found by its id
	s2, err := f.g.Snapshot(ctx, clone, "before p1", gitws.SnapshotOptions{})
	require.NoError(t, err)
	assert.Equal(t, "s2", s2.ID)
	assert.Equal(t, s1.Tree, s2.Tree)
	none, err := f.g.Between(ctx, clone, s1, s2)
	require.NoError(t, err)
	assert.Empty(t, none)

	// what a command did, between the snapshot before it and the one after
	put(t, clone, "calc.go", "package calc\n\nfunc Add(a, b int) int { return a + b }\n")
	put(t, clone, "src/made.go", "package src\n")
	require.NoError(t, os.Remove(filepath.Join(clone, "src/new.go")))
	put(t, clone, "node_modules/dep/other.js", "ignored\n")
	s3, err := f.g.Snapshot(ctx, clone, "after p1", gitws.SnapshotOptions{})
	require.NoError(t, err)
	changed, err := f.g.Between(ctx, clone, s2, s3)
	require.NoError(t, err)
	assert.ElementsMatch(t, []gitws.FileStatus{{Path: "calc.go", State: "modified"}, {Path: "src/made.go", State: "added"}, {Path: "src/new.go", State: "deleted"}}, changed,
		"exactly what changed, and nothing of what git ignores")

	list, err := f.g.Snapshots(ctx, clone, "")
	require.NoError(t, err)
	require.Len(t, list, 3)
	assert.Equal(t, []string{"s3", "s2", "s1"}, []string{list[0].ID, list[1].ID, list[2].ID}, "the newest first")
	assert.Equal(t, "after p1", list[0].Why)
	got, err := f.g.SnapshotOf(ctx, clone, "", "s2")
	require.NoError(t, err)
	assert.Equal(t, s2, got)
	newest, err := f.g.SnapshotOf(ctx, clone, "", "")
	require.NoError(t, err)
	assert.Equal(t, "s3", newest.ID)
	_, err = f.g.SnapshotOf(ctx, clone, "", "s9")
	assert.Equal(t, gitws.CodeSnapshotNotFound, fault.CodeOf(err))
	assert.NotContains(t, sh(t, clone, "log", "--format=%s"), "after p1", "a snapshot adds nothing to the branch's history")
	assert.NotContains(t, sh(t, clone, "branch", "-a")+sh(t, clone, "tag"), "snapshot", "and makes no branch and no tag")
	assert.Equal(t, strings.SplitN(before, "\nstatus ", 2)[0], strings.SplitN(repository(t, clone), "\nstatus ", 2)[0],
		"three snapshots on, the index, the head, the branch and the refs are still as they were")
}

// A restore puts the files back exactly: what the snapshot holds is written
// back, what was made since is removed, what git ignores is left alone, no
// ref moves, and the repository's own index is as it was.
func TestARestorePutsTheFilesBackAndNothingElse(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	_, clone, _ := f.open(t, "repo")
	put(t, clone, ".gitignore", "node_modules/\n")
	put(t, clone, "node_modules/dep/index.js", "installed\n")
	put(t, clone, "docs/guide.md", "the guide\n")
	put(t, clone, "staged.txt", "staged\n")
	sh(t, clone, "add", "staged.txt")
	good, err := f.g.Snapshot(ctx, clone, "before p1", gitws.SnapshotOptions{})
	require.NoError(t, err)

	// a command wrecks the tree, and commits
	require.NoError(t, os.RemoveAll(filepath.Join(clone, "docs")))
	put(t, clone, "calc.go", "wrecked\n")
	put(t, clone, "junk/a.txt", "junk\n")
	put(t, clone, "node_modules/dep/extra.js", "installed by the command\n")
	sh(t, clone, "commit", "-q", "-m", "a commit the command made", "--", "calc.go")
	committed := sh(t, clone, "rev-parse", "HEAD")
	wrecked := repository(t, clone)

	r, err := f.g.RestoreSnapshot(ctx, clone, good.ID, gitws.SnapshotOptions{})
	require.NoError(t, err)
	assert.Equal(t, good.ID, r.To.ID)
	assert.Equal(t, "before a restore to "+good.ID, r.Before.Why)
	assert.ElementsMatch(t, []gitws.FileStatus{{Path: "calc.go", State: "modified"}, {Path: "docs/guide.md", State: "added"}, {Path: "junk/a.txt", State: "deleted"}}, r.Files,
		"each file put back or removed")

	now, err := f.g.Snapshot(ctx, clone, "after the restore", gitws.SnapshotOptions{})
	require.NoError(t, err)
	assert.Equal(t, good.Tree, now.Tree, "the tree is exactly the snapshot's")
	b, err := os.ReadFile(filepath.Join(clone, "docs/guide.md"))
	require.NoError(t, err)
	assert.Equal(t, "the guide\n", string(b))
	assert.NoFileExists(t, filepath.Join(clone, "junk/a.txt"))
	assert.NoDirExists(t, filepath.Join(clone, "junk"), "a directory the command made is gone with its files")
	assert.FileExists(t, filepath.Join(clone, "node_modules/dep/extra.js"), "what git ignores is left alone")
	assert.Equal(t, committed, sh(t, clone, "rev-parse", "HEAD"), "no ref moved: the commit the command made stays")
	assert.Contains(t, sh(t, clone, "status", "--porcelain"), "M calc.go", "and shows as a difference")
	assert.Contains(t, sh(t, clone, "status", "--porcelain"), "A  staged.txt", "what was staged stays staged")
	lines := func(s string) []string {
		var keep []string
		for _, l := range strings.Split(s, "\n") {
			if !strings.HasPrefix(l, "status ") && !strings.Contains(l, "calc.go") && !strings.Contains(l, "junk") && !strings.Contains(l, "docs") {
				keep = append(keep, l)
			}
		}
		return keep
	}
	assert.Equal(t, lines(wrecked)[:4], lines(repository(t, clone))[:4], "the repository's index, head, branch and refs are as the command left them")

	// the restore can itself be put back
	_, err = f.g.RestoreSnapshot(ctx, clone, r.Before.ID, gitws.SnapshotOptions{})
	require.NoError(t, err)
	assert.FileExists(t, filepath.Join(clone, "junk/a.txt"))
	assert.NoFileExists(t, filepath.Join(clone, "docs/guide.md"))
	// to the newest, by default; and to one there is not
	_, err = f.g.Snapshot(ctx, clone, "after p2", gitws.SnapshotOptions{})
	require.NoError(t, err)
	latest, err := f.g.RestoreSnapshot(ctx, clone, "", gitws.SnapshotOptions{})
	require.NoError(t, err)
	assert.Empty(t, latest.Files, "the newest snapshot is the tree as it is: nothing to put back")
	_, err = f.g.RestoreSnapshot(ctx, clone, "s99", gitws.SnapshotOptions{})
	assert.Equal(t, gitws.CodeSnapshotNotFound, fault.CodeOf(err))
}

// The last so many are kept and an older one is gone; with ignored files
// turned on they are in a snapshot and a restore puts them back.
func TestSnapshotsArePrunedAndMayHoldIgnoredFiles(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	_, clone, _ := f.open(t, "repo")
	for i := range 6 {
		put(t, clone, "n.txt", fmt.Sprint(i))
		_, err := f.g.Snapshot(ctx, clone, fmt.Sprintf("before p%d", i+1), gitws.SnapshotOptions{Keep: 4})
		require.NoError(t, err)
	}
	list, err := f.g.Snapshots(ctx, clone, "")
	require.NoError(t, err)
	require.Len(t, list, 4)
	assert.Equal(t, "s6", list[0].ID)
	assert.Equal(t, "s3", list[3].ID)
	_, err = f.g.SnapshotOf(ctx, clone, "", "s1")
	require.Equal(t, gitws.CodeSnapshotNotFound, fault.CodeOf(err))
	assert.Contains(t, err.Error(), "s3 to s6", "the refusal says which are kept")
	next, err := f.g.Snapshot(ctx, clone, "after", gitws.SnapshotOptions{Keep: 4})
	require.NoError(t, err)
	assert.Equal(t, "s7", next.ID, "an id is never used twice")

	put(t, clone, ".gitignore", "cache/\n")
	put(t, clone, "cache/big.bin", "cached\n")
	all := gitws.SnapshotOptions{Ignored: true}
	with, err := f.g.Snapshot(ctx, clone, "with ignored", all)
	require.NoError(t, err)
	assert.Contains(t, sh(t, clone, "ls-tree", "-r", "--name-only", with.Commit), "cache/big.bin")
	require.NoError(t, os.RemoveAll(filepath.Join(clone, "cache")))
	_, err = f.g.RestoreSnapshot(ctx, clone, with.ID, all)
	require.NoError(t, err)
	assert.FileExists(t, filepath.Join(clone, "cache/big.bin"), "an ignored file a command deleted is put back where the embedder turned them on")
}

// A snapshot that was stopped part way leaves the next one able to run, and
// a change made in the second the repository's index was written, to the
// same size, is in the first snapshot: the copy of the index the snapshots
// start from keeps the index's own time.
func TestASnapshotAfterAStoppedOneAndASameSecondChange(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	_, clone, _ := f.open(t, "repo")
	file := filepath.Join(clone, "calc.go")
	before := "package calc\n\nfunc Add(a, b int) int { return a - b }\n"
	after := "package calc\n\nfunc Add(a, b int) int { return a + b }\n"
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
	for began := time.Now().Unix(); time.Now().Unix() == began; {
		runtime.Gosched()
	}
	s1, err := f.g.Snapshot(ctx, clone, "the start", gitws.SnapshotOptions{})
	require.NoError(t, err)
	assert.Contains(t, sh(t, clone, "show", s1.Commit+":calc.go"), "a + b", "the first snapshot holds the file as it is, not as the index last saw it")

	// a context that is already done stops the snapshot; the next one runs
	done, cancel := context.WithCancel(ctx)
	cancel()
	_, err = f.g.Snapshot(done, clone, "stopped", gitws.SnapshotOptions{})
	require.Error(t, err)
	put(t, clone, "later.txt", "later\n")
	s2, err := f.g.Snapshot(ctx, clone, "after the stopped one", gitws.SnapshotOptions{})
	require.NoError(t, err)
	assert.Equal(t, "s2", s2.ID)
	assert.Contains(t, sh(t, clone, "ls-tree", "-r", "--name-only", s2.Commit), "later.txt")
}
