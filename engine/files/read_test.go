package files

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func lines(n int, f func(i int) string) string {
	var b strings.Builder
	for i := 1; i <= n; i++ {
		b.WriteString(f(i))
		b.WriteByte('\n')
	}
	return b.String()
}

func TestReadNumbersLinesAndHashesTheWholeFile(t *testing.T) {
	tr, root := newTree(t, Options{})
	body := "alpha\nbeta\r\ngamma"
	put(t, root, "a.txt", body)
	r, err := tr.Read(bg, ReadArgs{Path: "a.txt"})
	require.NoError(t, err)
	assert.Equal(t, "a.txt", r.Path)
	assert.Equal(t, "1: alpha\n2: beta\n3: gamma\n", r.Text)
	assert.Equal(t, Hash([]byte(body)), r.Hash)
	assert.Equal(t, 3, r.Lines)
	assert.Equal(t, 1, r.From)
	assert.Equal(t, 3, r.To)
	assert.Equal(t, 0, r.Next)
	assert.True(t, strings.HasPrefix(r.Hash, "sha256:"))
	assert.Len(t, r.Hash, len("sha256:")+64)
}

func TestReadOffsetAndLimitWithTheNotice(t *testing.T) {
	tr, root := newTree(t, Options{})
	put(t, root, "n.txt", lines(10, func(i int) string { return fmt.Sprintf("line %d", i) }))
	r, err := tr.Read(bg, ReadArgs{Path: "n.txt", Offset: 3, Limit: 4})
	require.NoError(t, err)
	assert.Equal(t, 3, r.From)
	assert.Equal(t, 6, r.To)
	assert.Equal(t, 7, r.Next)
	assert.Equal(t, 10, r.Lines)
	assert.True(t, strings.HasPrefix(r.Text, "3: line 3\n4: line 4\n5: line 5\n6: line 6\n"), r.Text)
	assert.Contains(t, r.Text, "offset=7")
	assert.Contains(t, r.Text, "of 10")
	// The hash is still the whole file's.
	assert.Equal(t, Hash([]byte(content(t, root, "n.txt"))), r.Hash)

	r, err = tr.Read(bg, ReadArgs{Path: "n.txt", Offset: 8})
	require.NoError(t, err)
	assert.Equal(t, 0, r.Next)
	assert.NotContains(t, r.Text, "offset=")

	_, err = tr.Read(bg, ReadArgs{Path: "n.txt", Offset: 11})
	de := requireCode(t, err, "req.invalid.params")
	assert.Contains(t, de.Reason, "10 lines")
}

func TestReadDefaultLimitIs2000Lines(t *testing.T) {
	tr, root := newTree(t, Options{})
	put(t, root, "big.txt", lines(2500, func(i int) string { return "x" }))
	r, err := tr.Read(bg, ReadArgs{Path: "big.txt"})
	require.NoError(t, err)
	assert.Equal(t, 2000, r.To)
	assert.Equal(t, 2001, r.Next)
	assert.Contains(t, r.Text, "offset=2001")
}

func TestReadCapsAt50KiB(t *testing.T) {
	tr, root := newTree(t, Options{})
	long := strings.Repeat("y", 1000)
	put(t, root, "wide.txt", lines(200, func(int) string { return long }))
	r, err := tr.Read(bg, ReadArgs{Path: "wide.txt"})
	require.NoError(t, err)
	assert.LessOrEqual(t, len(r.Text), 50*1024)
	assert.Less(t, r.To, 200)
	assert.Equal(t, r.To+1, r.Next)
	assert.Contains(t, r.Text, fmt.Sprintf("offset=%d", r.Next))
	// The last shown line is whole.
	assert.Contains(t, r.Text, fmt.Sprintf("%d: %s\n", r.To, long))
}

func TestReadCutsALongLine(t *testing.T) {
	tr, root := newTree(t, Options{})
	put(t, root, "min.js", strings.Repeat("é", 2500)+"\nnext\n")
	r, err := tr.Read(bg, ReadArgs{Path: "min.js"})
	require.NoError(t, err)
	first := strings.SplitN(r.Text, "\n", 2)[0]
	assert.Equal(t, "1: "+strings.Repeat("é", 2000)+" … [line cut at 2000 characters]", first)
	assert.Contains(t, r.Text, "2: next")
}

