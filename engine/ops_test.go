package engine_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/engine"
	"github.com/loaapp/workspace/engine/enginetest"
)

// ---- the operations, end to end on a real clone ----------------------------------------------------

func TestTheOperationsOnAClone(t *testing.T) {
	f := newGitFixture(t)
	open := call(t, f, "open", map[string]any{})
	require.Nil(t, open.Error)
	assert.Equal(t, "coding.open", open.Fact.Kind)
	assert.Equal(t, enginetest.BranchOf("p.w1"), open.State.Branch)
	base := open.State.Head

	// the grep finds the function, the read shows it and its hash
	grep := call(t, f, "grep", map[string]any{"pattern": `func Add`, "mode": "content"})
	require.Nil(t, grep.Error)
	assert.Contains(t, grep.text(t), "calc.go:3:")
	read := call(t, f, "read", map[string]any{"path": "calc.go"})
	require.Nil(t, read.Error)
	assert.Contains(t, read.text(t), "3: func Add(a, b int) int { return a - b }")
	hash := read.State.Shown["calc.go"]
	require.NotEmpty(t, hash)
	assert.Equal(t, "coding.read", read.Fact.Kind)

	// the edit without the hash is refused; with it, it lands
	unread := call(t, f, "edit", map[string]any{"path": "calc.go", "old_string": "a - b", "new_string": "a + b"})
	require.NotNil(t, unread.Error)
	assert.Equal(t, "conflict.unread_overwrite", unread.Error.Code)
	edit := call(t, f, "edit", map[string]any{"path": "calc.go", "old_string": "a - b", "new_string": "a + b", "shown": hash})
	require.Nil(t, edit.Error, "%+v", edit.Error)
	assert.Equal(t, "coding.edit", edit.Fact.Kind)
	assert.Contains(t, string(edit.Fact.Body["diff"]), "+func Add(a, b int) int { return a + b }")
	assert.JSONEq(t, `1`, string(edit.Fact.Body["added"]), "the diff's lines added and removed, counted on the whole diff")
	assert.JSONEq(t, `1`, string(edit.Fact.Body["removed"]))
	assert.JSONEq(t, string(mustRaw(hash)), string(edit.Fact.Body["before"]))
	assert.True(t, *edit.State.Dirty)
	after := edit.State.Shown["calc.go"]
	assert.NotEqual(t, hash, after)

	// a write of a new file, the status, the diff
	write := call(t, f, "write", map[string]any{"path": "calc_test.go", "content": "package calc\n"})
	require.Nil(t, write.Error)
	status := call(t, f, "status", nil)
	assert.Contains(t, status.text(t), "modified calc.go")
	assert.Contains(t, status.text(t), "untracked calc_test.go")
	diff := call(t, f, "diff", nil)
	assert.Contains(t, diff.text(t), "+func Add(a, b int) int { return a + b }")

	// the commit, the log
	commit := call(t, f, "commit", map[string]any{"message": "fix Add"})
	require.Nil(t, commit.Error)
	assert.Equal(t, "coding.commit", commit.Fact.Kind)
	assert.False(t, *commit.State.Dirty)
	head := commit.State.Head
	log := call(t, f, "log", map[string]any{"limit": 5})
	assert.Contains(t, log.text(t), "fix Add")
	w := f.Space("p.w1")
	assert.Equal(t, head, enginetest.Git(t, w.Root, "rev-parse", "HEAD"), "the commit is the tree's head")

	// the push lands the branch on the remote
	push := call(t, f, "push", nil)
	require.Nil(t, push.Error, "%+v", push.Error)
	assert.Equal(t, "coding.push", push.Fact.Kind)
	assert.Equal(t, head, enginetest.Git(t, f.Remote, "rev-parse", "refs/heads/"+enginetest.BranchOf("p.w1")))

	// a checkout back to the base forgets what was shown
	require.NoError(t, os.WriteFile(filepath.Join(w.Root, "scratch.txt"), []byte("wip\n"), 0o644))
	co := call(t, f, "checkout", map[string]any{"ref": base})
	require.Nil(t, co.Error)
	assert.True(t, co.State.ClearShown)
	assert.Equal(t, base, co.State.Head)
	assert.NotEmpty(t, co.Fact.Body["checkpoint"], "the dirty tree was committed first")
	b, err := os.ReadFile(filepath.Join(w.Root, "calc.go"))
	require.NoError(t, err)
	assert.Contains(t, string(b), "a - b")

	// refusals are replies, never method errors
	miss := call(t, f, "read", map[string]any{"path": "nope.go"})
	require.NotNil(t, miss.Error)
	assert.Equal(t, "not_found.file", miss.Error.Code)
	out := call(t, f, "read", map[string]any{"path": "../../etc/passwd"})
	require.NotNil(t, out.Error)
	assert.True(t, strings.HasPrefix(out.Error.Code, "req.invalid.path"), out.Error.Code)
	for _, p := range []string{".git", ".github/workflows/ci.yml", ".env"} {
		protected := call(t, f, "write", map[string]any{"path": p, "content": "x"})
		require.NotNil(t, protected.Error, p)
		assert.True(t, strings.HasPrefix(protected.Error.Code, "auth.forbidden"), "%s: %s", p, protected.Error.Code)
	}

	// the final close checkpoints and closes
	require.NoError(t, os.WriteFile(filepath.Join(w.Root, "late.txt"), []byte("late\n"), 0o644))
	closed := call(t, f, "close", map[string]any{})
	require.Nil(t, closed.Error)
	assert.NotEmpty(t, closed.Fact.Body["checkpoint"])
	gone := call(t, f, "status", nil)
	require.NotNil(t, gone.Error)
	assert.Equal(t, engine.CodeClosed, gone.Error.Code)
}

