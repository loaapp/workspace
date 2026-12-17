package files

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// shown reads p and returns the hash the read showed.
func shown(t *testing.T, tr *Tree, p string) string {
	t.Helper()
	r, err := tr.Read(bg, ReadArgs{Path: p})
	require.NoError(t, err)
	return r.Hash
}

func TestEditExact(t *testing.T) {
	tr, root := newTree(t, Options{})
	put(t, root, "a.txt", "one\ntwo\nthree\n")
	e, err := tr.Edit(bg, EditArgs{Path: "a.txt", Old: "two", New: "TWO", Shown: shown(t, tr, "a.txt")})
	require.NoError(t, err)
	assert.Equal(t, "one\nTWO\nthree\n", content(t, root, "a.txt"))
	assert.Equal(t, "exact", e.Tier)
	assert.Equal(t, 1, e.Replaced)
	assert.False(t, e.Drifted)
	assert.Equal(t, Hash([]byte("one\nTWO\nthree\n")), e.After)
	assert.Equal(t, Hash([]byte("one\ntwo\nthree\n")), e.Before)
	assert.Contains(t, e.Text, "2: TWO")
	assert.Contains(t, e.Diff, "-two\n+TWO\n")
}

func TestEditRefusesEmptyAndIdentical(t *testing.T) {
	tr, root := newTree(t, Options{})
	put(t, root, "a.txt", "x\n")
	h := shown(t, tr, "a.txt")
	_, err := tr.Edit(bg, EditArgs{Path: "a.txt", Old: "", New: "y", Shown: h})
	requireCode(t, err, "req.invalid.params")
	_, err = tr.Edit(bg, EditArgs{Path: "a.txt", Old: "x", New: "x", Shown: h})
	requireCode(t, err, "req.invalid.params")
}

func TestEditNeedsARead(t *testing.T) {
	tr, root := newTree(t, Options{})
	put(t, root, "a.txt", "x\n")
	_, err := tr.Edit(bg, EditArgs{Path: "a.txt", Old: "x", New: "y"})
	requireCode(t, err, "conflict.unread_overwrite")
	assert.Equal(t, "x\n", content(t, root, "a.txt"))
}

func TestEditDriftGoesThroughWithANote(t *testing.T) {
	tr, root := newTree(t, Options{})
	put(t, root, "a.txt", "alpha\nbeta\n")
	h := shown(t, tr, "a.txt")
	put(t, root, "a.txt", "alpha\nbeta\ngamma\n")
	e, err := tr.Edit(bg, EditArgs{Path: "a.txt", Old: "beta", New: "BETA", Shown: h})
	require.NoError(t, err)
	assert.True(t, e.Drifted)
	assert.Contains(t, e.Text, "other changes since")
	assert.Equal(t, "alpha\nBETA\ngamma\n", content(t, root, "a.txt"))
}

func TestEditTrailingWhitespaceTier(t *testing.T) {
	tr, root := newTree(t, Options{})
	put(t, root, "a.py", "def f():  \n    return 1\t\nx = 2\n")
	e, err := tr.Edit(bg, EditArgs{Path: "a.py", Old: "def f():\n    return 1\n", New: "def f():\n    return 2\n", Shown: shown(t, tr, "a.py")})
	require.NoError(t, err)
	assert.Equal(t, "trailing_whitespace", e.Tier)
	assert.Equal(t, "def f():\n    return 2\nx = 2\n", content(t, root, "a.py"))
}

func TestEditNormalizedTier(t *testing.T) {
	tr, root := newTree(t, Options{})
	put(t, root, "a.md", "He said “don’t” — twice. Done.\n")
	e, err := tr.Edit(bg, EditArgs{Path: "a.md", Old: "He said \"don't\" - twice. Done.", New: "He said no.", Shown: shown(t, tr, "a.md")})
	require.NoError(t, err)
	assert.Equal(t, "normalized", e.Tier)
	assert.Equal(t, "He said no.\n", content(t, root, "a.md"))
}

func TestEditUniquenessPerTier(t *testing.T) {
	tr, root := newTree(t, Options{})
	// The exact tier misses; the trailing-whitespace tier matches twice: ambiguous, not the next tier.
	put(t, root, "a.txt", "x  \ny\nx \ny\n")
	_, err := tr.Edit(bg, EditArgs{Path: "a.txt", Old: "x\ny", New: "z", Shown: shown(t, tr, "a.txt")})
	de := requireCode(t, err, "conflict.edit_ambiguous")
	assert.Contains(t, de.Reason, "1, 3")
	assert.Equal(t, "x  \ny\nx \ny\n", content(t, root, "a.txt"))
}

