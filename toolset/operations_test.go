package toolset_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/contract"
	"github.com/loaapp/workspace/engine/enginetest"
	"github.com/loaapp/workspace/tool"
	"github.com/loaapp/workspace/toolset"
)

func op(kv ...any) map[string]any {
	m := map[string]any{}
	for i := 0; i < len(kv); i += 2 {
		m[kv[i].(string)] = kv[i+1]
	}
	return m
}

func ops(list ...map[string]any) map[string]any {
	out := make([]any, len(list))
	for i, o := range list {
		out[i] = o
	}
	return map[string]any{"operations": out}
}

// change is listed with the contract's definition, its description says
// within the limit when to use it, the operations, the versions they need,
// that it lands whole and what its result says, and `check` says what a
// check does (TestCheckIsSaidInFullOnce has its words).
func TestChangeIsListedAndSaysWhatItDoes(t *testing.T) {
	f := newFixture(t, nil)
	said := f.describes(t, "change")
	assert.LessOrEqual(t, len(said), 1500)
	for _, want := range []string{"lands whole or not at all", "where patch does not say a change well", "for one place in one file use edit",
		"{op: write, path, content, version?, executable?}", "{op: delete, path, version}", "{op: move, path, to, version}", "at most 100", "64 KiB",
		"a write over a file that exists gives `version` too", "Each path is named once", "a directory is refused",
		"a refusal names the operation (`operations[i]`), and nothing is changed", "`op` (A, M, D, R moved)", "`moved_to`", "`receipt`", "`before_kept` false",
		"Calls sent together are made in the order received."} {
		assert.Contains(t, said, want)
	}
	// what a busy refusal means is the refusal's to say (enqueue), and what a
	// check does is `check`'s own description's
	assert.NotContains(t, said, "unavailable.busy")
	assert.NotContains(t, said, "`check`")
	for _, d := range f.reg.Defs() {
		if d.Name != "change" {
			continue
		}
		check := d.Input["properties"].(map[string]any)["check"].(map[string]any)
		assert.Contains(t, check["description"], "`conflict.check_failed`")
		assert.Equal(t, tool.Hints{Destructive: true}, d.Hints)
		want, _ := contract.Def("change")
		assert.Equal(t, want.Output, d.Output)
	}
	assert.Contains(t, f.ok(t, "workspace", nil)["tools"], "change")
}

// A change that writes, creates, deletes and moves lands whole: its result
// says each path, sorted, with its kind and versions, a move as two
// entries, and the receipt; a mode is said by `executable`; a later edit
// knows what the change left, for `drifted`.
func TestAChangeLandsWhole(t *testing.T) {
	f := newFixture(t, nil)
	f.write(t, "a.txt", "a\n")
	f.write(t, "b.txt", "b\n")
	f.write(t, "c.txt", "c\n")
	res := f.ok(t, "change", ops(
		op("op", "write", "path", "a.txt", "content", "A\n", "version", v("a\n")),
		op("op", "write", "path", "bin/run.sh", "content", "echo\n", "executable", true),
		op("op", "delete", "path", "b.txt", "version", v("b\n")),
		op("op", "move", "path", "c.txt", "to", "d/c.txt", "version", v("c\n")),
	))
	assert.Equal(t, []any{
		map[string]any{"path": "a.txt", "op": "M", "before": v("a\n"), "after": v("A\n")},
		map[string]any{"path": "b.txt", "op": "D", "before": v("b\n"), "after": contract.Absent},
		map[string]any{"path": "bin/run.sh", "op": "A", "before": contract.Absent, "after": v("echo\n")},
		map[string]any{"path": "c.txt", "op": "R", "before": v("c\n"), "after": contract.Absent, "moved_to": "d/c.txt"},
		map[string]any{"path": "d/c.txt", "op": "R", "before": contract.Absent, "after": v("c\n")},
	}, res["files"])
	assert.NotEmpty(t, res["receipt"])
	assert.NotContains(t, res, "before_kept")
	assert.Equal(t, "A\n", f.onDisk(t, "a.txt"))
	assert.Equal(t, "c\n", f.onDisk(t, "d/c.txt"))
	assert.NoFileExists(t, filepath.Join(f.sp.Root, "b.txt"))
	fi, err := os.Stat(filepath.Join(f.sp.Root, "bin/run.sh"))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o755), fi.Mode().Perm())

	e := f.ok(t, "edit", map[string]any{"path": "a.txt", "edits": []any{map[string]any{"old": "A", "new": "AA"}}})
	assert.Equal(t, false, e["drifted"], "the change's version is what edit finds")
}

