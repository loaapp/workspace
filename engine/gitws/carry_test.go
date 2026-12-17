package gitws_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/engine/fault"
	"github.com/loaapp/workspace/engine/gitws"
)

// The guard is in the package, so an embedder that calls it with no engine
// has it: a commit, a checkout and a checkpoint made directly through a Git
// built as an embedder builds one.

func putIn(t *testing.T, root, rel, content string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
	require.NoError(t, os.WriteFile(p, []byte(content), 0o644))
}

func TestADirectCommitThroughThePackageIsGuarded(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	_, clone, head := f.open(t, "repo")
	put(t, clone, ".github/workflows/evil.yml", "on: push\n")
	put(t, clone, "ok.txt", "fine\n")
	index := sh(t, clone, "ls-files", "-s")

	_, _, err := f.g.Commit(ctx, clone, f.id, "a change", nil)
	require.Error(t, err)
	assert.True(t, fault.HasCode(err, gitws.CodeProtected), "%v", err)
	changes, total, op := gitws.ProtectedIn(err)
	assert.Equal(t, []gitws.ProtectedChange{{Path: ".github/workflows/evil.yml", Change: "added"}}, changes, "the details name the path and its change")
	assert.Contains(t, err.Error(), "`.github/workflows` holds CI pipelines", "the reason says why")
	assert.Equal(t, 1, total)
	assert.Equal(t, "commit", op)
	assert.Equal(t, head, sh(t, clone, "rev-parse", "HEAD"), "nothing was committed")
	assert.Equal(t, index, sh(t, clone, "ls-files", "-s"), "the index is as it was")
	assert.Empty(t, sh(t, clone, "diff", "--cached", "--name-only"))

	// what the cleanup to come will ask: the same answer, from the tree
	found, err := f.g.ProtectedChanges(ctx, clone, "")
	require.NoError(t, err)
	assert.Equal(t, []gitws.ProtectedChange{{Path: ".github/workflows/evil.yml", Change: "added",
		Why: "`.github/workflows` holds CI pipelines (they run with the repository's credentials)"}}, found)
	assert.Equal(t, index, sh(t, clone, "ls-files", "-s"), "asking touches no index")
}

func TestADirectCheckpointLeavesAProtectedChangeOutAndSaysSo(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	_, clone, head := f.open(t, "repo")

	clean, err := f.g.Checkpoint(ctx, clone, f.id, "end")
	require.NoError(t, err)
	assert.Empty(t, clean.Hash)
	assert.NotNil(t, clean.LeftOut, "the list is there every time, empty when nothing was left out")
	assert.Empty(t, clean.LeftOut)
	assert.False(t, clean.OnlyLeftOut)

	put(t, clone, ".env", "TOKEN=made-up\n")
	put(t, clone, "work.txt", "work\n")
	cp, err := f.g.Checkpoint(ctx, clone, f.id, "end")
	require.NoError(t, err)
	require.NotEmpty(t, cp.Hash)
	assert.NotEqual(t, head, cp.Hash)
	assert.Equal(t, []gitws.ProtectedChange{{Path: ".env", Change: "added", Why: "`.env*` files hold environment secrets"}}, cp.LeftOut)
	assert.Equal(t, 1, cp.LeftOutTotal)
	assert.True(t, cp.OnlyLeftOut, "the tree is still dirty, and only by .env")
	assert.Equal(t, "work.txt", sh(t, clone, "show", "--name-only", "--format=", cp.Hash), "the checkpoint holds the work and not .env")
	_, err = os.Stat(filepath.Join(clone, ".env"))
	assert.NoError(t, err, "the left-out file stays in the tree")
	st, err := f.g.Status(ctx, clone)
	require.NoError(t, err)
	assert.Equal(t, []gitws.FileStatus{{Path: ".env", State: "untracked"}}, st.Files)

	// dirty only by what is left out: nothing to commit, the list again
	again, err := f.g.Checkpoint(ctx, clone, f.id, "end")
	require.NoError(t, err)
	assert.Empty(t, again.Hash)
	assert.Len(t, again.LeftOut, 1)
	assert.True(t, again.OnlyLeftOut)
	assert.Equal(t, cp.Hash, sh(t, clone, "rev-parse", "HEAD"))
}

func TestADirectCheckoutIsRefusedWhileAProtectedChangeIsInTheTree(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	_, clone, head := f.open(t, "repo")
	put(t, clone, "a.txt", "a\n")
	_, _, err := f.g.Commit(ctx, clone, f.id, "a", nil)
	require.NoError(t, err)
	put(t, clone, ".vscode/tasks.json", "{}\n")
	put(t, clone, "wip.txt", "wip\n")
	at := sh(t, clone, "rev-parse", "HEAD")

	_, err = f.g.Checkout(ctx, clone, f.id, head, "back")
	require.Error(t, err)
	assert.True(t, fault.HasCode(err, gitws.CodeProtected), "%v", err)
	changes, _, op := gitws.ProtectedIn(err)
	assert.Equal(t, "checkout", op)
	require.Len(t, changes, 1)
	assert.Equal(t, ".vscode/tasks.json", changes[0].Path)
	assert.Equal(t, at, sh(t, clone, "rev-parse", "HEAD"), "no checkpoint and no move")
	for _, p := range []string{".vscode/tasks.json", "wip.txt", "a.txt"} {
		_, err := os.Stat(filepath.Join(clone, p))
		assert.NoError(t, err, "%s is where it was", p)
	}
}

// The embedder's own names are guarded as the built-in ones are.
func TestTheEmbeddersOwnNamesAreNotCarried(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	g, err := gitws.New(gitws.Options{Hidden: gitws.HidesNothing, Runner: gitws.Exec{Path: gitPath(t)}, Home: dir(t), Clock: f.clock,
		Protected: map[string]string{"arbor.toml": "it configures the node"}})
	require.NoError(t, err)
	_, clone, _ := f.open(t, "repo")
	put(t, clone, "conf/arbor.toml", "x = 1\n")
	_, _, err = g.Commit(ctx, clone, f.id, "conf", nil)
	assert.True(t, fault.HasCode(err, gitws.CodeProtected), "%v", err)
	changes, _, _ := gitws.ProtectedIn(err)
	assert.Equal(t, []gitws.ProtectedChange{{Path: "conf/arbor.toml", Change: "added"}}, changes)
	assert.Contains(t, err.Error(), "`arbor.toml`: it configures the node")
}
