package toolset_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/contract"
	"github.com/loaapp/workspace/engine/enginetest"
	"github.com/loaapp/workspace/engine/state"
	"github.com/loaapp/workspace/engine/state/memory"
	"github.com/loaapp/workspace/tool"
	"github.com/loaapp/workspace/toolset"
)

// callAs calls a tool with an id of the caller's in the call, and answers
// its result or its refusal, and whether the answer was marked a repeat.
func (f *fixture) callAs(t *testing.T, id, name string, args map[string]any) (map[string]any, *tool.Refusal, bool) {
	t.Helper()
	return callAs(t, f.reg, id, name, args)
}

func callAs(t *testing.T, reg *tool.Registry, id, name string, args map[string]any) (map[string]any, *tool.Refusal, bool) {
	t.Helper()
	raw, _ := json.Marshal(args)
	c := &tool.Call{ID: id}
	out, ref := reg.Call(tool.WithCall(context.Background(), c), name, raw)
	if ref != nil {
		require.NoError(t, ref.Check(), "a refusal has its parts: %+v", ref)
		return nil, ref, c.Repeated()
	}
	var m map[string]any
	require.NoError(t, json.Unmarshal(out, &m), string(out))
	return m, nil, c.Repeated()
}

// A change whose content before is past what the workspace keeps says so in
// its own result, `before_kept` false, and the descriptions say what that
// means with the state's own bound; one within the bound says nothing of it.
func TestAChangeWhoseContentBeforeIsNotKeptSaysSo(t *testing.T) {
	f := newFixture(t, func(f *enginetest.Fixture) {
		f.NewState = func(testing.TB) state.State { return memory.NewKeeping(state.Retention{Receipts: 7, Bytes: 16}) }
	})
	for _, name := range []string{"write", "edit", "patch", "change"} {
		said := f.describes(t, name)
		assert.Contains(t, said, "`receipt` names what the change kept of the files before it (`before_kept` false: past 16 bytes, not kept)", name)
	}
	small := f.ok(t, "write", map[string]any{"path": "small.txt", "content": "0123456789\n"})
	assert.NotContains(t, small, "before_kept", "a file created has nothing before to keep")
	small = f.ok(t, "write", map[string]any{"path": "small.txt", "content": "short\n", "version": v("0123456789\n")})
	assert.NotContains(t, small, "before_kept", "eleven bytes before are kept")

	require.Greater(t, len(enginetest.CalcGo), 16)
	e := f.ok(t, "edit", map[string]any{"path": "calc.go", "edits": []any{map[string]any{"old": "a - b", "new": "a + b"}}})
	assert.Equal(t, false, e["before_kept"])
	assert.NotEmpty(t, e["receipt"], "the change has its receipt all the same")
	fixed := strings.Replace(enginetest.CalcGo, "a - b", "a + b", 1)
	w := f.ok(t, "write", map[string]any{"path": "calc.go", "content": "package calc\n", "version": v(fixed)})
	assert.Equal(t, false, w["before_kept"])

	// and the default bounds, as the default state keeps them
	g := newFixture(t, nil)
	assert.Contains(t, g.describes(t, "write"), "`before_kept` false: past 64 MiB, not kept")
}

// A write sent again with the id it carried is answered from its receipt:
// the first call's answer, marked a repeat, and nothing written again, even
// where the file has changed since and the write would now be refused.
func TestAWriteSentAgainIsAnsweredFromItsReceipt(t *testing.T) {
	f := newFixture(t, nil)
	args := map[string]any{"path": "notes.txt", "content": "one\n"}
	first, ref, repeated := f.callAs(t, "w-1", "write", args)
	require.Nil(t, ref, "%+v", ref)
	assert.False(t, repeated)
	f.ok(t, "edit", map[string]any{"path": "notes.txt", "edits": []any{map[string]any{"old": "one", "new": "two"}}})

	again, ref, repeated := f.callAs(t, "w-1", "write", args)
	require.Nil(t, ref, "%+v", ref)
	assert.True(t, repeated, "the answer is marked as a repeat")
	assert.Equal(t, first, again, "the first call's answer")
	assert.Equal(t, "two\n", f.onDisk(t, "notes.txt"), "and nothing was written again")

	// without an id the same call is new, and is held to the version rule
	f.refused(t, "write", args, contract.CodeVersionRequired)

	// the same id with other arguments is not the same call: another path,
	// other content, or the same with a mode said
	for _, other := range []map[string]any{
		{"path": "other.txt", "content": "one\n"},
		{"path": "notes.txt", "content": "three\n"},
		{"path": "notes.txt", "content": "one\n", "executable": false},
	} {
		ref = f.callRefused(t, "w-1", "write", other)
		assert.Contains(t, ref.Reason, "was used for another call: an earlier write with other arguments")
		assert.Equal(t, "_meta."+tool.MetaCall, ref.Details["field"])
		assert.Contains(t, ref.Now, "nothing was changed; receipt "+first["receipt"].(string))
	}
	assert.NoFileExists(t, f.sp.Root+"/other.txt")
	assert.Equal(t, "two\n", f.onDisk(t, "notes.txt"))

	// the same arguments spelled another way are the same call
	c := &tool.Call{ID: "w-1"}
	_, ref = f.reg.Call(tool.WithCall(context.Background(), c), "write", json.RawMessage(`{ "content" : "one\n",  "path":"notes.txt" }`))
	require.Nil(t, ref, "%+v", ref)
	assert.True(t, c.Repeated())

	// the mode the first call left is its answer's, said or kept
	run := map[string]any{"path": "run.sh", "content": "echo hi\n", "executable": true}
	made, ref, _ := f.callAs(t, "w-2", "write", run)
	require.Nil(t, ref)
	again, _, repeated = f.callAs(t, "w-2", "write", run)
	assert.True(t, repeated)
	assert.Equal(t, made, again)
	assert.Equal(t, true, again["executable"])
}

