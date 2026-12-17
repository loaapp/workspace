package files

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/loaapp/workspace/engine/fault"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestListDepthAndSizes(t *testing.T) {
	tr, root := newTree(t, Options{})
	put(t, root, "README.md", "hello")
	put(t, root, "cmd/app/main.go", "package main\n")
	put(t, root, "cmd/app/deep/x.go", "x")
	put(t, root, "pkg/a.go", "123")
	put(t, root, ".git/config", "[core]")
	put(t, root, "keys/k.pem", "secret")
	l, err := tr.List(bg, ListArgs{})
	require.NoError(t, err)
	var paths []string
	for _, e := range l.Entries {
		paths = append(paths, e.Path)
	}
	assert.Equal(t, []string{"README.md", "cmd", "cmd/app", "pkg", "pkg/a.go"}, paths, "a directory holding only a deny_read file is not listed")
	assert.False(t, l.Truncated)
	for _, e := range l.Entries {
		if e.Path == "README.md" {
			assert.Equal(t, int64(5), e.Size)
		}
		if e.Path == "cmd" {
			assert.True(t, e.Dir)
		}
	}
	assert.NotContains(t, l.Text, ".git")
	assert.NotContains(t, l.Text, "k.pem")
	assert.Contains(t, l.Text, "cmd/")
	assert.Contains(t, l.Text, "README.md")

	l, err = tr.List(bg, ListArgs{Path: "cmd", Depth: 3})
	require.NoError(t, err)
	paths = nil
	for _, e := range l.Entries {
		paths = append(paths, e.Path)
	}
	assert.Equal(t, []string{"cmd/app", "cmd/app/deep", "cmd/app/deep/x.go", "cmd/app/main.go"}, paths)
}

func TestListUsesTheFileListAndCaps(t *testing.T) {
	root := tempRoot(t)
	var listed []string
	for i := 0; i < 600; i++ {
		p := fmt.Sprintf("f%03d.txt", i)
		put(t, root, p, "x")
		listed = append(listed, p)
	}
	put(t, root, "ignored/x.txt", "x")
	tr, err := Open(Options{Root: root, Files: func(context.Context) ([]string, error) { return listed, nil }})
	require.NoError(t, err)
	l, err := tr.List(bg, ListArgs{})
	require.NoError(t, err)
	assert.True(t, l.Truncated)
	assert.Len(t, l.Entries, 500)
	assert.NotContains(t, l.Text, "ignored")
	assert.Contains(t, l.Text, "narrow")
}

func TestGlob(t *testing.T) {
	tr, root := newTree(t, Options{})
	for i, p := range []string{"a.go", "pkg/b.go", "pkg/sub/c.go", "web/x.ts", "web/y.tsx", "web/z.js", ".git/d.go", "keys/e.pem"} {
		put(t, root, p, "x")
		at(t, root, p, int64(i))
	}
	g, err := tr.Glob(bg, GlobArgs{Pattern: "*.go"})
	require.NoError(t, err)
	assert.Equal(t, []string{"pkg/sub/c.go", "pkg/b.go", "a.go"}, g.Paths, "any depth, newest first")
	assert.Equal(t, 3, g.Total)

	g, err = tr.Glob(bg, GlobArgs{Pattern: "pkg/**/*.go"})
	require.NoError(t, err)
	assert.Equal(t, []string{"pkg/sub/c.go", "pkg/b.go"}, g.Paths)

	g, err = tr.Glob(bg, GlobArgs{Pattern: "**/*.{ts,tsx}"})
	require.NoError(t, err)
	assert.Equal(t, []string{"web/y.tsx", "web/x.ts"}, g.Paths)

	g, err = tr.Glob(bg, GlobArgs{Pattern: "*.go", Path: "pkg"})
	require.NoError(t, err)
	assert.Equal(t, []string{"pkg/sub/c.go", "pkg/b.go"}, g.Paths)

	g, err = tr.Glob(bg, GlobArgs{Pattern: "*.pem"})
	require.NoError(t, err)
	assert.Empty(t, g.Paths, "deny_read is hidden")

	g, err = tr.Glob(bg, GlobArgs{Pattern: "web/[xy].ts?"})
	require.NoError(t, err)
	assert.Equal(t, []string{"web/y.tsx"}, g.Paths)
}

func TestGlobTiesByPathAndCaps(t *testing.T) {
	tr, root := newTree(t, Options{})
	for i := 0; i < 120; i++ {
		p := fmt.Sprintf("d/f%03d.txt", i)
		put(t, root, p, "x")
		at(t, root, p, 5)
	}
	g, err := tr.Glob(bg, GlobArgs{Pattern: "**/*.txt"})
	require.NoError(t, err)
	assert.Len(t, g.Paths, 100)
	assert.Equal(t, 120, g.Total)
	assert.True(t, g.Truncated)
	assert.Equal(t, "d/f000.txt", g.Paths[0])
	assert.Contains(t, g.Text, "20 more")

	g, err = tr.Glob(bg, GlobArgs{Pattern: "*.txt", Limit: 1000})
	require.NoError(t, err)
	assert.Len(t, g.Paths, 120)
	assert.False(t, g.Truncated)

	_, err = tr.Glob(bg, GlobArgs{Pattern: ""})
	requireCode(t, err, "req.invalid.params")
}

