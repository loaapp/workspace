package files

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/engine/fault"
	"github.com/loaapp/workspace/engine/state"
)

func h(s string) string { return Hash([]byte(s)) }

func yes() *bool { v := true; return &v }

// A list that writes, creates, deletes and moves lands whole, as one change
// with one receipt: each path begun as it was, and committed with its
// version after and, for a move, where the file went.
func TestAChangeLandsWholeWithOneReceipt(t *testing.T) {
	tr, root, j := journalTree(t, Options{})
	put(t, root, "a.txt", "a\n")
	put(t, root, "b.txt", "b\n")
	require.NoError(t, os.Chmod(put(t, root, "run.sh", "echo\n"), 0o755))
	r, err := tr.Change(bg, ChangeArgs{Call: "c1", Asked: "sha256:asked", Operations: []Operation{
		{Op: OpWrite, Path: "a.txt", Content: "A\n", Shown: h("a\n")},
		{Op: OpWrite, Path: "new/n.sh", Content: "echo n\n", Executable: yes()},
		{Op: OpDelete, Path: "b.txt", Shown: h("b\n")},
		{Op: OpMove, Path: "run.sh", To: "bin/run.sh", Shown: h("echo\n")},
	}})
	require.NoError(t, err)
	assert.Equal(t, Receipt{ID: "r1", Kept: true}, r.Receipt)
	assert.Equal(t, []PatchFile{
		{Op: "M", Path: "a.txt", Before: h("a\n"), After: h("A\n")},
		{Op: "A", Path: "new/n.sh", After: h("echo n\n")},
		{Op: "D", Path: "b.txt", Before: h("b\n")},
		{Op: "R", Path: "bin/run.sh", From: "run.sh", Before: h("echo\n"), After: h("echo\n")},
	}, r.Files)
	assert.Equal(t, "A\n", content(t, root, "a.txt"))
	assert.Equal(t, "echo n\n", content(t, root, "new/n.sh"))
	assert.NoFileExists(t, filepath.Join(root, "b.txt"))
	assert.NoFileExists(t, filepath.Join(root, "run.sh"))
	assert.Equal(t, "echo\n", content(t, root, "bin/run.sh"))
	for p, mode := range map[string]os.FileMode{"a.txt": 0o644, "new/n.sh": 0o755, "bin/run.sh": 0o755} {
		fi, err := os.Stat(filepath.Join(root, p))
		require.NoError(t, err)
		assert.Equal(t, mode, fi.Mode().Perm(), "%s: a write's mode as write's, a move's kept", p)
	}

	b := j.begun["r1"]
	assert.Equal(t, "c1", b.call)
	assert.Equal(t, "sha256:asked", b.asked)
	assert.Len(t, b.files, 5, "each path once: a move is the path it leaves and the one it goes to")
	assert.Equal(t, []state.After{
		{Path: "a.txt", Version: h("A\n")},
		{Path: "new/n.sh", Version: h("echo n\n")},
		{Path: "b.txt", Version: absent},
		{Path: "run.sh", Version: absent, MovedTo: "bin/run.sh"},
		{Path: "bin/run.sh", Version: h("echo\n")},
	}, j.committed["r1"], "one receipt, the move recorded as a move")
}