func TestPushRules(t *testing.T) {
	f := newGitFixture(t)
	f.Policy.Push = engine.PushNone
	require.Nil(t, call(t, f, "open", map[string]any{}).Error)
	push := call(t, f, "push", nil)
	require.NotNil(t, push.Error)
	assert.Equal(t, engine.CodePushRefused, push.Error.Code)
}

func TestAnEditWithACheckAndNoRunnerIsRefused(t *testing.T) {
	f := newGitFixture(t)
	f.Policy.Check = map[string]string{"go": "go vet"}
	require.Nil(t, call(t, f, "open", map[string]any{}).Error)
	hash := call(t, f, "read", map[string]any{"path": "calc.go"}).State.Shown["calc.go"]
	edit := call(t, f, "edit", map[string]any{"path": "calc.go", "old_string": "a - b", "new_string": "a + b", "shown": hash})
	require.NotNil(t, edit.Error)
	assert.Equal(t, "unavailable.check", edit.Error.Code)
	assert.Contains(t, edit.Error.Reason, "coding.check")
}

// A method made again after a crash (its effect landed, its record did
// not) answers as the first did: idempotent on the hash it was shown.
func TestARepeatedOperationIsIdempotent(t *testing.T) {
	f := newGitFixture(t)
	open := call(t, f, "open", map[string]any{})
	base := open.State.Head
	hash := call(t, f, "read", map[string]any{"path": "calc.go"}).State.Shown["calc.go"]
	edit := map[string]any{"path": "calc.go", "old_string": "a - b", "new_string": "a + b", "shown": hash}
	first := call(t, f, "edit", edit)
	require.Nil(t, first.Error)
	again := call(t, f, "edit", edit)
	require.Nil(t, again.Error, "%+v", again.Error)
	assert.Equal(t, first.State.Shown, again.State.Shown, "the same after hash")
	assert.Equal(t, "coding.edit", again.Fact.Kind)

	after := first.State.Shown["calc.go"]
	write := map[string]any{"path": "calc.go", "content": "package calc\n\nfunc Add(a, b int) int { return b + a }\n", "shown": after}
	w1 := call(t, f, "write", write)
	require.Nil(t, w1.Error)
	w2 := call(t, f, "write", write)
	require.Nil(t, w2.Error, "%+v", w2.Error)
	assert.Equal(t, w1.State.Shown, w2.State.Shown)

	commit := map[string]any{"message": "fix Add", "at": base}
	c1 := call(t, f, "commit", commit)
	require.Nil(t, c1.Error)
	c2 := call(t, f, "commit", commit)
	require.Nil(t, c2.Error)
	assert.Equal(t, c1.State.Head, c2.State.Head)
	require.NotNil(t, c2.Fact, "the repeat records the commit as the first did")
	assert.Equal(t, "coding.commit", c2.Fact.Kind)

	// a write over a file that drifted elsewhere is still refused
	stale := call(t, f, "write", map[string]any{"path": "calc.go", "content": "other\n", "shown": hash})
	require.NotNil(t, stale.Error)
	assert.Equal(t, "conflict.stale_read", stale.Error.Code)
}
