package gitws_test

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"sort"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/engine/gitws"
)

// The listing by name lists what the index has and what is untracked and
// not ignored, a repository inside the tree once, as its directory with a
// `/` after it, and the engine's temporary files not at all; what git
// ignores is in neither. It reads no file's content: a file no one may
// read and a repository with no commit do not stop it, and it writes
// nothing into the repository.
func TestNamesListsTheTreeByName(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	_, clone, _ := f.open(t, "repo")
	put(t, clone, ".gitignore", "build/\n")
	put(t, clone, ".github/workflows/ci.yml", "on: push\n")
	sh(t, clone, "add", "-A")
	sh(t, clone, "commit", "-q", "-m", "ci")
	put(t, clone, "build/out.bin", "ignored\n")
	put(t, clone, "notes.txt", "untracked\n")
	put(t, clone, "src/.a.go"+gitws.WriteTemporaryInfix+"3", "in flight\n")
	nestedRepository(t, clone, false)
	unreadable(t, clone, "locked")
	before := repository(t, clone)

	n, err := f.g.Names(ctx, clone)
	require.NoError(t, err)
	assert.Equal(t, []string{".github/workflows/ci.yml", ".gitignore", "calc.go"}, n.Tracked)
	untracked := append([]string{}, n.Untracked...)
	sort.Strings(untracked)
	assert.Equal(t, []string{"locked", "notes.txt", "sub/"}, untracked)
	assert.Equal(t, before, repository(t, clone), "the listing wrote into the repository")
}

// git lists files, links and directories only: a FIFO or a socket at a
// protected name is in no listing.
func TestNamesNeverListsAFIFOOrASocket(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	_, clone, _ := f.open(t, "repo")
	require.NoError(t, syscall.Mkfifo(filepath.Join(clone, ".zshrc"), 0o600))
	short, err := os.MkdirTemp("", "s")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(short) })
	l, err := net.Listen("unix", filepath.Join(short, "s"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = l.Close() })
	require.NoError(t, os.Rename(filepath.Join(short, "s"), filepath.Join(clone, ".npmrc")))
	put(t, clone, ".bashrc", "a file, to show the listing works\n")
	n, err := f.g.Names(ctx, clone)
	require.NoError(t, err)
	assert.Equal(t, []string{".bashrc"}, n.Untracked)
}
