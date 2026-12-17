package engine_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The patch operation on a clone: one coding.edit fact per file, every
// file it wrote shown (so a write or an edit after it needs no read), Codex's
// result; a failed verification changes nothing and answers the reason.
func TestThePatchOperationOnAClone(t *testing.T) {
	f := newGitFixture(t)
	require.Nil(t, call(t, f, "open", map[string]any{}).Error)
	patch := "*** Begin Patch\n*** Update File: calc.go\n-func Add(a, b int) int { return a - b }\n+func Add(a, b int) int { return a + b }\n" +
		"*** Add File: calc_test.go\n+package calc\n*** End Patch\n"
	r := call(t, f, "patch", map[string]any{"patch": patch})
	require.Nil(t, r.Error, "%+v", r.Error)
	assert.Equal(t, "Success. Updated the following files:\nM calc.go\nA calc_test.go\n", r.text(t))
	require.Len(t, r.Facts, 2)
	for i, want := range []string{"calc.go", "calc_test.go"} {
		assert.Equal(t, "coding.edit", r.Facts[i].Kind)
		assert.JSONEq(t, `"`+want+`"`, string(r.Facts[i].Body["path"]))
		assert.JSONEq(t, `"patch"`, string(r.Facts[i].Body["via"]))
		assert.NotEmpty(t, r.State.Shown[want])
	}
	assert.Contains(t, string(r.Facts[0].Body["diff"]), "+func Add(a, b int) int { return a + b }")
	assert.True(t, *r.State.Dirty)
	w := f.Space("p.w1")
	b, err := os.ReadFile(filepath.Join(w.Root, "calc.go"))
	require.NoError(t, err)
	assert.Contains(t, string(b), "a + b")

	bad := call(t, f, "patch", map[string]any{"patch": "*** Begin Patch\n*** Update File: calc.go\n-nothing like it\n+x\n*** End Patch\n"})
	require.NotNil(t, bad.Error)
	assert.Equal(t, "req.invalid.patch_verification", bad.Error.Code)
	assert.Contains(t, bad.Error.Reason, "apply_patch verification failed")
}

// The outline operation: a file's definitions with their lines.
func TestTheOutlineOperationOnAClone(t *testing.T) {
	f := newGitFixture(t)
	require.Nil(t, call(t, f, "open", map[string]any{}).Error)
	r := call(t, f, "outline", map[string]any{"path": "calc.go"})
	require.Nil(t, r.Error, "%+v", r.Error)
	assert.Contains(t, r.text(t), "calc.go\n  3: func Add(a, b int) int")
	whole := call(t, f, "outline", nil)
	require.Nil(t, whole.Error)
	assert.Contains(t, whole.text(t), "3: func Add")
	missing := call(t, f, "outline", map[string]any{"path": "nope.go"})
	require.NotNil(t, missing.Error)
	assert.Equal(t, "not_found.file", missing.Error.Code)
}

// ws_edit with edits: each located against the file as it was, applied
// when it matches, reported when not; one fact with the whole diff.
func TestTheMultiEditOperationOnAClone(t *testing.T) {
	f := newGitFixture(t)
	require.Nil(t, call(t, f, "open", map[string]any{}).Error)
	read := call(t, f, "read", map[string]any{"path": "calc.go"})
	hash := read.State.Shown["calc.go"]
	r := call(t, f, "edit", map[string]any{"path": "calc.go", "shown": hash, "edits": []map[string]any{
		{"old_string": "a - b", "new_string": "a + b"},
		{"old_string": "package calc", "new_string": "package calc // sums"},
		{"old_string": "not there", "new_string": "x"},
	}})
	require.Nil(t, r.Error, "%+v", r.Error)
	assert.Contains(t, r.text(t), "2 of 3 edits applied")
	assert.Contains(t, r.text(t), "edit 3: no_match")
	require.NotNil(t, r.Fact)
	assert.Equal(t, "coding.edit", r.Fact.Kind)
	assert.Contains(t, string(r.Fact.Body["diff"]), "+package calc // sums")
	assert.Contains(t, string(r.Fact.Body["diff"]), "a + b")
	assert.JSONEq(t, `["applied","applied","no_match"]`, string(r.Fact.Body["edits"]))
	assert.NotEqual(t, hash, r.State.Shown["calc.go"])

	both := call(t, f, "edit", map[string]any{"path": "calc.go", "shown": r.State.Shown["calc.go"], "old_string": "x", "new_string": "y",
		"edits": []map[string]any{{"old_string": "a", "new_string": "b"}}})
	require.NotNil(t, both.Error)
	assert.Equal(t, "req.invalid.params", both.Error.Code)
}