// A list whose later operation does not verify changes nothing of the
// earlier, and begins no receipt: the refusal names the operation, its
// index and its path, and says nothing was changed.
func TestAChangeWhoseLaterOperationFailsChangesNothing(t *testing.T) {
	tr, root, j := journalTree(t, Options{})
	put(t, root, "a.txt", "a\n")
	put(t, root, "b.txt", "b\n")
	put(t, root, "other.txt", "other\n")
	cases := []struct {
		name  string
		last  Operation
		code  string
		field string
	}{
		{"a version that is not the file's", Operation{Op: OpDelete, Path: "b.txt", Shown: h("other\n")}, "conflict.stale_read", "operations[2]"},
		{"a delete with no version", Operation{Op: OpDelete, Path: "b.txt"}, "conflict.unread_overwrite", "operations[2]"},
		{"a move with no version", Operation{Op: OpMove, Path: "b.txt", To: "c.txt"}, "conflict.unread_overwrite", "operations[2]"},
		{"a move onto a file", Operation{Op: OpMove, Path: "b.txt", To: "other.txt", Shown: h("b\n")}, "conflict.exists", "operations[2].to"},
		{"a delete of nothing", Operation{Op: OpDelete, Path: "gone.txt", Shown: h("x")}, "not_found.file", "operations[2].path"},
		{"a write over a file with no version", Operation{Op: OpWrite, Path: "b.txt", Content: "B\n"}, "conflict.unread_overwrite", "operations[2]"},
		{"a write with a placeholder", Operation{Op: OpWrite, Path: "c.txt", Content: "x\n// rest unchanged\n"}, "req.invalid.placeholder", "operations[2].content"},
		{"a path outside the root", Operation{Op: OpWrite, Path: "../out.txt", Content: "x\n"}, "req.invalid.path", "operations[2].path"},
		{"a kind of no operation", Operation{Op: "copy", Path: "b.txt"}, "req.invalid.params", "operations[2].op"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := tr.Change(bg, ChangeArgs{Operations: []Operation{
				{Op: OpWrite, Path: "a.txt", Content: "A\n", Shown: h("a\n")},
				{Op: OpWrite, Path: "made/new.txt", Content: "new\n"},
				c.last,
			}})
			de := requireCode(t, err, c.code)
			assert.Contains(t, de.Reason, "operations[2] ("+c.last.Op+" "+c.last.Path+")")
			assert.Contains(t, de.Reason, "nothing was changed")
			field := ""
			for _, d := range de.Details {
				if d.Field != "" {
					field = d.Field
					break
				}
			}
			assert.Equal(t, c.field, field)
			assert.Equal(t, "a\n", content(t, root, "a.txt"), "the earlier write was not made")
			assert.NoDirExists(t, filepath.Join(root, "made"))
			assert.Equal(t, "b\n", content(t, root, "b.txt"))
			assert.Empty(t, j.begun, "no receipt was begun")
		})
	}
}

// A path is named by one operation of a list, as its path or as a move's
// destination: a list that names one twice is refused before anything is
// written, naming the second. A move onto the path a delete of the same
// list frees, and a move of a file a write of the same list makes, are
// such lists.
func TestAChangeNamesEachPathOnce(t *testing.T) {
	tr, root, j := journalTree(t, Options{})
	put(t, root, "a.txt", "a\n")
	put(t, root, "b.txt", "b\n")
	for name, c := range map[string]struct {
		ops   []Operation
		field string
	}{
		"a path twice":                 {[]Operation{{Op: OpWrite, Path: "a.txt", Content: "A\n", Shown: h("a\n")}, {Op: OpDelete, Path: "./a.txt", Shown: h("a\n")}}, "operations[1].path"},
		"onto what a delete frees":     {[]Operation{{Op: OpDelete, Path: "b.txt", Shown: h("b\n")}, {Op: OpMove, Path: "a.txt", To: "b.txt", Shown: h("a\n")}}, "operations[1].to"},
		"a move of what a write makes": {[]Operation{{Op: OpWrite, Path: "c.txt", Content: "c\n"}, {Op: OpMove, Path: "c.txt", To: "d.txt", Shown: h("c\n")}}, "operations[1].path"},
		"two moves to one path":        {[]Operation{{Op: OpMove, Path: "a.txt", To: "x.txt", Shown: h("a\n")}, {Op: OpMove, Path: "b.txt", To: "x.txt", Shown: h("b\n")}}, "operations[1].to"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := tr.Change(bg, ChangeArgs{Operations: c.ops})
			de := requireCode(t, err, "req.invalid.params")
			assert.Contains(t, de.Reason, "operations[1] (")
			assert.Contains(t, de.Reason, "is named by operations[0] already")
			assert.Contains(t, de.Reason, "nothing was changed")
			require.NotEmpty(t, de.Details)
			assert.Equal(t, c.field, de.Details[0].Field)
			assert.Equal(t, "a\n", content(t, root, "a.txt"))
			assert.Equal(t, "b\n", content(t, root, "b.txt"))
			assert.NoFileExists(t, filepath.Join(root, "c.txt"))
			assert.Empty(t, j.begun)
		})
	}
}