func grepTree(t *testing.T) *Tree {
	tr, root := newTree(t, Options{})
	put(t, root, "a.go", "package a\n// TODO one\n// TODO two\n")
	put(t, root, "b/b.go", "package b\n// TODO three\n")
	put(t, root, "b/c.ts", "// TODO ts\n")
	put(t, root, "bin.dat", "TODO\x00binary")
	put(t, root, ".git/HEAD", "TODO ref")
	put(t, root, ".env", "TODO=secret")
	put(t, root, "keys/x.pem", "TODO pem")
	return tr
}

func TestGrepFilesMode(t *testing.T) {
	tr := grepTree(t)
	g, err := tr.Grep(bg, GrepArgs{Pattern: "TODO"})
	require.NoError(t, err)
	require.Len(t, g.Items, 3)
	assert.Equal(t, GrepItem{Path: "a.go", Count: 2}, g.Items[0])
	assert.Equal(t, "b/b.go", g.Items[1].Path)
	assert.Equal(t, "b/c.ts", g.Items[2].Path)
	assert.Equal(t, 3, g.Total)
	for _, hidden := range []string{".git", ".env", "x.pem", "bin.dat"} {
		assert.NotContains(t, g.Text, hidden)
	}
}

func TestGrepContentAndCountModes(t *testing.T) {
	tr := grepTree(t)
	g, err := tr.Grep(bg, GrepArgs{Pattern: `TODO (one|three)`, Mode: "content"})
	require.NoError(t, err)
	assert.Equal(t, []GrepItem{{Path: "a.go", Line: 2, Text: "// TODO one"}, {Path: "b/b.go", Line: 2, Text: "// TODO three"}}, g.Items)
	assert.Contains(t, g.Text, "a.go:2: // TODO one")

	g, err = tr.Grep(bg, GrepArgs{Pattern: "TODO", Mode: "count"})
	require.NoError(t, err)
	assert.Equal(t, []GrepItem{{Path: "a.go", Count: 2}, {Path: "b/b.go", Count: 1}, {Path: "b/c.ts", Count: 1}}, g.Items)
	assert.Contains(t, g.Text, "4 matches")

	_, err = tr.Grep(bg, GrepArgs{Pattern: "TODO", Mode: "lines"})
	requireCode(t, err, "req.invalid.params")
}

func TestGrepIncludeAndPath(t *testing.T) {
	tr := grepTree(t)
	g, err := tr.Grep(bg, GrepArgs{Pattern: "TODO", Include: "*.go"})
	require.NoError(t, err)
	assert.Len(t, g.Items, 2)
	g, err = tr.Grep(bg, GrepArgs{Pattern: "TODO", Include: "**/*.{ts,js}"})
	require.NoError(t, err)
	require.Len(t, g.Items, 1)
	assert.Equal(t, "b/c.ts", g.Items[0].Path)
	g, err = tr.Grep(bg, GrepArgs{Pattern: "TODO", Path: "b"})
	require.NoError(t, err)
	assert.Len(t, g.Items, 2)
}

func TestGrepPaging(t *testing.T) {
	tr, root := newTree(t, Options{})
	put(t, root, "many.txt", lines(250, func(i int) string { return fmt.Sprintf("hit %d", i) }))
	g, err := tr.Grep(bg, GrepArgs{Pattern: "hit", Mode: "content"})
	require.NoError(t, err)
	assert.Len(t, g.Items, 100)
	assert.Equal(t, 250, g.Total)
	assert.True(t, g.Truncated)
	assert.Equal(t, 100, g.Next)
	assert.Contains(t, g.Text, "offset=100")
	g, err = tr.Grep(bg, GrepArgs{Pattern: "hit", Mode: "content", Offset: 200, Limit: 100})
	require.NoError(t, err)
	assert.Len(t, g.Items, 50)
	assert.Equal(t, 201, g.Items[0].Line)
	assert.Equal(t, 0, g.Next)
	assert.False(t, g.Truncated)
}

func TestGrepCutsALongLine(t *testing.T) {
	tr, root := newTree(t, Options{})
	put(t, root, "w.txt", "match"+strings.Repeat("z", 5000)+"\n")
	g, err := tr.Grep(bg, GrepArgs{Pattern: "match", Mode: "content"})
	require.NoError(t, err)
	require.Len(t, g.Items, 1)
	assert.LessOrEqual(t, len(g.Items[0].Text), 2048+64)
	assert.Contains(t, g.Items[0].Text, "line cut")
}

func TestGrepABadPattern(t *testing.T) {
	tr := grepTree(t)
	_, err := tr.Grep(bg, GrepArgs{Pattern: `(?<=x)y`})
	de := requireCode(t, err, "req.invalid.pattern")
	assert.Contains(t, de.Reason, "RE2")
	assert.Contains(t, de.Reason, "error parsing regexp", "the engine's message is carried")
	_, err = tr.Grep(bg, GrepArgs{Pattern: ""})
	requireCode(t, err, "req.invalid.params")
}

func TestGrepNoMatch(t *testing.T) {
	tr := grepTree(t)
	g, err := tr.Grep(bg, GrepArgs{Pattern: "nothing-here"})
	require.NoError(t, err)
	assert.Empty(t, g.Items)
	assert.Contains(t, g.Text, "no matches")
}

func TestFilesListErrorIsReported(t *testing.T) {
	root := tempRoot(t)
	tr, err := Open(Options{Root: root, Files: func(context.Context) ([]string, error) { return nil, fmt.Errorf("git ls-files failed") }})
	require.NoError(t, err)
	_, err = tr.Glob(bg, GlobArgs{Pattern: "*"})
	require.Error(t, err)
	assert.NotNil(t, domainErr(err))
}

func domainErr(err error) any {
	if de := fault.As(err); de != nil {
		return de
	}
	return nil
}