func TestReadRefusesBinaryAndTooLarge(t *testing.T) {
	tr, root := newTree(t, Options{})
	put(t, root, "bin.dat", "abc\x00def")
	_, err := tr.Read(bg, ReadArgs{Path: "bin.dat"})
	de := requireCode(t, err, "req.invalid.binary_file")
	assert.Contains(t, de.Reason, "shell")

	f, err := os.Create(filepath.Join(root, "huge.log"))
	require.NoError(t, err)
	require.NoError(t, f.Truncate(21<<20))
	require.NoError(t, f.Close())
	_, err = tr.Read(bg, ReadArgs{Path: "huge.log"})
	de = requireCode(t, err, "req.invalid.file_too_large")
	assert.Contains(t, de.Reason, "shell")
}

var pngBytes = []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01")

func TestReadAnImage(t *testing.T) {
	tr, root := newTree(t, Options{Images: true})
	put(t, root, "logo.png", string(pngBytes))
	r, err := tr.Read(bg, ReadArgs{Path: "logo.png"})
	require.NoError(t, err)
	require.NotNil(t, r.Image)
	assert.Equal(t, "image/png", r.Image.Mime)
	assert.Equal(t, pngBytes, r.Image.Data)
	assert.Equal(t, Hash(pngBytes), r.Hash)

	for name, b := range map[string]string{"a.jpg": "\xff\xd8\xff\xe0\x00\x10JFIF", "a.gif": "GIF89a\x01\x00", "a.webp": "RIFF\x10\x00\x00\x00WEBPVP8 "} {
		put(t, root, name, b)
		r, err := tr.Read(bg, ReadArgs{Path: name})
		require.NoError(t, err, name)
		require.NotNil(t, r.Image, name)
	}

	blind, root2 := newTree(t, Options{})
	put(t, root2, "logo.png", string(pngBytes))
	_, err = blind.Read(bg, ReadArgs{Path: "logo.png"})
	de := requireCode(t, err, "req.invalid.image")
	assert.Contains(t, de.Reason, "cannot see images")
}

func TestReadADirectory(t *testing.T) {
	tr, root := newTree(t, Options{})
	put(t, root, "pkg/a.go", "12345")
	put(t, root, "pkg/sub/b.go", "x")
	put(t, root, "pkg/.env", "SECRET=1")
	r, err := tr.Read(bg, ReadArgs{Path: "pkg"})
	require.NoError(t, err)
	assert.True(t, r.Dir)
	assert.Empty(t, r.Hash)
	assert.Contains(t, r.Text, "a.go")
	assert.Contains(t, r.Text, "5")
	assert.Contains(t, r.Text, "sub/")
	assert.NotContains(t, r.Text, ".env", "deny_read entries are omitted")
}

func TestReadAnEmptyFile(t *testing.T) {
	tr, root := newTree(t, Options{})
	put(t, root, "empty.txt", "")
	r, err := tr.Read(bg, ReadArgs{Path: "empty.txt"})
	require.NoError(t, err)
	assert.Contains(t, r.Text, "the file is empty")
	assert.Equal(t, Hash(nil), r.Hash)
	assert.Equal(t, 0, r.Lines)
}

func TestReadAMissingFileNamesTheNearestPaths(t *testing.T) {
	tr, root := newTree(t, Options{})
	put(t, root, "internal/server/handler.go", "x")
	put(t, root, "internal/server/handlers_test.go", "x")
	put(t, root, "cmd/main.go", "x")
	put(t, root, "docs/readme.md", "x")
	put(t, root, "keys/handler.pem", "x")
	_, err := tr.Read(bg, ReadArgs{Path: "internal/handler.go"})
	de := requireCode(t, err, "not_found.file")
	assert.Contains(t, de.Reason, "internal/server/handler.go")
	assert.NotContains(t, de.Reason, "handler.pem", "a deny_read path is never suggested")
	require.NotEmpty(t, de.Details)
	assert.LessOrEqual(t, len(de.Details), 3)
	assert.Equal(t, "internal/server/handler.go", de.Details[0].Value)
}

func TestReadUsesTheFileListForNearestPaths(t *testing.T) {
	root := tempRoot(t)
	put(t, root, "listed.go", "x")
	put(t, root, "ignored/listed.go", "x")
	tr, err := Open(Options{Root: root, Files: func(ctx context.Context) ([]string, error) {
		return []string{"listed.go"}, nil
	}})
	require.NoError(t, err)
	_, err = tr.Read(bg, ReadArgs{Path: "listd.go"})
	de := requireCode(t, err, "not_found.file")
	assert.Contains(t, de.Reason, "listed.go")
	assert.NotContains(t, de.Reason, "ignored/")
}