// A list whose last operation is refused changes nothing of the earlier;
// the refusal names the operation and its path, says nothing was changed,
// and for a version says the one the file is at.
func TestAChangeRefusedNamesItsOperationAndChangesNothing(t *testing.T) {
	f := newFixture(t, nil)
	f.write(t, "a.txt", "a\n")
	f.write(t, "b.txt", "b\n")
	f.write(t, "other.txt", "other\n")
	first := op("op", "write", "path", "a.txt", "content", "A\n", "version", v("a\n"))
	made := op("op", "write", "path", "new/n.txt", "content", "n\n")
	for _, c := range []struct {
		name  string
		last  map[string]any
		code  string
		field string
		now   string
	}{
		{"a delete with no version", op("op", "delete", "path", "b.txt"), contract.CodeVersionRequired, "operations[2].version", "b.txt is at version " + v("b\n")},
		{"a move with no version", op("op", "move", "path", "b.txt", "to", "c.txt"), contract.CodeVersionRequired, "operations[2].version", "b.txt is at version " + v("b\n")},
		{"an overwrite with no version", op("op", "write", "path", "b.txt", "content", "B\n"), contract.CodeVersionRequired, "operations[2].version", "b.txt is at version " + v("b\n")},
		{"a version that is not the file's", op("op", "delete", "path", "b.txt", "version", v("x\n")), contract.CodeVersion, "operations[2].version", "b.txt is at version " + v("b\n")},
		{"a create at a version", op("op", "write", "path", "c.txt", "content", "c\n", "version", v("x\n")), contract.CodeVersion, "operations[2].version", "nothing is at c.txt"},
		{"a move onto a file", op("op", "move", "path", "b.txt", "to", "other.txt", "version", v("b\n")), contract.CodeExists, "operations[2].to", "nothing was changed"},
		{"a delete of nothing", op("op", "delete", "path", "gone.txt", "version", v("x\n")), contract.CodeNoFile, "operations[2].path", ""},
		{"a path named twice", op("op", "delete", "path", "a.txt", "version", v("a\n")), contract.CodeParams, "operations[2].path", "nothing was changed"},
		{"a directory", op("op", "delete", "path", "new", "version", v("x\n")), contract.CodeParams, "operations[2].path", "nothing was changed"},
		{"a write without content", op("op", "write", "path", "c.txt"), contract.CodeParams, "operations[2].content", "nothing was changed"},
		{"a delete with content", op("op", "delete", "path", "b.txt", "version", v("b\n"), "content", "x"), contract.CodeParams, "operations[2].content", "nothing was changed"},
		{"a move without to", op("op", "move", "path", "b.txt", "version", v("b\n")), contract.CodeParams, "operations[2].to", "nothing was changed"},
		{"a path outside the root", op("op", "write", "path", "../out.txt", "content", "x\n"), contract.CodePath, "operations[2].path", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			if c.name == "a directory" {
				require.NoError(t, os.MkdirAll(filepath.Join(f.sp.Root, "new"), 0o755))
				defer os.Remove(filepath.Join(f.sp.Root, "new"))
				made = op("op", "write", "path", "made/n.txt", "content", "n\n")
				defer func() { made = op("op", "write", "path", "new/n.txt", "content", "n\n") }()
			}
			ref := f.refused(t, "change", ops(first, made, c.last), c.code)
			assert.Contains(t, ref.Reason, "operations[2] ("+c.last["op"].(string)+" "+c.last["path"].(string)+")")
			assert.Contains(t, ref.Reason+" "+ref.Now, "nothing was changed")
			assert.Equal(t, c.field, ref.Details["field"])
			assert.Contains(t, ref.Now, c.now)
			if c.code == contract.CodeVersion || c.code == contract.CodeVersionRequired {
				assert.Contains(t, ref.Next, "in operations[2]", "the call that works next names the operation")
			}
			assert.Equal(t, "a\n", f.onDisk(t, "a.txt"), "the earlier write was not made")
			assert.NoFileExists(t, filepath.Join(f.sp.Root, "new", "n.txt"))
			assert.NoFileExists(t, filepath.Join(f.sp.Root, "made", "n.txt"))
			assert.Equal(t, "b\n", f.onDisk(t, "b.txt"))
		})
	}
}

// A list past its bounds, an empty one, and a check are refused before
// anything is looked at.
func TestAChangeIsBounded(t *testing.T) {
	f := newFixture(t, nil)
	var many []map[string]any
	for i := range contract.ChangeOperations + 1 {
		many = append(many, op("op", "write", "path", "f"+strings.Repeat("x", i)+".txt", "content", "x\n"))
	}
	f.refused(t, "change", ops(many...), contract.CodeParams)
	f.refused(t, "change", map[string]any{"operations": []any{}}, contract.CodeParams)
	half := strings.Repeat("x", contract.ChangeBytes/2+1)
	ref := f.refused(t, "change", ops(op("op", "write", "path", "a.txt", "content", half), op("op", "write", "path", "b.txt", "content", half)), contract.CodeTooLarge)
	assert.Equal(t, "operations", ref.Details["field"])
	ref = f.refused(t, "change", map[string]any{"operations": []any{op("op", "write", "path", "a.txt", "content", "a\n")}, "check": map[string]any{"command": "true", "timeout": 600}}, contract.CodeParams)
	assert.Equal(t, "check.timeout", ref.Details["field"])
	assert.NoFileExists(t, filepath.Join(f.sp.Root, "a.txt"))
}

