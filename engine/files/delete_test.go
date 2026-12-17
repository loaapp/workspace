package files

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDeleteNeedsTheFilesVersion(t *testing.T) {
	tr, root := newTree(t, Options{})
	put(t, root, "a.txt", "one\n")

	_, err := tr.Delete(bg, DeleteArgs{Path: "a.txt"})
	de := requireCode(t, err, "conflict.unread_overwrite")
	assert.Contains(t, de.Reason, "names no version")
	assert.False(t, de.Retryable)

	_, err = tr.Delete(bg, DeleteArgs{Path: "a.txt", Shown: Hash([]byte("zero\n"))})
	de = requireCode(t, err, "conflict.stale_read")
	assert.Contains(t, de.Reason, "read it again, then delete it")
	assert.False(t, de.Retryable)
	assert.Equal(t, "one\n", content(t, root, "a.txt"))

	r, err := tr.Delete(bg, DeleteArgs{Path: "a.txt", Shown: Hash([]byte("one\n"))})
	require.NoError(t, err)
	require.Len(t, r.Files, 1)
	f := r.Files[0]
	assert.Equal(t, PatchFile{Op: "D", Path: "a.txt", Before: Hash([]byte("one\n")), Diff: f.Diff}, f)
	assert.Contains(t, f.Diff, "-one")
	assert.Equal(t, Receipt{}, r.Receipt, "a Tree without a journal keeps no receipt")
	assert.NoFileExists(t, filepath.Join(root, "a.txt"))
}

func TestDeleteRefusals(t *testing.T) {
	tr, root := newTree(t, Options{DenyRead: []string{"secret.txt"}})
	put(t, root, "secret.txt", "s\n")
	put(t, root, ".git/config", "[core]\n")
	require.NoError(t, os.MkdirAll(filepath.Join(root, "dir"), 0o755))
	outside := put(t, tempRoot(t), "out.txt", "o\n")
	require.NoError(t, os.Symlink(outside, filepath.Join(root, "out.txt")))
	for name, tc := range map[string]struct{ path, code, want string }{
		"no path":   {"", "req.invalid.params", "path is required"},
		"missing":   {"nope.txt", "not_found.file", "no file at nope.txt"},
		"directory": {"dir", "req.invalid.params", "a directory is not deleted or moved by this operation"},
		"outside":   {"../x.txt", "req.invalid.path", "outside"},
		"link out":  {"out.txt", "req.invalid.path", "outside"},
		"protected": {".git/config", "auth.forbidden.protected_path", ".git"},
		"hidden":    {"secret.txt", "auth.forbidden.deny_read", "secret.txt"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := tr.Delete(bg, DeleteArgs{Path: tc.path, Shown: Hash([]byte("s\n"))})
			de := requireCode(t, err, tc.code)
			assert.Contains(t, de.Reason, tc.want)
		})
	}
	assert.Equal(t, "s\n", content(t, root, "secret.txt"))
	assert.Equal(t, "o\n", content(t, root, "out.txt"))
	assert.DirExists(t, filepath.Join(root, "dir"))
}

func TestMoveNeedsTheFilesVersion(t *testing.T) {
	tr, root := newTree(t, Options{})
	put(t, root, "a.txt", "one\n")

	_, err := tr.Move(bg, MoveArgs{Path: "a.txt", To: "b.txt"})
	requireCode(t, err, "conflict.unread_overwrite")
	_, err = tr.Move(bg, MoveArgs{Path: "a.txt", To: "b.txt", Shown: Hash([]byte("zero\n"))})
	de := requireCode(t, err, "conflict.stale_read")
	assert.Contains(t, de.Reason, "then move it")
	assert.Equal(t, "one\n", content(t, root, "a.txt"))
	assert.NoFileExists(t, filepath.Join(root, "b.txt"))
}

// A move makes the destination's parents and keeps the file's content and
// its mode.
func TestMoveKeepsTheMode(t *testing.T) {
	tr, root := newTree(t, Options{})
	require.NoError(t, os.Chmod(put(t, root, "run.sh", "echo hi\n"), 0o755))
	h := Hash([]byte("echo hi\n"))
	r, err := tr.Move(bg, MoveArgs{Path: "run.sh", To: "bin/tools/run.sh", Shown: h})
	require.NoError(t, err)
	assert.Equal(t, []PatchFile{{Op: "R", Path: "bin/tools/run.sh", From: "run.sh", Before: h, After: h}}, r.Files)
	assert.NoFileExists(t, filepath.Join(root, "run.sh"))
	assert.Equal(t, "echo hi\n", content(t, root, "bin/tools/run.sh"))
	fi, err := os.Stat(filepath.Join(root, "bin/tools/run.sh"))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o755), fi.Mode().Perm())
}

func TestMoveRefusals(t *testing.T) {
	tr, root := newTree(t, Options{})
	put(t, root, "a.txt", "a\n")
	put(t, root, "b.txt", "b\n")
	require.NoError(t, os.MkdirAll(filepath.Join(root, "dir"), 0o755))
	h := Hash([]byte("a\n"))
	for name, tc := range map[string]struct{ path, to, code, want string }{
		"no to":          {"a.txt", "", "req.invalid.params", "to is required"},
		"onto a file":    {"a.txt", "b.txt", CodeExists, "something is at b.txt already"},
		"onto a dir":     {"a.txt", "dir", CodeExists, "something is at dir already"},
		"onto itself":    {"a.txt", "./a.txt", "req.invalid.params", "the same file"},
		"a directory":    {"dir", "dir2", "req.invalid.params", "a directory is not deleted or moved by this operation"},
		"missing":        {"nope.txt", "c.txt", "not_found.file", "no file at nope.txt"},
		"to outside":     {"a.txt", "../c.txt", "req.invalid.path", "outside"},
		"to protected":   {"a.txt", ".github/workflows/ci.yml", "auth.forbidden.protected_path", ".github/workflows"},
		"to hidden":      {"a.txt", "keys/id_rsa", "auth.forbidden.deny_read", "deny_read"},
		"parent is file": {"a.txt", "b.txt/c.txt", "req.invalid.path", "a parent of b.txt/c.txt is a file"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := tr.Move(bg, MoveArgs{Path: tc.path, To: tc.to, Shown: h})
			de := requireCode(t, err, tc.code)
			assert.Contains(t, de.Reason, tc.want)
		})
	}
	assert.Equal(t, "a\n", content(t, root, "a.txt"))
	assert.Equal(t, "b\n", content(t, root, "b.txt"))
	assert.NoDirExists(t, filepath.Join(root, ".github"))
	assert.NoDirExists(t, filepath.Join(root, "keys"))
}