// An edit sent again is answered from its receipt: the file and its
// versions before and after, the receipt, and nothing it does not hold.
// The edit is not made twice, though its old string would match again.
func TestAnEditSentAgainIsNotMadeTwice(t *testing.T) {
	f := newFixture(t, nil)
	f.write(t, "n.txt", "a\n")
	args := map[string]any{"path": "n.txt", "edits": []any{map[string]any{"old": "a", "new": "aa"}}}
	first, ref, repeated := f.callAs(t, "e-1", "edit", args)
	require.Nil(t, ref, "%+v", ref)
	assert.False(t, repeated)
	assert.Equal(t, "aa\n", f.onDisk(t, "n.txt"))

	again, ref, repeated := f.callAs(t, "e-1", "edit", args)
	require.Nil(t, ref, "%+v", ref)
	assert.True(t, repeated)
	assert.Equal(t, "aa\n", f.onDisk(t, "n.txt"), "made once")
	assert.Equal(t, map[string]any{"path": "n.txt", "version": v("aa\n"), "receipt": first["receipt"],
		"files": []any{map[string]any{"path": "n.txt", "before": v("a\n"), "after": v("aa\n")}}}, again,
		"what the receipt holds; each edit's outcome and the region are not held, and are left out")

	ref = f.callRefused(t, "e-1", "edit", map[string]any{"path": "calc.go", "edits": []any{map[string]any{"old": "a - b", "new": "a + b"}}})
	assert.Contains(t, ref.Reason, "was used for another call: an earlier edit with other arguments")
	assert.Equal(t, enginetest.CalcGo, f.onDisk(t, "calc.go"))
	// the same path with other lines: only the hash of what was asked tells
	// it from the call sent again
	ref = f.callRefused(t, "e-1", "edit", map[string]any{"path": "n.txt", "edits": []any{map[string]any{"old": "aa", "new": "aaa"}}})
	assert.Contains(t, ref.Reason, "was used for another call: an earlier edit with other arguments")
	assert.Equal(t, "aa\n", f.onDisk(t, "n.txt"), "nothing was changed")

	// an id is one call of one tool: a write with the id an edit carried is
	// another call, and is made
	w, ref, repeated := f.callAs(t, "e-1", "write", map[string]any{"path": "fresh.txt", "content": "x\n"})
	require.Nil(t, ref, "%+v", ref)
	assert.False(t, repeated)
	assert.NotEqual(t, first["receipt"], w["receipt"])
}

// The id is on the receipt, so a call sent again after the engine's restart
// is answered from it, which is the case that matters most (§3.7).
func TestACallSentAgainAfterARestartIsAnsweredFromItsReceipt(t *testing.T) {
	f := newFixture(t, nil)
	f.write(t, "n.txt", "a\n")
	args := map[string]any{"path": "n.txt", "edits": []any{map[string]any{"old": "a", "new": "aa"}}}
	first, ref, _ := f.callAs(t, "e-9", "edit", args)
	require.Nil(t, ref, "%+v", ref)

	sp, err := f.Restart(t, "w1")
	require.NoError(t, err)
	reg, err := toolset.New(toolset.Config{Engine: sp.Engine})
	require.NoError(t, err)
	again, ref, repeated := callAs(t, reg, "e-9", "edit", args)
	require.Nil(t, ref, "%+v", ref)
	assert.True(t, repeated)
	assert.Equal(t, first["receipt"], again["receipt"])
	assert.Equal(t, "aa\n", f.onDisk(t, "n.txt"))
}

// A repeat of a change whose content before was not kept says so again.
func TestARepeatSaysWhatWasNotKept(t *testing.T) {
	f := newFixture(t, func(f *enginetest.Fixture) {
		f.NewState = func(testing.TB) state.State { return memory.NewKeeping(state.Retention{Bytes: 4}) }
	})
	args := map[string]any{"path": "calc.go", "content": "package calc\n", "version": v(enginetest.CalcGo)}
	first, ref, _ := f.callAs(t, "w-big", "write", args)
	require.Nil(t, ref, "%+v", ref)
	assert.Equal(t, false, first["before_kept"])
	again, _, repeated := f.callAs(t, "w-big", "write", args)
	assert.True(t, repeated)
	assert.Equal(t, first, again)
}

func (f *fixture) callRefused(t *testing.T, id, name string, args map[string]any) *tool.Refusal {
	t.Helper()
	m, ref, _ := f.callAs(t, id, name, args)
	require.NotNil(t, ref, "%s%v answered %v", name, args, m)
	assert.Equal(t, contract.CodeParams, ref.Code, "%+v", ref)
	return ref
}
