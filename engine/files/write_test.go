package files

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWriteCreatesWithParents(t *testing.T) {
	tr, root := newTree(t, Options{})
	w, err := tr.Write(bg, WriteArgs{Path: "a/b/c.go", Content: "package c\n\nfunc F() {}\n"})
	require.NoError(t, err)
	assert.True(t, w.Created)
	assert.Equal(t, "a/b/c.go", w.Path)
	assert.Empty(t, w.Before)
	assert.Equal(t, Hash([]byte("package c\n\nfunc F() {}\n")), w.After)
	assert.Equal(t, 23, w.Bytes)
	assert.Equal(t, 3, w.Lines)
	assert.Contains(t, w.Text, "a/b/c.go")
	assert.Contains(t, w.Text, "23 bytes")
	assert.Contains(t, w.Text, "3 lines")
	assert.True(t, strings.HasPrefix(w.Diff, "--- /dev/null\n+++ b/a/b/c.go\n"), w.Diff)
	assert.Equal(t, "package c\n\nfunc F() {}\n", content(t, root, "a/b/c.go"))
	fi, err := os.Stat(filepath.Join(root, "a/b/c.go"))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o644), fi.Mode().Perm())
	di, err := os.Stat(filepath.Join(root, "a/b"))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o755), di.Mode().Perm()&0o755)
}

func TestWriteOverwriteNeedsTheShownHash(t *testing.T) {
	tr, root := newTree(t, Options{})
	abs := put(t, root, "x.sh", "echo 1\n")
	require.NoError(t, os.Chmod(abs, 0o755))

	_, err := tr.Write(bg, WriteArgs{Path: "x.sh", Content: "echo 2\n"})
	de := requireCode(t, err, "conflict.unread_overwrite")
	assert.Contains(t, de.Reason, "read it first")
	assert.False(t, de.Retryable)

	_, err = tr.Write(bg, WriteArgs{Path: "x.sh", Content: "echo 2\n", Shown: Hash([]byte("echo 0\n"))})
	de = requireCode(t, err, "conflict.stale_read")
	assert.Contains(t, de.Reason, "read it again")
	assert.Equal(t, "echo 1\n", content(t, root, "x.sh"))

	r, err := tr.Read(bg, ReadArgs{Path: "x.sh"})
	require.NoError(t, err)
	w, err := tr.Write(bg, WriteArgs{Path: "x.sh", Content: "echo 2\r\n", Shown: r.Hash})
	require.NoError(t, err)
	assert.False(t, w.Created)
	assert.Equal(t, r.Hash, w.Before)
	assert.Equal(t, "echo 2\r\n", content(t, root, "x.sh"), "line endings as given")
	fi, err := os.Stat(abs)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o755), fi.Mode().Perm(), "the mode is kept")
	assert.Contains(t, w.Diff, "-echo 1")
	assert.Contains(t, w.Diff, "+echo 2")

	// No temp files are left behind.
	entries, err := os.ReadDir(root)
	require.NoError(t, err)
	assert.Len(t, entries, 1)
}

func TestWriteRefusesPlaceholders(t *testing.T) {
	tr, _ := newTree(t, Options{})
	for _, line := range []string{
		"...", "  …", "// ...", "# ...", "/* ... */", "// rest unchanged",
		"# rest of the file unchanged", "    // ... existing code ...", "// Rest Of The Code Unchanged",
		"<!-- ... -->",
	} {
		_, err := tr.Write(bg, WriteArgs{Path: "p.txt", Content: "first\n" + line + "\nlast\n"})
		de := requireCode(t, err, "req.invalid.placeholder")
		assert.Contains(t, de.Reason, "line 2", line)
	}
	// Ordinary content with ellipses or "rest" is fine.
	for _, ok := range []string{"fmt.Println(\"...\")", "// the rest of the code handles retries", "x := y // ... and so on we go here", "args..."} {
		_, err := tr.Write(bg, WriteArgs{Path: "ok.txt", Content: ok + "\n", Shown: currentHash(t, tr, "ok.txt")})
		require.NoError(t, err, ok)
	}
}

func currentHash(t *testing.T, tr *Tree, p string) string {
	t.Helper()
	r, err := tr.Read(bg, ReadArgs{Path: p})
	if err != nil {
		return ""
	}
	return r.Hash
}

func TestWriteRefusesADirectory(t *testing.T) {
	tr, root := newTree(t, Options{})
	require.NoError(t, os.MkdirAll(filepath.Join(root, "d"), 0o755))
	_, err := tr.Write(bg, WriteArgs{Path: "d", Content: "x"})
	requireCode(t, err, "req.invalid.params")
}

func TestWriteQuota(t *testing.T) {
	tr, root := newTree(t, Options{Quota: 100})
	put(t, root, "a.txt", strings.Repeat("a", 60))
	_, err := tr.Write(bg, WriteArgs{Path: "b.txt", Content: strings.Repeat("b", 50)})
	de := requireCode(t, err, "conflict.quota")
	assert.False(t, de.Retryable)
	_, err = os.Stat(filepath.Join(root, "b.txt"))
	assert.True(t, os.IsNotExist(err))
	_, err = tr.Write(bg, WriteArgs{Path: "b.txt", Content: strings.Repeat("b", 40)})
	require.NoError(t, err)
	// An overwrite counts the bytes it replaces.
	_, err = tr.Write(bg, WriteArgs{Path: "a.txt", Content: strings.Repeat("a", 59), Shown: Hash([]byte(strings.Repeat("a", 60)))})
	require.NoError(t, err)
}

func TestHashAndLanguageOf(t *testing.T) {
	assert.Equal(t, "sha256:e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855", Hash(nil))
	for p, lang := range map[string]string{
		"a.go": "go", "x/y.py": "python", "a.ts": "typescript", "a.tsx": "typescript", "a.js": "javascript",
		"a.mjs": "javascript", "a.rs": "rust", "a.rb": "ruby", "A.java": "java", "a.sh": "shell", "a.bash": "shell",
		"README": "", "a.unknownext": "", "A.GO": "go",
	} {
		assert.Equal(t, lang, LanguageOf(p), p)
	}
}
