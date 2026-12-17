package gitws_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/engine/fault"
	"github.com/loaapp/workspace/engine/gitws"
	"github.com/loaapp/workspace/internal/testenv"
)

// What a command can leave in the tree that `git add` cannot take: a
// repository made inside it, with or without a commit, a file no one may
// read, and a lock on the index. The guard judges by name before any add,
// so none of them stops it judging, and each is refused by name, never as
// git's own failure.

// nestedRepository makes sub, a repository of its own inside clone, with a
// file and, where committed, a commit.
func nestedRepository(t *testing.T, clone string, committed bool) {
	t.Helper()
	sub := filepath.Join(clone, "sub")
	sh(t, clone, "init", "-q", sub)
	put(t, clone, "sub/a.txt", "x\n")
	if committed {
		sh(t, sub, "add", "a.txt")
		sh(t, sub, "commit", "-q", "-m", "x")
	}
}

// unreadable puts a file of mode 000 at rel, which git cannot read; a test
// run as root reads it all the same, and cannot hold what this holds.
func unreadable(t *testing.T, clone, rel string) {
	t.Helper()
	if os.Geteuid() == 0 {
		testenv.Skip(t, "the test runs as root, who reads a file of mode 000")
	}
	p := filepath.Join(clone, filepath.FromSlash(rel))
	require.NoError(t, os.WriteFile(p, []byte("x\n"), 0o000))
	t.Cleanup(func() { _ = os.Chmod(p, 0o600) })
}

func TestACommitRefusesARepositoryInsideTheTreeByName(t *testing.T) {
	for name, committed := range map[string]bool{"with no commit": false, "with a commit": true} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			f := newFx(t)
			_, clone, head := f.open(t, "repo")
			nestedRepository(t, clone, committed)
			put(t, clone, "ok.txt", "fine\n")
			index := sh(t, clone, "ls-files", "-s")

			_, _, err := f.g.Commit(ctx, clone, f.id, "everything", nil)
			require.Error(t, err)
			assert.True(t, fault.HasCode(err, gitws.CodeProtected), "%v", err)
			changes, total, op := gitws.ProtectedIn(err)
			assert.Equal(t, []gitws.ProtectedChange{{Path: "sub", Change: "added"}}, changes)
			assert.Equal(t, 1, total)
			assert.Equal(t, "commit", op)
			assert.Contains(t, err.Error(), "sub (added: it is a repository of its own inside the tree")
			assert.Equal(t, []string{"sub"}, gitws.RepositoriesIn(err), "the refusal says which paths are repositories")
			assert.Equal(t, head, sh(t, clone, "rev-parse", "HEAD"), "nothing was committed")
			assert.Equal(t, index, sh(t, clone, "ls-files", "-s"), "the index is as it was")

			found, err := f.g.ProtectedChanges(ctx, clone, "")
			require.NoError(t, err)
			assert.Equal(t, "sub", found[0].Path, "%+v", found)
			assert.Equal(t, index, sh(t, clone, "ls-files", "-s"), "asking touches no index")

			h, changed, err := f.g.Commit(ctx, clone, f.id, "ok", []string{"ok.txt"})
			require.NoError(t, err, "a commit of other paths, by name, goes")
			assert.True(t, changed)
			assert.Equal(t, "ok.txt", sh(t, clone, "show", "--name-only", "--format=", h))
		})
	}
}

// A checkpoint leaves a repository inside the tree out, and says so, as it
// leaves out any protected path; what else differs is committed.
func TestACheckpointLeavesOutARepositoryInsideTheTree(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	_, clone, _ := f.open(t, "repo")
	nestedRepository(t, clone, false)
	put(t, clone, "work.txt", "work\n")

	cp, err := f.g.Checkpoint(ctx, clone, f.id, "end")
	require.NoError(t, err)
	require.NotEmpty(t, cp.Hash)
	require.Len(t, cp.LeftOut, 1)
	assert.Equal(t, "sub", cp.LeftOut[0].Path)
	assert.Equal(t, 1, cp.LeftOutTotal)
	assert.True(t, cp.OnlyLeftOut)
	assert.Equal(t, "work.txt", sh(t, clone, "show", "--name-only", "--format=", cp.Hash))
	_, err = os.Stat(filepath.Join(clone, "sub", ".git"))
	assert.NoError(t, err, "the repository stays in the tree as it was")
}

