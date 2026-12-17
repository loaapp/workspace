package files

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const multiFile = "package a\n\nfunc One() int {\n\treturn 1\n}\n\nfunc Two() int {\n\treturn 2\n}\n\nfunc Three() int {\n\treturn 3\n}\n"

func statuses(r MultiEditResult) []string {
	var out []string
	for _, e := range r.Edits {
		out = append(out, e.Status)
	}
	return out
}

// Every edit is located against the file as it was, so their order does not
// matter; each that matches is applied, and the result says which did not
// and why; the file is written once.
func TestMultiEditIsOrderIndependent(t *testing.T) {
	tr, root := newTree(t, Options{})
	put(t, root, "a.go", multiFile)
	r, err := tr.MultiEdit(bg, MultiEditArgs{Path: "a.go", Shown: shown(t, tr, "a.go"), Edits: []EditItem{
		{Old: "return 3", New: "return 33"},
		{Old: "return 1", New: "return 11"},
		{Old: "return 9", New: "return 99"},
		{Old: "\treturn 2   ", New: "\treturn 22"},
	}})
	require.NoError(t, err)
	assert.Equal(t, []string{EditApplied, EditApplied, EditNoMatch, EditApplied}, statuses(r))
	assert.Equal(t, 3, r.Applied)
	assert.Equal(t, strings.NewReplacer("return 1", "return 11", "return 2", "return 22", "return 3", "return 33").Replace(multiFile), content(t, root, "a.go"))
	assert.Equal(t, 12, r.Edits[0].Line)
	assert.Equal(t, TierTrailingWhitespace, r.Edits[3].Tier)
	assert.Contains(t, r.Edits[2].Reason, "old_string was not found in a.go")
	assert.Contains(t, r.Text, "3 of 4 edits applied")
	assert.Contains(t, r.Text, "edit 3: no_match")
	assert.Contains(t, r.Text, "12: \treturn 33")
	assert.Equal(t, 1, strings.Count(r.Diff, "--- a/a.go"), "one diff of the whole change")
	assert.Contains(t, r.Diff, "+\treturn 11")
	assert.Contains(t, r.Diff, "+\treturn 33")
}

func TestMultiEditAmbiguousAndOverlapping(t *testing.T) {
	tr, root := newTree(t, Options{})
	put(t, root, "a.go", multiFile)
	h := shown(t, tr, "a.go")
	r, err := tr.MultiEdit(bg, MultiEditArgs{Path: "a.go", Shown: h, Edits: []EditItem{
		{Old: "() int {", New: "() int64 {"},
		{Old: "\treturn 2\n}", New: "\treturn 20\n}"},
		{Old: "}\n\nfunc Three", New: "}\n\n// Three\nfunc Three"},
		{Old: "() int {", New: "() uint {", ReplaceAll: true},
		{Old: "package a", New: "package b"},
	}})
	require.NoError(t, err)
	assert.Equal(t, []string{EditAmbiguous, EditOverlap, EditOverlap, EditApplied, EditApplied}, statuses(r))
	assert.Equal(t, []int{3, 7, 11}, r.Edits[0].Lines)
	assert.Contains(t, r.Edits[1].Reason, "edit 3")
	assert.Contains(t, r.Edits[2].Reason, "edit 2")
	assert.Equal(t, 3, r.Edits[3].Replaced)
	got := content(t, root, "a.go")
	assert.Contains(t, got, "package b")
	assert.Equal(t, 3, strings.Count(got, "() uint {"))
	assert.Contains(t, got, "return 2\n", "the overlapping pair is refused together")
}

func TestMultiEditWhenNothingMatches(t *testing.T) {
	tr, root := newTree(t, Options{})
	put(t, root, "a.go", multiFile)
	h := shown(t, tr, "a.go")
	_, err := tr.MultiEdit(bg, MultiEditArgs{Path: "a.go", Shown: h, Edits: []EditItem{{Old: "nope", New: "x"}, {Old: "() int {", New: "() int64 {"}}})
	de := requireCode(t, err, "not_found.edit_match")
	assert.Contains(t, de.Reason, "no edit applied")
	assert.Contains(t, de.Reason, "edit 1: no_match")
	assert.Contains(t, de.Reason, "edit 2: ambiguous")
	assert.Equal(t, multiFile, content(t, root, "a.go"))

	_, err = tr.MultiEdit(bg, MultiEditArgs{Path: "a.go", Shown: h})
	requireCode(t, err, "req.invalid.params")
	_, err = tr.MultiEdit(bg, MultiEditArgs{Path: "a.go", Shown: h, Edits: []EditItem{{Old: "x", New: "x"}}})
	de = requireCode(t, err, "req.invalid.params")
	assert.Contains(t, de.Reason, "edit 1")
	_, err = tr.MultiEdit(bg, MultiEditArgs{Path: "a.go", Edits: []EditItem{{Old: "return 1", New: "return 11"}}})
	requireCode(t, err, "conflict.unread_overwrite")
}

// The check gate runs once on the whole result: a rejection writes nothing.
func TestMultiEditChecksOnce(t *testing.T) {
	calls := 0
	tr, root := newTree(t, Options{Checks: map[string]string{"go": "gofmt -l"}, Check: func(_ context.Context, _, _, abs, _ string) (bool, string, error) {
		calls++
		b, _ := os.ReadFile(abs)
		return !strings.Contains(string(b), "broken"), "a.go: broken", nil
	}})
	put(t, root, "a.go", multiFile)
	h := shown(t, tr, "a.go")
	_, err := tr.MultiEdit(bg, MultiEditArgs{Path: "a.go", Shown: h, Edits: []EditItem{{Old: "return 1", New: "return 11"}, {Old: "return 2", New: "broken"}}})
	requireCode(t, err, "conflict.check_failed")
	assert.Equal(t, 1, calls)
	assert.Equal(t, multiFile, content(t, root, "a.go"))
}
