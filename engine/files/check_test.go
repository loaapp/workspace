package files

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/engine/fault"
	"github.com/loaapp/workspace/engine/state"
)

// stubCheck is a Check for the tests of this package: what it does to the
// tree when it runs, and what it answers. said records the order of its
// steps against the journal's, so that a test sees the check between the
// apply and the commit.
type stubCheck struct {
	ready func() error
	run   func() error
	said  *[]string
}

func (c *stubCheck) Ready(context.Context) error {
	*c.said = append(*c.said, "ready")
	if c.ready != nil {
		return c.ready()
	}
	return nil
}

func (c *stubCheck) Run(context.Context) error {
	*c.said = append(*c.said, "run")
	if c.run != nil {
		return c.run()
	}
	return nil
}

// checkFailed is a check's failure as the engine's says it.
func checkFailed() error {
	return fault.New("conflict.check_failed", "the check exited with code 1").WithRetryable(false)
}

// A check runs once the change is applied and before its receipt is
// committed: Ready before the receipt is begun, Run against the tree as the
// change left it. One that passes lets the change be kept.
func TestACheckRunsBetweenTheApplyAndTheCommit(t *testing.T) {
	tr, root, j := journalTree(t, Options{})
	put(t, root, "a.txt", "a\n")
	var said []string
	j.onBegin = func() { said = append(said, "begin") }
	seen := ""
	c := &stubCheck{said: &said, run: func() error {
		b, err := os.ReadFile(filepath.Join(root, "a.txt"))
		seen = string(b)
		return err
	}}
	r, err := tr.Write(bg, WriteArgs{Path: "a.txt", Content: "A\n", Shown: Hash([]byte("a\n")), Check: c})
	require.NoError(t, err)
	assert.Equal(t, []string{"ready", "begin", "run"}, said)
	assert.Equal(t, "A\n", seen, "the check sees the change in the tree")
	assert.Equal(t, "r1", r.Receipt.ID)
	assert.Contains(t, j.committed, "r1")
	assert.Empty(t, j.resolved)
}

// A check that is not ready refuses the change before anything is written:
// no receipt begun, the file as it was.
func TestACheckNotReadyChangesNothing(t *testing.T) {
	tr, root, j := journalTree(t, Options{})
	put(t, root, "a.txt", "a\n")
	var said []string
	c := &stubCheck{said: &said, ready: func() error { return fault.New("unavailable.snapshot", "no snapshot") }}
	_, err := tr.Write(bg, WriteArgs{Path: "a.txt", Content: "A\n", Shown: Hash([]byte("a\n")), Check: c})
	require.Error(t, err)
	assert.True(t, fault.HasCode(err, "unavailable.snapshot"))
	assert.Equal(t, []string{"ready"}, said, "it never ran")
	assert.Empty(t, j.begun)
	assert.Equal(t, "a\n", read(t, root, "a.txt"))
}

func read(t *testing.T, root, rel string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
	require.NoError(t, err)
	return string(b)
}

// A check that fails puts every file of the change back to what it was
// before the call, whatever the check did to it: rewrote it, deleted it,
// wrote a file the change created, or made a link of it. What the check
// wrote elsewhere stays, and so does a directory the change made that the
// check wrote into. The receipt is resolved put back, and the check's
// failure is answered, marked as put back whole.
func TestAFailedCheckPutsEveryFileOfTheChangeBack(t *testing.T) {
	tr, root, j := journalTree(t, Options{})
	put(t, root, "rewritten.txt", "r\n")
	put(t, root, "deleted.txt", "d\n")
	put(t, root, "linked.txt", "l\n")
	require.NoError(t, os.Chmod(filepath.Join(root, "deleted.txt"), 0o755))
	var said []string
	c := &stubCheck{said: &said, run: func() error {
		require.NoError(t, os.WriteFile(filepath.Join(root, "rewritten.txt"), []byte("by the check\n"), 0o644))
		require.NoError(t, os.Remove(filepath.Join(root, "deleted.txt")))
		require.NoError(t, os.WriteFile(filepath.Join(root, "made/new.txt"), []byte("by the check\n"), 0o644))
		require.NoError(t, os.WriteFile(filepath.Join(root, "made/also.txt"), []byte("the check's\n"), 0o644))
		require.NoError(t, os.WriteFile(filepath.Join(root, "elsewhere.txt"), []byte("the check's\n"), 0o644))
		require.NoError(t, os.Remove(filepath.Join(root, "linked.txt")))
		require.NoError(t, os.Symlink("elsewhere.txt", filepath.Join(root, "linked.txt")))
		return checkFailed()
	}}
	ops := []Operation{
		{Op: OpWrite, Path: "rewritten.txt", Content: "R\n", Shown: Hash([]byte("r\n"))},
		{Op: OpWrite, Path: "deleted.txt", Content: "D\n", Shown: Hash([]byte("d\n"))},
		{Op: OpWrite, Path: "made/new.txt", Content: "new\n"},
		{Op: OpWrite, Path: "linked.txt", Content: "L\n", Shown: Hash([]byte("l\n"))},
	}
	_, err := tr.Change(bg, ChangeArgs{Operations: ops, Check: c})
	require.Error(t, err)
	assert.True(t, fault.HasCode(err, "conflict.check_failed"), "%v", err)
	assert.True(t, PutBackWhole(err), "%v", err)
	assert.Empty(t, NotPutBack(err))
	assert.Equal(t, "r\n", read(t, root, "rewritten.txt"))
	assert.Equal(t, "d\n", read(t, root, "deleted.txt"))
	fi, err := os.Stat(filepath.Join(root, "deleted.txt"))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o755), fi.Mode().Perm(), "with its mode")
	assert.NoFileExists(t, filepath.Join(root, "made/new.txt"))
	li, err := os.Lstat(filepath.Join(root, "linked.txt"))
	require.NoError(t, err)
	assert.True(t, li.Mode().IsRegular(), "the link the check made is gone, and the file is back")
	assert.Equal(t, "l\n", read(t, root, "linked.txt"))
	assert.Equal(t, "the check's\n", read(t, root, "elsewhere.txt"), "what the check wrote elsewhere stays")
	assert.Equal(t, "the check's\n", read(t, root, "made/also.txt"), "and the directory it wrote into stays with it")
	assert.Equal(t, state.PutBack, j.resolved["r1"])
	assert.NotContains(t, j.committed, "r1")
}