// A change sent again with its id is answered from its receipt, marked a
// repeat, and not made again; the same id with other operations is refused.
func TestAChangeSentAgainIsAnsweredFromItsReceipt(t *testing.T) {
	f := newFixture(t, nil)
	f.write(t, "a.txt", "a\n")
	args := ops(op("op", "move", "path", "a.txt", "to", "b.txt", "version", v("a\n")), op("op", "write", "path", "n.txt", "content", "n\n"))
	first, ref, repeated := f.callAs(t, "c-1", "change", args)
	require.Nil(t, ref, "%+v", ref)
	assert.False(t, repeated)
	again, ref, repeated := f.callAs(t, "c-1", "change", args)
	require.Nil(t, ref, "%+v", ref)
	assert.True(t, repeated)
	assert.Equal(t, first, again, "the first call's answer, said from its receipt")
	assert.Equal(t, "a\n", f.onDisk(t, "b.txt"))

	ref = f.callRefused(t, "c-1", "change", ops(op("op", "move", "path", "a.txt", "to", "b.txt", "version", v("a\n")), op("op", "write", "path", "n.txt", "content", "other\n")))
	assert.Contains(t, ref.Reason, "was used for another call: an earlier change with other arguments")
	assert.Equal(t, "n\n", f.onDisk(t, "n.txt"))
	assert.NoFileExists(t, filepath.Join(f.sp.Root, "a.txt"))
}

// change waits its turn in the tools' queue with the other changing tools.
func TestAChangeWaitsItsTurn(t *testing.T) {
	f := newFixture(t, func(*enginetest.Fixture) {})
	done := make(chan *tool.Refusal, 2)
	go func() {
		_, ref := f.call(t, "change", ops(op("op", "write", "path", "c.txt", "content", "c\n")))
		done <- ref
	}()
	go func() { _, ref := f.call(t, "write", map[string]any{"path": "w.txt", "content": "w\n"}); done <- ref }()
	assert.Nil(t, <-done)
	assert.Nil(t, <-done)
	assert.Equal(t, "c\n", f.onDisk(t, "c.txt"))
	assert.Equal(t, "w\n", f.onDisk(t, "w.txt"))
}

// A change of three operations whose second meets a file something else
// wrote, between the tools' look at it and the engine's lock, or between the
// engine's verification and its write, is refused naming that operation,
// and nothing of the list is changed.
func TestAChangeMeetingAWriteInBetweenNamesItsOperation(t *testing.T) {
	t.Parallel()
	list := func() map[string]any {
		return ops(
			op("op", "write", "path", "a.txt", "content", "A\n", "version", v("a\n")),
			op("op", "write", "path", "b.txt", "content", "B\n", "version", v("b\n")),
			op("op", "delete", "path", "c.txt", "version", v("c\n")),
		)
	}
	check := func(t *testing.T, f *fixture, reg *tool.Registry) {
		t.Helper()
		raw, _ := json.Marshal(list())
		_, ref := reg.Call(context.Background(), "change", raw)
		require.NotNil(t, ref)
		require.NoError(t, ref.Check())
		assert.Equal(t, contract.CodeVersion, ref.Code, "%+v", ref)
		assert.True(t, strings.HasPrefix(ref.Reason, "operations[1] (write b.txt): "), ref.Reason)
		assert.Equal(t, "operations[1].version", ref.Details["field"])
		assert.Contains(t, ref.Now, "nothing was changed")
		assert.Contains(t, ref.Now, "b.txt is at version "+v("by a command\n"))
		assert.Equal(t, "a\n", f.onDisk(t, "a.txt"))
		assert.Equal(t, "by a command\n", f.onDisk(t, "b.txt"))
		assert.Equal(t, "c\n", f.onDisk(t, "c.txt"))
	}
	seed := func(f *fixture) {
		f.write(t, "a.txt", "a\n")
		f.write(t, "b.txt", "b\n")
		f.write(t, "c.txt", "c\n")
	}
	t.Run("between the look and the lock", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, nil)
		seed(f)
		reg, err := toolset.NewLooked(toolset.Config{Engine: f.sp.Engine}, func(string) { f.write(t, "b.txt", "by a command\n") })
		require.NoError(t, err)
		check(t, f, reg)
	})
	t.Run("between the verification and the write", func(t *testing.T) {
		t.Parallel()
		var f *fixture
		f = newFixture(t, func(e *enginetest.Fixture) {
			e.Config.Verified = func([]string) { f.write(t, "b.txt", "by a command\n") }
		})
		seed(f)
		check(t, f, f.reg)
	})
}
