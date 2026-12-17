package files

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/engine/fault"
)

// A list pages: the entries from an offset, at most a limit, with the
// total, the offset of the next page, and how many paths the ignore rules
// left out under the listed directory.
func TestListPagesAndCountsWhatIsIgnored(t *testing.T) {
	tr, root := newTree(t, Options{Ignored: func(context.Context) ([]string, error) {
		return []string{"node_modules/", "src/debug.log", "other/cache/", ".env.local"}, nil
	}})
	for i := range 7 {
		put(t, root, fmt.Sprintf("src/f%d.go", i), "x")
	}
	ctx := context.Background()
	all, err := tr.List(ctx, ListArgs{})
	require.NoError(t, err)
	assert.Equal(t, 8, all.Total, "the directory and its seven files")
	assert.Len(t, all.Entries, 8)
	assert.Zero(t, all.Next)
	assert.False(t, all.Truncated)
	assert.Equal(t, 3, all.Ignored, "a directory ignored whole counts once, and a hidden path is not told of even as a count")

	first, err := tr.List(ctx, ListArgs{Limit: 3})
	require.NoError(t, err)
	assert.Len(t, first.Entries, 3)
	assert.True(t, first.Truncated)
	assert.Equal(t, 3, first.Next)
	assert.Equal(t, 8, first.Total)
	rest, err := tr.List(ctx, ListArgs{Limit: 3, Offset: 6})
	require.NoError(t, err)
	assert.Len(t, rest.Entries, 2)
	assert.Zero(t, rest.Next, "the last page")
	var paths []string
	for _, r := range []ListResult{first, rest} {
		for _, e := range r.Entries {
			paths = append(paths, e.Path)
		}
	}
	assert.Equal(t, []string{"src", "src/f0.go", "src/f1.go", "src/f5.go", "src/f6.go"}, paths, "pages are cuts of one order")
	past, err := tr.List(ctx, ListArgs{Offset: 99})
	require.NoError(t, err)
	assert.Empty(t, past.Entries)

	under, err := tr.List(ctx, ListArgs{Path: "src"})
	require.NoError(t, err)
	assert.Equal(t, 1, under.Ignored, "only what is ignored under the directory listed")
	_, err = tr.List(ctx, ListArgs{Offset: -1})
	assert.True(t, fault.HasCode(err, "req.invalid"), "%v", err)
}

// A glob pages in its order, newest first then by path.
func TestGlobPages(t *testing.T) {
	tr, root := newTree(t, Options{})
	for i := range 5 {
		put(t, root, fmt.Sprintf("f%d.go", i), "x")
		at(t, root, fmt.Sprintf("f%d.go", i), int64(i))
	}
	ctx := context.Background()
	first, err := tr.Glob(ctx, GlobArgs{Pattern: "*.go", Limit: 2})
	require.NoError(t, err)
	assert.Equal(t, []string{"f4.go", "f3.go"}, first.Paths)
	assert.Equal(t, 2, first.Next)
	assert.Equal(t, 5, first.Total)
	last, err := tr.Glob(ctx, GlobArgs{Pattern: "*.go", Limit: 2, Offset: 4})
	require.NoError(t, err)
	assert.Equal(t, []string{"f0.go"}, last.Paths)
	assert.Zero(t, last.Next)
	assert.False(t, last.Truncated)
	_, err = tr.Glob(ctx, GlobArgs{Pattern: "*.go", Offset: -1})
	assert.True(t, fault.HasCode(err, "req.invalid"), "%v", err)
}

// A search says how many lines matched and in how many files, whatever the
// mode and the page, and how many files it could not search. A content
// search that matches more than its cap answers the files with their
// counts, not lines nobody would read.
func TestGrepCountsAndCapsContent(t *testing.T) {
	tr, root := newTree(t, Options{})
	put(t, root, "a.txt", strings.Repeat("needle\n", 6))
	put(t, root, "b.txt", "needle\nhay\n")
	put(t, root, "blob.bin", "needle\x00needle")
	ctx := context.Background()
	for _, mode := range []string{GrepFiles, GrepCount, GrepContent} {
		r, err := tr.Grep(ctx, GrepArgs{Pattern: "needle", Mode: mode, Limit: 1})
		require.NoError(t, err)
		assert.Equal(t, 7, r.Matches, mode)
		assert.Equal(t, 2, r.Files, mode)
		assert.Equal(t, 1, r.Skipped, "%s: the file that is not text", mode)
		assert.False(t, r.ByFile)
	}
	capped, err := tr.Grep(ctx, GrepArgs{Pattern: "needle", Mode: GrepContent, ContentCap: 5})
	require.NoError(t, err)
	assert.True(t, capped.ByFile)
	assert.Equal(t, []GrepItem{{Path: "a.txt", Count: 6}, {Path: "b.txt", Count: 1}}, capped.Items, "by count, then by path")
	assert.Equal(t, 7, capped.Matches)
	assert.Contains(t, capped.Text, "narrow")
	under, err := tr.Grep(ctx, GrepArgs{Pattern: "needle", Mode: GrepContent, ContentCap: 7})
	require.NoError(t, err)
	assert.False(t, under.ByFile, "at the cap, the lines are shown")
	assert.Len(t, under.Items, 7)
	assert.Equal(t, 1, under.Items[0].Line)
}

// An outline pages over its definitions across files, and says of each
// file on the page how its definitions were found.
func TestOutlinePagesAndSaysHowEachFileWasRead(t *testing.T) {
	tr, root := newTree(t, Options{})
	put(t, root, "a.go", "package a\n\nfunc A1() {}\n\nfunc A2() {}\n")
	put(t, root, "b.py", "def b1():\n    pass\n\ndef b2():\n    pass\n")
	put(t, root, "c.go", "package c\n\nfunc broken( {\n")
	ctx := context.Background()
	all, err := tr.Outline(ctx, OutlineArgs{})
	require.NoError(t, err)
	require.GreaterOrEqual(t, all.Total, 4)
	assert.Zero(t, all.Next)
	how := map[string]string{}
	for _, s := range all.Sources {
		how[s.Path] = s.How
	}
	assert.Equal(t, OutlineParsed, how["a.go"])
	assert.Equal(t, OutlineScanned, how["b.py"])
	if h, ok := how["c.go"]; ok {
		assert.Equal(t, OutlineLines, h, "Go that does not parse is read by its lines, and says so")
	}

	first, err := tr.Outline(ctx, OutlineArgs{Limit: 3})
	require.NoError(t, err)
	require.Len(t, first.Entries, 3)
	assert.True(t, first.Truncated)
	assert.Equal(t, 3, first.Next)
	assert.Equal(t, all.Total, first.Total)
	next, err := tr.Outline(ctx, OutlineArgs{Limit: 3, Offset: 3})
	require.NoError(t, err)
	var names []string
	for _, e := range append(first.Entries, next.Entries...) {
		names = append(names, e.Name)
	}
	var want []string
	for _, e := range all.Entries {
		want = append(want, e.Name)
	}
	assert.Equal(t, want[:len(names)], names, "pages are cuts of one order")
	assert.Equal(t, "b.py", next.Entries[0].Path, "the page begins in the middle of a file")
	assert.Equal(t, "b.py", next.Sources[0].Path)
	_, err = tr.Outline(ctx, OutlineArgs{Offset: -1})
	assert.True(t, fault.HasCode(err, "req.invalid"), "%v", err)
}
