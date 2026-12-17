package toolset_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/contract"
	"github.com/loaapp/workspace/tool"
)

// patchOf is a patch of the lines given, between its begin and end.
func patchOf(lines ...string) string {
	return "*** Begin Patch\n" + strings.Join(lines, "\n") + "\n*** End Patch\n"
}

// patch is listed with the contract's definition, its description says what
// a model needs to write one and to read its result within the limit, and
// `check` says at its own front that it is not offered here.
func TestPatchIsListedAndSaysWhatItDoes(t *testing.T) {
	f := newFixture(t, nil)
	said := f.describes(t, "patch")
	for _, want := range []string{"*** Begin Patch", "*** Add File: <path>", "*** Delete File: <path>", "*** Update File: <path>", "*** Move to: <path>", "*** End of File", "*** End Patch",
		"no version", "Name each file once", "64 KiB", "looks applied already", "`op` (A, M, D, R moved)", "`moved_to`", "`receipt`", "`before_kept` false",
		"Calls sent together are made in the order received."} {
		assert.Contains(t, said, want)
	}
	for _, d := range f.reg.Defs() {
		switch d.Name {
		case "patch":
			check := d.Input["properties"].(map[string]any)["check"].(map[string]any)
			assert.True(t, strings.HasSuffix(check["description"].(string), "as change's `check` says."))
			assert.Equal(t, tool.Hints{Destructive: true}, d.Hints)
			want, _ := contract.Def("patch")
			assert.Equal(t, want.Output, d.Output)
		case "write", "edit", "change":
			// the four share what they say of the queue; what busy means, how
			// many may wait and how long is said by the refusal
			assert.Contains(t, d.Description, "Calls sent together are made in the order received.", d.Name)
			assert.NotContains(t, d.Description, "unavailable.busy", d.Name)
			assert.NotContains(t, d.Description, "64 calls", d.Name)
		}
	}
	assert.Contains(t, f.ok(t, "workspace", nil)["tools"], "patch")
}

// A patch that adds, updates, deletes and moves lands whole, and its result
// names each path with its kind and its versions, sorted by path: a move as
// the path it left, saying where it went, and the path it went to.
func TestAPatchLandsWholeAndSaysEachFile(t *testing.T) {
	f := newFixture(t, nil)
	f.write(t, "a.txt", "one\ntwo\n")
	f.write(t, "b.txt", "bee\n")
	f.write(t, "c.txt", "sea\nside\n")
	r := f.ok(t, "patch", map[string]any{"patch": patchOf(
		"*** Add File: new/n.txt", "+fresh",
		"*** Update File: a.txt", " one", "-two", "+2",
		"*** Delete File: b.txt",
		"*** Update File: c.txt", "*** Move to: moved/c.txt", "@@", " sea", "-side", "+shore")})
	assert.Equal(t, []any{
		map[string]any{"path": "a.txt", "op": "M", "before": v("one\ntwo\n"), "after": v("one\n2\n")},
		map[string]any{"path": "b.txt", "op": "D", "before": v("bee\n"), "after": "absent"},
		map[string]any{"path": "c.txt", "op": "R", "before": v("sea\nside\n"), "after": "absent", "moved_to": "moved/c.txt"},
		map[string]any{"path": "moved/c.txt", "op": "R", "before": "absent", "after": v("sea\nshore\n")},
		map[string]any{"path": "new/n.txt", "op": "A", "before": "absent", "after": v("fresh\n")},
	}, r["files"])
	assert.NotEmpty(t, r["receipt"])
	assert.NotContains(t, r, "before_kept")
	assert.Equal(t, "one\n2\n", f.onDisk(t, "a.txt"))
	assert.NoFileExists(t, filepath.Join(f.sp.Root, "b.txt"))
	assert.NoFileExists(t, filepath.Join(f.sp.Root, "c.txt"))
	assert.Equal(t, "sea\nshore\n", f.onDisk(t, "moved/c.txt"))
	assert.Equal(t, "fresh\n", f.onDisk(t, "new/n.txt"))

	// a file the patch changed is one the changing tools changed: an edit
	// after it has not drifted
	e := f.ok(t, "edit", map[string]any{"path": "a.txt", "edits": []any{map[string]any{"old": "one", "new": "1"}}})
	assert.Equal(t, false, e["drifted"])
}

