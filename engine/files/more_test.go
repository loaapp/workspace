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

func TestResolveAParentThatIsAFile(t *testing.T) {
	tr, root := newTree(t, Options{})
	put(t, root, "file.txt", "x")
	_, _, err := tr.Resolve("file.txt/child", true)
	de := requireCode(t, err, "req.invalid.path")
	assert.Contains(t, de.Reason, "is a file")
}

func TestGrepSkipsALinkOutOfTheRoot(t *testing.T) {
	tr, root := newTree(t, Options{})
	outside := tempRoot(t)
	put(t, outside, "secret.txt", "needle outside\n")
	put(t, root, "in.txt", "needle inside\n")
	require.NoError(t, os.Symlink(filepath.Join(outside, "secret.txt"), filepath.Join(root, "out.txt")))
	g, err := tr.Grep(bg, GrepArgs{Pattern: "needle", Mode: "content"})
	require.NoError(t, err)
	require.Len(t, g.Items, 1)
	assert.Equal(t, "in.txt", g.Items[0].Path)
}

func TestWriteThenReadAgreeOnTheHash(t *testing.T) {
	tr, _ := newTree(t, Options{})
	w, err := tr.Write(bg, WriteArgs{Path: "x/y.txt", Content: "a\nb\n"})
	require.NoError(t, err)
	r, err := tr.Read(bg, ReadArgs{Path: "x/y.txt"})
	require.NoError(t, err)
	assert.Equal(t, w.After, r.Hash)
	// The hash a write returns is enough to write again.
	_, err = tr.Write(bg, WriteArgs{Path: "x/y.txt", Content: "c\n", Shown: w.After})
	require.NoError(t, err)
}

func TestEditReplaceAllShowsEachRegion(t *testing.T) {
	tr, root := newTree(t, Options{})
	body := lines(40, func(i int) string {
		if i == 5 || i == 35 {
			return "TARGET"
		}
		return fmt.Sprintf("l%d", i)
	})
	put(t, root, "a.txt", body)
	e, err := tr.Edit(bg, EditArgs{Path: "a.txt", Old: "TARGET", New: "done", ReplaceAll: true, Shown: shown(t, tr, "a.txt")})
	require.NoError(t, err)
	assert.Equal(t, 2, e.Replaced)
	assert.Contains(t, e.Text, " 5: done\n")
	assert.Contains(t, e.Text, "35: done\n")
	assert.Contains(t, e.Text, "--\n")
	assert.NotContains(t, e.Text, "l20\n")
	assert.Equal(t, 2, strings.Count(e.Diff, "+done"))
}

func TestEditDeletion(t *testing.T) {
	tr, root := newTree(t, Options{})
	put(t, root, "a.txt", "keep\ndrop\nkeep2\n")
	e, err := tr.Edit(bg, EditArgs{Path: "a.txt", Old: "drop\n", New: "", Shown: shown(t, tr, "a.txt")})
	require.NoError(t, err)
	assert.Equal(t, "keep\nkeep2\n", content(t, root, "a.txt"))
	assert.Contains(t, e.Text, "2: keep2")
}

func TestOperationsRefuseACancelledContext(t *testing.T) {
	tr, root := newTree(t, Options{})
	put(t, root, "a.txt", "x\n")
	ctx, cancel := context.WithCancel(bg)
	cancel()
	_, err := tr.Read(ctx, ReadArgs{Path: "a.txt"})
	requireCode(t, err, "unavailable")
	_, err = tr.Write(ctx, WriteArgs{Path: "b.txt", Content: "x"})
	requireCode(t, err, "unavailable")
	_, err = tr.Grep(ctx, GrepArgs{Pattern: "x"})
	require.Error(t, err)
}

func TestGlobAndListUnderAMissingPath(t *testing.T) {
	tr, _ := newTree(t, Options{})
	_, err := tr.Glob(bg, GlobArgs{Pattern: "*", Path: "nope"})
	requireCode(t, err, "not_found.file")
	_, err = tr.List(bg, ListArgs{Path: "nope"})
	requireCode(t, err, "not_found.file")
}

func TestCompileGlob(t *testing.T) {
	cases := []struct {
		glob     string
		anyDepth bool
		yes, no  []string
	}{
		{"*.go", true, []string{"a.go", "x/y/a.go"}, []string{"a.goo", "a/go"}},
		{"src/**/*.ts", false, []string{"src/a.ts", "src/x/y/a.ts"}, []string{"lib/src/a.ts", "src/a.tsx"}},
		{"**", false, []string{"a", "a/b/c"}, nil},
		{"a/**", false, []string{"a/b", "a/b/c"}, []string{"b/a"}},
		{"*.{js,ts{,x}}", true, []string{"a.js", "a.ts", "a.tsx"}, []string{"a.jsx"}},
		{"[!a]b", false, []string{"cb"}, []string{"ab"}},
		{"file?.txt", false, []string{"file1.txt"}, []string{"file12.txt", "file/.txt"}},
		{`lit\*`, false, []string{"lit*"}, []string{"litx"}},
		{"un[closed", false, []string{"un[closed"}, nil},
	}
	for _, c := range cases {
		re, err := compileGlob(c.glob, false, c.anyDepth)
		require.NoError(t, err, c.glob)
		for _, y := range c.yes {
			assert.True(t, re.MatchString(y), "%s should match %s", c.glob, y)
		}
		for _, n := range c.no {
			assert.False(t, re.MatchString(n), "%s should not match %s", c.glob, n)
		}
	}
}