// A file git cannot read refuses a whole-tree commit naming it; the index
// and the files are as they were, and the other files go by name.
func TestACommitRefusesAFileGitCannotReadByName(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	_, clone, head := f.open(t, "repo")
	put(t, clone, "ok.txt", "fine\n")
	unreadable(t, clone, "locked")
	index := sh(t, clone, "ls-files", "-s")

	_, _, err := f.g.Commit(ctx, clone, f.id, "everything", nil)
	require.Error(t, err)
	assert.Equal(t, gitws.CodeUnreadable, fault.CodeOf(err), "%v", err)
	assert.Contains(t, err.Error(), "git cannot read files the commit would carry: locked")
	assert.Equal(t, head, sh(t, clone, "rev-parse", "HEAD"))
	assert.Equal(t, index, sh(t, clone, "ls-files", "-s"), "the index is as it was")

	_, changed, err := f.g.Commit(ctx, clone, f.id, "ok", []string{"ok.txt"})
	require.NoError(t, err)
	assert.True(t, changed)
}

// A lock on the index, left by a git that stopped, refuses a commit naming
// the lock, never as git's own failure.
func TestACommitRefusesALockedIndexByName(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	_, clone, head := f.open(t, "repo")
	put(t, clone, "ok.txt", "fine\n")
	lock := sh(t, clone, "rev-parse", "--path-format=absolute", "--git-path", "index.lock")
	require.NoError(t, os.WriteFile(lock, nil, 0o644))

	_, _, err := f.g.Commit(ctx, clone, f.id, "everything", nil)
	require.Error(t, err)
	assert.Equal(t, gitws.CodeIndexLocked, fault.CodeOf(err), "%v", err)
	assert.Contains(t, err.Error(), "index.lock")
	assert.NotContains(t, err.Error(), f.home, "no path of this machine")
	assert.Equal(t, head, sh(t, clone, "rev-parse", "HEAD"))
	_, err = os.Stat(lock)
	assert.NoError(t, err, "the lock is not the engine's to remove")
}

// What git cannot add is left out of a snapshot by name, and the snapshot
// says what: it holds nothing of either, not even what an earlier snapshot
// held of the file before it could no longer be read. The repository's own
// index is not touched.
func TestASnapshotLeavesOutWhatGitCannotAdd(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	_, clone, _ := f.open(t, "repo")
	put(t, clone, "locked", "readable once\n")
	s1, err := f.g.Snapshot(ctx, clone, "before", gitws.SnapshotOptions{})
	require.NoError(t, err)
	assert.Empty(t, s1.LeftOut)
	assert.Contains(t, sh(t, clone, "ls-tree", "-r", "--name-only", s1.Commit), "locked")

	nestedRepository(t, clone, false)
	require.NoError(t, os.Remove(filepath.Join(clone, "locked")))
	unreadable(t, clone, "locked")
	put(t, clone, "new.txt", "new\n")
	before := repository(t, clone)
	s2, err := f.g.Snapshot(ctx, clone, "after", gitws.SnapshotOptions{})
	require.NoError(t, err, "what git cannot add stopped the snapshot")
	assert.Equal(t, []string{"locked", "sub"}, s2.LeftOut)
	held := strings.Fields(sh(t, clone, "ls-tree", "-r", "--name-only", s2.Commit))
	assert.Contains(t, held, "new.txt")
	assert.NotContains(t, held, "locked", "the snapshot holds what an earlier one had of a file it left out")
	for _, p := range held {
		assert.False(t, strings.HasPrefix(p, "sub/") || p == "sub", "the snapshot holds %s", p)
	}
	assert.Equal(t, before, repository(t, clone), "the snapshot touched the repository's own")

	again, err := f.g.Snapshot(ctx, clone, "again", gitws.SnapshotOptions{})
	require.NoError(t, err)
	assert.Equal(t, []string{"locked", "sub"}, again.LeftOut, "said every time, not once")
}