func TestEditAmbiguousNamesLinesAndRemedies(t *testing.T) {
	tr, root := newTree(t, Options{})
	put(t, root, "a.go", "a := 1\nb := 2\na := 1\nc := 3\na := 1\n")
	h := shown(t, tr, "a.go")
	_, err := tr.Edit(bg, EditArgs{Path: "a.go", Old: "a := 1", New: "a := 9", Shown: h})
	de := requireCode(t, err, "conflict.edit_ambiguous")
	assert.False(t, de.Retryable)
	assert.Contains(t, de.Reason, "3 matches")
	assert.Contains(t, de.Reason, "1, 3, 5")
	assert.Contains(t, de.Reason, "replace_all")
	assert.Contains(t, de.Reason, "context")

	e, err := tr.Edit(bg, EditArgs{Path: "a.go", Old: "a := 1", New: "a := 9", ReplaceAll: true, Shown: h})
	require.NoError(t, err)
	assert.Equal(t, 3, e.Replaced)
	assert.Equal(t, "a := 9\nb := 2\na := 9\nc := 3\na := 9\n", content(t, root, "a.go"))
}

func TestEditMissShowsTheClosestLines(t *testing.T) {
	tr, root := newTree(t, Options{})
	body := lines(30, func(i int) string { return fmt.Sprintf("stmt%d()", i) })
	body = strings.Replace(body, "stmt12()\n", "    if ready {\n", 1)
	body = strings.Replace(body, "stmt13()\n", "        start()\n", 1)
	body = strings.Replace(body, "stmt14()\n", "    }\n", 1)
	put(t, root, "a.go", body)
	_, err := tr.Edit(bg, EditArgs{Path: "a.go", Old: "if ready {\n    begin()\n}", New: "if ready {\n    go()\n}", Shown: shown(t, tr, "a.go")})
	de := requireCode(t, err, "not_found.edit_match")
	assert.Contains(t, de.Reason, "12:     if ready {")
	assert.Contains(t, de.Reason, "13:         start()")
	assert.NotContains(t, de.Reason, "already be applied")
}

func TestEditMissSaysAlreadyApplied(t *testing.T) {
	tr, root := newTree(t, Options{})
	put(t, root, "a.txt", "x = new\n")
	_, err := tr.Edit(bg, EditArgs{Path: "a.txt", Old: "x = old", New: "x = new", Shown: shown(t, tr, "a.txt")})
	de := requireCode(t, err, "not_found.edit_match")
	assert.Contains(t, de.Reason, "already be applied")
}

func TestEditMissingFileNamesNearestPaths(t *testing.T) {
	tr, root := newTree(t, Options{})
	put(t, root, "src/main.go", "x")
	_, err := tr.Edit(bg, EditArgs{Path: "src/mian.go", Old: "x", New: "y", Shown: "sha256:x"})
	de := requireCode(t, err, "not_found.file")
	assert.Contains(t, de.Reason, "src/main.go")
}

func TestEditKeepsCRLF(t *testing.T) {
	tr, root := newTree(t, Options{})
	put(t, root, "w.bat", "echo a\r\necho b\r\necho c\r\n")
	_, err := tr.Edit(bg, EditArgs{Path: "w.bat", Old: "echo a\necho b\n", New: "echo A\necho B\necho B2\n", Shown: shown(t, tr, "w.bat")})
	require.NoError(t, err)
	assert.Equal(t, "echo A\r\necho B\r\necho B2\r\necho c\r\n", content(t, root, "w.bat"))
}

func TestEditShowsFourLinesOfContext(t *testing.T) {
	tr, root := newTree(t, Options{})
	put(t, root, "a.txt", lines(20, func(i int) string { return fmt.Sprintf("l%d", i) }))
	e, err := tr.Edit(bg, EditArgs{Path: "a.txt", Old: "l10\n", New: "ten\nTEN\n", Shown: shown(t, tr, "a.txt")})
	require.NoError(t, err)
	assert.Contains(t, e.Text, " 6: l6\n")
	assert.Contains(t, e.Text, "10: ten\n")
	assert.Contains(t, e.Text, "11: TEN\n")
	assert.Contains(t, e.Text, "15: l14\n")
	assert.NotContains(t, e.Text, "l5\n")
	assert.NotContains(t, e.Text, "l15\n")
}