// What a patch is refused for, each in the contract's code with nothing
// changed: a patch that does not parse, a file named twice, a hunk that is
// not found, an add onto a file that exists, a move onto one, a patch that
// looks applied already, a check, and a patch past the bound.
func TestAPatchIsRefusedWithNothingChanged(t *testing.T) {
	f := newFixture(t, nil)
	f.write(t, "a.txt", "one\ntwo\n")
	f.write(t, "b.txt", "bee\n")
	was := map[string]string{"a.txt": f.onDisk(t, "a.txt"), "b.txt": f.onDisk(t, "b.txt"), "calc.go": f.onDisk(t, "calc.go")}
	unchanged := func(why string) {
		t.Helper()
		for p, c := range was {
			assert.Equal(t, c, f.onDisk(t, p), "%s: %s is as it was", why, p)
		}
		assert.NoFileExists(t, filepath.Join(f.sp.Root, "n.txt"), why)
	}

	ref := f.refused(t, "patch", map[string]any{"patch": "*** Update File: a.txt\n-one\n+1\n"}, contract.CodePatch)
	assert.Contains(t, ref.Reason, "'*** Begin Patch'")
	assert.Equal(t, "nothing was changed", ref.Now)
	unchanged("unparsed")

	ref = f.refused(t, "patch", map[string]any{"patch": patchOf("*** Update File: a.txt", "-one", "+1", "*** Delete File: ./a.txt")}, contract.CodePatch)
	assert.Contains(t, ref.Reason, "a.txt is named by two hunks")
	unchanged("named twice")

	ref = f.refused(t, "patch", map[string]any{"patch": patchOf("*** Add File: n.txt", "+n", "*** Update File: a.txt", "-three", "+3")}, contract.CodePatchVerification)
	assert.Contains(t, ref.Reason, "Failed to find expected lines in a.txt")
	assert.Equal(t, "read the files the patch touches, then send a patch made against what they hold now", ref.Next)
	unchanged("a hunk not found")

	f.refused(t, "patch", map[string]any{"patch": patchOf("*** Add File: b.txt", "+other")}, contract.CodePatchVerification)
	unchanged("an add onto a file")

	ref = f.refused(t, "patch", map[string]any{"patch": patchOf("*** Update File: a.txt", "*** Move to: b.txt")}, contract.CodeExists)
	assert.Equal(t, "move the file to a path where nothing is, or delete what is there with a patch of its own first", ref.Next)
	unchanged("a move onto a file")

	ref = f.refused(t, "patch", map[string]any{"patch": patchOf("*** Update File: a.txt", "-one", "+1"), "check": map[string]any{"command": "exit 1"}}, contract.CodeCheckFailed)
	assert.Equal(t, tool.RetryNo, ref.Retry)
	unchanged("a check that failed")

	ref = f.refused(t, "patch", map[string]any{"patch": patchOf("*** Add File: n.txt", "+"+strings.Repeat("x", contract.TextBytes))}, contract.CodeTooLarge)
	assert.Equal(t, "patch", ref.Details["field"])
	unchanged("past the bound")

	// applied, then sent again with no id: it looks applied, which is no
	// success, and the refusal says so and what to do
	applied := patchOf("*** Update File: a.txt", " one", "-two", "+2", "*** Add File: n.txt", "+n")
	f.ok(t, "patch", map[string]any{"patch": applied})
	ref = f.refused(t, "patch", map[string]any{"patch": applied}, contract.CodePatchVerification)
	assert.Contains(t, ref.Reason, "looks applied already")
	assert.Equal(t, "nothing was changed", ref.Now)
	assert.Equal(t, "read the files the patch names; if they are as you want them, the change is made, and no patch is needed", ref.Next)
}