// Files only: an operation on a directory is refused, saying so, and a
// directory that a delete or a move empties stays.
func TestAChangeWorksOnFilesAndLeavesDirectories(t *testing.T) {
	tr, root, _ := journalTree(t, Options{})
	put(t, root, "d/only.txt", "only\n")
	put(t, root, "e/only.txt", "e\n")
	for _, op := range []Operation{
		{Op: OpDelete, Path: "d", Shown: h("x")},
		{Op: OpMove, Path: "d", To: "f", Shown: h("x")},
		{Op: OpWrite, Path: "d", Content: "x\n", Shown: h("x")},
	} {
		_, err := tr.Change(bg, ChangeArgs{Operations: []Operation{op}})
		de := requireCode(t, err, "req.invalid.params")
		assert.Contains(t, de.Reason, "is a directory", "%s", op.Op)
	}
	_, err := tr.Change(bg, ChangeArgs{Operations: []Operation{
		{Op: OpDelete, Path: "d/only.txt", Shown: h("only\n")},
		{Op: OpMove, Path: "e/only.txt", To: "g/only.txt", Shown: h("e\n")},
	}})
	require.NoError(t, err)
	assert.DirExists(t, filepath.Join(root, "d"), "a directory a delete empties stays")
	assert.DirExists(t, filepath.Join(root, "e"), "and one a move empties")
	_, err = tr.Change(bg, ChangeArgs{})
	requireCode(t, err, "req.invalid.params")
}

// A change that fails as it is made is put back whole, its receipt resolved
// put back: the earlier operations of the list are undone.
func TestAChangeThatFailsPartWayIsPutBack(t *testing.T) {
	var fail func(kind, abs string) bool
	tr, root, j := journalTree(t, Options{Disk: failing{fail: func(kind, abs string) bool { return fail != nil && fail(kind, abs) }}})
	put(t, root, "a.txt", "a\n")
	put(t, root, "b.txt", "b\n")
	fail = func(kind, abs string) bool { return kind == "rename" && abs == filepath.Join(root, "b.txt") }
	_, err := tr.Change(bg, ChangeArgs{Operations: []Operation{
		{Op: OpWrite, Path: "a.txt", Content: "A\n", Shown: h("a\n")},
		{Op: OpDelete, Path: "x.txt", Shown: h("x\n")},
	}})
	requireCode(t, err, "not_found.file")
	put(t, root, "x.txt", "x\n")
	_, err = tr.Change(bg, ChangeArgs{Operations: []Operation{
		{Op: OpWrite, Path: "a.txt", Content: "A\n", Shown: h("a\n")},
		{Op: OpDelete, Path: "x.txt", Shown: h("x\n")},
		{Op: OpMove, Path: "b.txt", To: "moved/b.txt", Shown: h("b\n")},
	}})
	require.Error(t, err)
	assert.True(t, PutBackWhole(err), "%v", err)
	assert.Equal(t, "a\n", content(t, root, "a.txt"))
	assert.Equal(t, "x\n", content(t, root, "x.txt"))
	assert.Equal(t, "b\n", content(t, root, "b.txt"))
	assert.NoDirExists(t, filepath.Join(root, "moved"))
	assert.Equal(t, state.PutBack, j.resolved["r1"])
	assert.Empty(t, j.committed)
}

// A call whose id made a change already is answered with its receipt, as
// every change is; with another hash of what it asked it is refused.
func TestAChangeSentAgainIsAnsweredFromItsReceipt(t *testing.T) {
	tr, root, j := journalTree(t, Options{})
	j.made["c1"] = state.Receipt{ID: "r9", Call: "c1", Asked: "sha256:one", State: state.Committed}
	ops := []Operation{{Op: OpWrite, Path: "a.txt", Content: "a\n"}}
	_, err := tr.Change(bg, ChangeArgs{Operations: ops, Call: "c1", Asked: "sha256:one"})
	var rep *Repeated
	require.ErrorAs(t, err, &rep)
	_, err = tr.Change(bg, ChangeArgs{Operations: ops, Call: "c1", Asked: "sha256:two"})
	var other *OtherCall
	require.ErrorAs(t, err, &other)
	assert.True(t, fault.HasCode(err, CodeOtherCall))
	assert.NoFileExists(t, filepath.Join(root, "a.txt"))
}