// A failed check of a patch with a move and an add into a directory the
// change makes: every path back, the made directory removed.
func TestAFailedCheckPutsAMoveBack(t *testing.T) {
	tr, root, j := journalTree(t, Options{})
	put(t, root, "a.txt", "a\n")
	put(t, root, "b.txt", "b\n")
	var said []string
	c := &stubCheck{said: &said, run: checkFailed}
	_, err := tr.Patch(bg, PatchArgs{Patch: "*** Begin Patch\n*** Update File: a.txt\n*** Move to: deep/er/a.txt\n@@\n-a\n+A\n*** Add File: new/c.txt\n+c\n*** Delete File: b.txt\n*** End Patch\n", Check: c})
	require.Error(t, err)
	assert.True(t, PutBackWhole(err))
	assert.Equal(t, "a\n", read(t, root, "a.txt"))
	assert.Equal(t, "b\n", read(t, root, "b.txt"))
	assert.NoDirExists(t, filepath.Join(root, "deep"))
	assert.NoDirExists(t, filepath.Join(root, "new"))
	assert.Equal(t, state.PutBack, j.resolved["r1"])
}

// A path of the change that the check made a directory at is not put back:
// what is in the directory is the check's. It is named, the change is not
// put back whole, and the receipt is let go.
func TestAFailedCheckThatMadeADirectoryOfAFileNamesIt(t *testing.T) {
	tr, root, j := journalTree(t, Options{})
	put(t, root, "a.txt", "a\n")
	var said []string
	c := &stubCheck{said: &said, run: func() error {
		require.NoError(t, os.Remove(filepath.Join(root, "a.txt")))
		put(t, root, "a.txt/inside.txt", "the check's\n")
		return checkFailed()
	}}
	_, err := tr.Write(bg, WriteArgs{Path: "a.txt", Content: "A\n", Shown: Hash([]byte("a\n")), Check: c})
	require.Error(t, err)
	assert.Equal(t, []string{"a.txt"}, NotPutBack(err))
	assert.True(t, fault.HasCode(err, "conflict.check_failed"), "the check's failure, with what could not be put back")
	assert.Contains(t, fault.As(err).Reason, "the check exited with code 1")
	assert.Equal(t, "the check's\n", read(t, root, "a.txt/inside.txt"))
	assert.Equal(t, state.Abandoned, j.resolved["r1"])
}

// A put-back that fails after a failed check names the path, and the
// failure is still the check's.
func TestAFailedPutBackAfterAFailedCheckNamesThePath(t *testing.T) {
	var fail func(kind, abs string) bool
	tr, root, j := journalTree(t, Options{Disk: failing{fail: func(kind, abs string) bool { return fail != nil && fail(kind, abs) }}})
	put(t, root, "a.txt", "a\n")
	var said []string
	c := &stubCheck{said: &said, run: func() error {
		fail = func(kind, abs string) bool { return kind == "write" && filepath.Base(abs) == "a.txt" }
		return checkFailed()
	}}
	_, err := tr.Write(bg, WriteArgs{Path: "a.txt", Content: "A\n", Shown: Hash([]byte("a\n")), Check: c})
	require.Error(t, err)
	assert.Equal(t, []string{"a.txt"}, NotPutBack(err))
	assert.Equal(t, "A\n", read(t, root, "a.txt"))
	assert.Contains(t, fault.As(err).Reason, "the check exited with code 1; putting the change back failed too")
	assert.Equal(t, state.Abandoned, j.resolved["r1"])
}

// With a check an edit's edits land all or none: one that does not match
// refuses the call, nothing is written and the check never runs. Without
// one, those that match are applied, as before.
func TestWithACheckTheEditsLandAllOrNone(t *testing.T) {
	tr, root, j := journalTree(t, Options{})
	put(t, root, "a.txt", "one\ntwo\n")
	h := Hash([]byte("one\ntwo\n"))
	var said []string
	c := &stubCheck{said: &said}
	_, err := tr.MultiEdit(bg, MultiEditArgs{Path: "a.txt", Shown: h, Check: c, Edits: []EditItem{{Old: "one", New: "ONE"}, {Old: "three", New: "THREE"}}})
	require.Error(t, err)
	assert.True(t, fault.HasCode(err, "not_found.edit_match"))
	var none *NoEditApplied
	require.ErrorAs(t, err, &none)
	assert.True(t, none.Checked)
	assert.Equal(t, []string{EditApplied, EditNoMatch}, []string{none.Edits[0].Status, none.Edits[1].Status})
	assert.Empty(t, said, "the check was never readied")
	assert.Empty(t, j.begun)
	assert.Equal(t, "one\ntwo\n", read(t, root, "a.txt"))

	r, err := tr.MultiEdit(bg, MultiEditArgs{Path: "a.txt", Shown: h, Edits: []EditItem{{Old: "one", New: "ONE"}, {Old: "three", New: "THREE"}}})
	require.NoError(t, err)
	assert.Equal(t, 1, r.Applied)
}