// A patch sent again with the id it carried is answered from its receipt:
// the first call's files, receipt and all, marked a repeat, and nothing done
// again, though the files have changed since. The same id with any other
// patch is another call, and is refused: other paths, other kinds of
// change, an add of other content, and the same paths and kinds with other
// lines, which only the hash of the call's arguments on the receipt tells.
func TestAPatchSentAgainIsAnsweredFromItsReceipt(t *testing.T) {
	f := newFixture(t, nil)
	f.write(t, "a.txt", "one\ntwo\n")
	f.write(t, "b.txt", "bee\n")
	p := patchOf("*** Update File: a.txt", " one", "-two", "+2", "*** Update File: b.txt", "*** Move to: c.txt", "*** Add File: n.txt", "+n")
	first, ref, repeated := f.callAs(t, "p-1", "patch", map[string]any{"patch": p})
	require.Nil(t, ref, "%+v", ref)
	assert.False(t, repeated)
	f.ok(t, "edit", map[string]any{"path": "a.txt", "edits": []any{map[string]any{"old": "2", "new": "two again"}}})

	again, ref, repeated := f.callAs(t, "p-1", "patch", map[string]any{"patch": p})
	require.Nil(t, ref, "%+v", ref)
	assert.True(t, repeated, "marked as a repeat")
	assert.Equal(t, first, again, "the first call's answer, said from its receipt")
	assert.Equal(t, "one\ntwo again\n", f.onDisk(t, "a.txt"), "and nothing done again")

	for why, other := range map[string]string{
		"other paths":             patchOf("*** Update File: a.txt", "-one", "+1"),
		"a delete and an add":     patchOf("*** Update File: a.txt", " one", "-two", "+2", "*** Delete File: b.txt", "*** Add File: c.txt", "+c", "*** Add File: n.txt", "+n"),
		"an add of other content": patchOf("*** Update File: a.txt", " one", "-two", "+2", "*** Update File: b.txt", "*** Move to: c.txt", "*** Add File: n.txt", "+other"),
		"other lines":             patchOf("*** Update File: a.txt", " one", "-two", "+TWO", "*** Update File: b.txt", "*** Move to: c.txt", "*** Add File: n.txt", "+n"),
	} {
		ref = f.callRefused(t, "p-1", "patch", map[string]any{"patch": other})
		assert.Contains(t, ref.Reason, "was used for another call: an earlier patch with other arguments", why)
		assert.Contains(t, ref.Now, "nothing was changed; receipt "+first["receipt"].(string), why)
		assert.Equal(t, "_meta."+tool.MetaCall, ref.Details["field"], why)
	}
	assert.Equal(t, "one\ntwo again\n", f.onDisk(t, "a.txt"), "nothing was changed")
	assert.Equal(t, "n\n", f.onDisk(t, "n.txt"))
}

// The queue holds a patch as it holds write and edit: sent together, the
// three are made in turn, and none is refused busy.
func TestAPatchWaitsItsTurnWithWriteAndEdit(t *testing.T) {
	f := newFixture(t, nil)
	f.write(t, "a.txt", "a\n")
	done := make(chan *tool.Refusal, 3)
	call := func(name string, args map[string]any) {
		raw, _ := json.Marshal(args)
		_, ref := f.reg.Call(context.Background(), name, raw)
		done <- ref
	}
	go call("patch", map[string]any{"patch": patchOf("*** Add File: p.txt", "+p")})
	go call("write", map[string]any{"path": "w.txt", "content": "w\n"})
	go call("edit", map[string]any{"path": "a.txt", "edits": []any{map[string]any{"old": "a", "new": "A"}}})
	for range 3 {
		assert.Nil(t, <-done)
	}
	assert.Equal(t, "p\n", f.onDisk(t, "p.txt"))
	assert.Equal(t, "w\n", f.onDisk(t, "w.txt"))
	assert.Equal(t, "A\n", f.onDisk(t, "a.txt"))
}