func TestEditCheckGate(t *testing.T) {
	type call struct{ command, language, abs, path, content string }
	var calls []call
	ok := true
	runner := func(ctx context.Context, command, language, abs, path string) (bool, string, error) {
		b, err := os.ReadFile(abs)
		if err != nil {
			return false, "", err
		}
		calls = append(calls, call{command, language, abs, path, string(b)})
		if ok {
			return true, "vet: fine", nil
		}
		return false, "a.go:2: syntax error: unexpected }", nil
	}
	tr, root := newTree(t, Options{Checks: map[string]string{"go": "gofmt -e"}, Check: runner})
	put(t, root, "pkg/a.go", "package a\nfunc F() {}\n")

	ok = false
	_, err := tr.Edit(bg, EditArgs{Path: "pkg/a.go", Old: "func F() {}", New: "func F() {}}", Shown: shown(t, tr, "pkg/a.go")})
	de := requireCode(t, err, "conflict.check_failed")
	assert.Equal(t, CheckNotApplied, checkApplied(de), "the gate ran before anything was written")
	assert.True(t, CheckGateRejected(de))
	assert.Contains(t, de.Reason, "syntax error: unexpected }")
	assert.Contains(t, de.Reason, "2: func F() {}}")
	assert.Equal(t, "package a\nfunc F() {}\n", content(t, root, "pkg/a.go"), "a failing check keeps the file")
	require.Len(t, calls, 1)
	assert.Equal(t, "gofmt -e", calls[0].command)
	assert.Equal(t, "go", calls[0].language)
	assert.Equal(t, "pkg/a.go", calls[0].path)
	assert.Equal(t, filepath.Join(root, "pkg"), filepath.Dir(calls[0].abs), "the candidate sits beside the file")
	assert.Equal(t, ".go", filepath.Ext(calls[0].abs))
	assert.Equal(t, "package a\nfunc F() {}}\n", calls[0].content)
	_, err = os.Stat(calls[0].abs)
	assert.True(t, os.IsNotExist(err), "the candidate is removed")

	ok = true
	e, err := tr.Edit(bg, EditArgs{Path: "pkg/a.go", Old: "func F() {}", New: "func G() {}", Shown: shown(t, tr, "pkg/a.go")})
	require.NoError(t, err)
	assert.Equal(t, "vet: fine", e.CheckOutput)
	assert.Equal(t, "package a\nfunc G() {}\n", content(t, root, "pkg/a.go"))

	// A file of another language runs no check.
	put(t, root, "notes.txt", "a\n")
	_, err = tr.Edit(bg, EditArgs{Path: "notes.txt", Old: "a", New: "b", Shown: shown(t, tr, "notes.txt")})
	require.NoError(t, err)
	assert.Len(t, calls, 2)

	entries, err := os.ReadDir(filepath.Join(root, "pkg"))
	require.NoError(t, err)
	assert.Len(t, entries, 1, "no temp files left")
}

func TestEditCheckWithoutARunnerIsUnavailable(t *testing.T) {
	tr, root := newTree(t, Options{Checks: map[string]string{"python": "python -m py_compile"}})
	put(t, root, "a.py", "x = 1\n")
	_, err := tr.Edit(bg, EditArgs{Path: "a.py", Old: "1", New: "2", Shown: shown(t, tr, "a.py")})
	de := requireCode(t, err, "unavailable.check")
	assert.Contains(t, de.Reason, "coding.check.python")
	assert.Equal(t, "x = 1\n", content(t, root, "a.py"))
}

func TestEditCheckRunnerError(t *testing.T) {
	tr, root := newTree(t, Options{Checks: map[string]string{"go": "x"}, Check: func(context.Context, string, string, string, string) (bool, string, error) {
		return false, "", errors.New("boom")
	}})
	put(t, root, "a.go", "package a\n")
	_, err := tr.Edit(bg, EditArgs{Path: "a.go", Old: "package a", New: "package b", Shown: shown(t, tr, "a.go")})
	requireCode(t, err, "unavailable.check")
	assert.Equal(t, "package a\n", content(t, root, "a.go"))
}

func TestEditProtectedAndQuota(t *testing.T) {
	tr, root := newTree(t, Options{Quota: 20})
	put(t, root, ".gitmodules", "x\n")
	_, err := tr.Edit(bg, EditArgs{Path: ".gitmodules", Old: "x", New: "y", Shown: Hash([]byte("x\n"))})
	requireCode(t, err, "auth.forbidden.protected_path")
	put(t, root, "a.txt", "small\n")
	_, err = tr.Edit(bg, EditArgs{Path: "a.txt", Old: "small", New: strings.Repeat("big", 10), Shown: shown(t, tr, "a.txt")})
	requireCode(t, err, "conflict.quota")
}
