package files

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/engine/state"
)

func keptBefore(content map[string]string) func(string) (io.ReadCloser, error) {
	return func(path string) (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(content[path])), nil }
}

// A path whose directory resolves outside the root now (a link a command
// put in place) is at no version the change knows: nothing is touched, and
// nothing is written outside the root.
func TestRecoverWritesNothingThroughALinkOutOfTheRoot(t *testing.T) {
	root, outside := tempRoot(t), tempRoot(t)
	put(t, outside, "a.txt", "A\n")
	require.NoError(t, os.Symlink(outside, filepath.Join(root, "sub")))
	r := state.Receipt{ID: "r1", State: state.Unfinished, Kept: true, Files: []state.ReceiptFile{
		{Path: "sub/a.txt", Before: Hash([]byte("a\n")), Mode: 0o644, Size: 2, Intended: Hash([]byte("A\n"))},
	}}
	got, err := Recover(bg, root, r, keptBefore(map[string]string{"sub/a.txt": "a\n"}))
	require.NoError(t, err)
	assert.Equal(t, state.Abandoned, got.How)
	assert.Equal(t, []string{"sub/a.txt"}, got.Elsewhere)
	assert.Equal(t, "A\n", content(t, outside, "a.txt"))
}

// A path whose intended version the receipt does not know, and that is not
// at its version before, cannot be told from a third write: let go.
func TestRecoverLetsGoWhatItCannotTell(t *testing.T) {
	root := tempRoot(t)
	put(t, root, "a.txt", "A\n")
	r := state.Receipt{ID: "r1", State: state.Unfinished, Kept: true, Files: []state.ReceiptFile{{Path: "a.txt", Before: Hash([]byte("a\n")), Mode: 0o644, Size: 2}}}
	got, err := Recover(bg, root, r, keptBefore(map[string]string{"a.txt": "a\n"}))
	require.NoError(t, err)
	assert.Equal(t, state.Abandoned, got.How)
	assert.Equal(t, "A\n", content(t, root, "a.txt"))
}

// What was kept is put back with its mode; a file that was absent is
// removed.
func TestRecoverPutsBackContentAndMode(t *testing.T) {
	root := tempRoot(t)
	put(t, root, "run.sh", "new\n")
	put(t, root, "made.txt", "made\n")
	r := state.Receipt{ID: "r1", State: state.Unfinished, Kept: true, Files: []state.ReceiptFile{
		{Path: "run.sh", Before: Hash([]byte("old\n")), Mode: 0o755, Size: 4, Intended: Hash([]byte("new\n"))},
		{Path: "made.txt", Before: state.Absent, Intended: Hash([]byte("made\n"))},
	}}
	got, err := Recover(bg, root, r, keptBefore(map[string]string{"run.sh": "old\n"}))
	require.NoError(t, err)
	assert.Equal(t, state.PutBack, got.How)
	assert.Equal(t, []string{"run.sh", "made.txt"}, got.PutBack)
	assert.Equal(t, "old\n", content(t, root, "run.sh"))
	fi, err := os.Stat(filepath.Join(root, "run.sh"))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o755), fi.Mode().Perm())
	assert.NoFileExists(t, filepath.Join(root, "made.txt"))
}
