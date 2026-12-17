package engine_test

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/engine/state"
	"github.com/loaapp/workspace/engine/state/memory"
)

// factBody is one fact of a reply, its kind and its body.
type factBody struct {
	kind string
	body map[string]json.RawMessage
}

// factsOf are a reply's facts, Fact first, by the path each names.
func factsOf(t *testing.T, r reply) map[string]factBody {
	t.Helper()
	out := map[string]factBody{}
	add := func(kind string, body map[string]json.RawMessage) {
		var path string
		require.NoError(t, json.Unmarshal(body["path"], &path))
		out[path] = factBody{kind: kind, body: body}
	}
	if r.Fact != nil {
		add(r.Fact.Kind, r.Fact.Body)
	}
	for _, f := range r.Facts {
		add(f.Kind, f.Body)
	}
	return out
}

// sameFact holds a repeat's fact to the first answer's: the same kind, the
// same path, versions, `created`, bytes and lines where the first had them,
// the move's and the operation's fields, `repeated` true, and nothing the
// first did not have but `repeated` and the word that there is no diff.
// withDiff says the diff can be had, and is then the first's, capped the
// same way; otherwise there is none, and the fact says so.
func sameFact(t *testing.T, name string, first, again factBody, withDiff bool) {
	t.Helper()
	assert.Equal(t, first.kind, again.kind, name)
	assert.JSONEq(t, "true", string(again.body["repeated"]), "%s: the fact is of a repeated call", name)
	for k := range again.body {
		if k == "repeated" || k == "diff_unavailable" {
			continue
		}
		_, ok := first.body[k]
		assert.True(t, ok, "%s: the repeat's fact holds %s, which the first did not", name, k)
	}
	for _, k := range []string{"path", "before", "after", "created", "bytes", "lines", "op", "from", "via"} {
		if v, ok := first.body[k]; ok {
			require.Contains(t, again.body, k, "%s", name)
			assert.JSONEq(t, string(v), string(again.body[k]), "%s: %s", name, k)
		}
	}
	if withDiff {
		for _, k := range []string{"diff", "added", "removed"} {
			require.Contains(t, again.body, k, "%s", name)
			assert.JSONEq(t, string(first.body[k]), string(again.body[k]), "%s: %s", name, k)
		}
		assert.NotContains(t, again.body, "diff_unavailable", name)
		return
	}
	for _, k := range []string{"diff", "added", "removed", "diff_truncated", "diff_ref"} {
		assert.NotContains(t, again.body, k, "%s: no diff that cannot be had", name)
	}
	assert.JSONEq(t, "true", string(again.body["diff_unavailable"]), "%s: and it says so", name)
}

// A write, an edit of either form or a patch answered as a repeat (its id
// made its change already) carries the fact of the change its receipt
// records, so that an embedder whose record of the first answer was lost
// still has the change in its record: the same paths, versions and
// `created` as the first answer's, a patch's move said as the first said
// it, the diff where the content before is kept and the content after can
// be had truthfully (the call's own for a write, the file as it is now for
// an edit or a patch while it is still at the version the change left), and
// `repeated` true, for an embedder that holds the first fact too.
func TestARepeatCarriesTheFactOfTheChange(t *testing.T) {
	f := newGitFixture(t)
	require.Nil(t, call(t, f, "open", map[string]any{}).Error)
	twice := func(id, op string, args map[string]any) (reply, reply) {
		first := f.do(t, "p.w1", id, op, args)
		require.Nil(t, first.Error, "%+v", first.Error)
		again := f.do(t, "p.w1", id, op, args)
		require.Nil(t, again.Error, "%+v", again.Error)
		require.Contains(t, again.text(t), "a repeated call")
		return first, again
	}

	first, again := twice("id-new", "write", map[string]any{"path": "new.txt", "content": "one\ntwo\n", "shown": ""})
	sameFact(t, "write of a new file", factsOf(t, first)["new.txt"], factsOf(t, again)["new.txt"], true)
	assert.JSONEq(t, "true", string(factsOf(t, again)["new.txt"].body["created"]))

	first, again = twice("id-over", "write", map[string]any{"path": "calc.go", "content": "package calc\n", "shown": readShown(t, f, "calc.go")})
	sameFact(t, "write over a file", factsOf(t, first)["calc.go"], factsOf(t, again)["calc.go"], true)

	require.Nil(t, call(t, f, "write", map[string]any{"path": "e.txt", "content": "alpha\nbeta\n"}).Error)
	first, again = twice("id-edit", "edit", map[string]any{"path": "e.txt", "old_string": "alpha", "new_string": "gamma", "shown": readShown(t, f, "e.txt")})
	sameFact(t, "edit", factsOf(t, first)["e.txt"], factsOf(t, again)["e.txt"], true)

	require.Nil(t, call(t, f, "write", map[string]any{"path": "m.txt", "content": "alpha\nbeta\n"}).Error)
	multi := map[string]any{"path": "m.txt", "shown": readShown(t, f, "m.txt"),
		"edits": []any{map[string]any{"old_string": "alpha", "new_string": "gamma"}, map[string]any{"old_string": "beta", "new_string": "delta"}}}
	first, again = twice("id-edits", "edit", multi)
	sameFact(t, "edit with edits", factsOf(t, first)["m.txt"], factsOf(t, again)["m.txt"], true)

	for p, c := range map[string]string{"a.txt": "a\n", "b.txt": "b\nb2\n", "d.txt": "d\n"} {
		require.Nil(t, call(t, f, "write", map[string]any{"path": p, "content": c}).Error)
	}
	patch := "*** Begin Patch\n*** Update File: a.txt\n@@\n-a\n+A\n*** Update File: b.txt\n*** Move to: moved/b.txt\n@@\n b\n-b2\n+B2\n*** Add File: c.txt\n+c\n*** Delete File: d.txt\n*** End Patch\n"
	first, again = twice("id-patch", "patch", map[string]any{"patch": patch})
	firsts, agains := factsOf(t, first), factsOf(t, again)
	require.Len(t, firsts, 4)
	assert.Len(t, agains, 4, "one fact per file, as the first answer has")
	for _, p := range []string{"a.txt", "moved/b.txt", "c.txt", "d.txt"} {
		require.Contains(t, agains, p, "the repeat says %s", p)
		sameFact(t, "patch's "+p, firsts[p], agains[p], true)
	}
	assert.JSONEq(t, `"b.txt"`, string(agains["moved/b.txt"].body["from"]), "the move said as the first says it")

}

// A repeat whose content the change left is no longer the file's, or whose
// receipt no longer keeps the content before (a small retention), carries
// the fact without a diff, and says so; bytes and lines a write's call
// gives are still said.
func TestARepeatWhoseContentCannotBeHadCarriesNoDiff(t *testing.T) {
	f := newGitFixture(t)
	f.NewState = func(testing.TB) state.State { return memory.NewKeeping(state.Retention{Bytes: 1}) }
	require.Nil(t, call(t, f, "open", map[string]any{}).Error)
	args := map[string]any{"path": "calc.go", "content": "package calc\n", "shown": readShown(t, f, "calc.go")}
	first := f.do(t, "p.w1", "id-over", "write", args)
	require.Nil(t, first.Error)
	again := f.do(t, "p.w1", "id-over", "write", args)
	require.Nil(t, again.Error)
	sameFact(t, "write whose content before was not kept", factsOf(t, first)["calc.go"], factsOf(t, again)["calc.go"], false)
	assert.JSONEq(t, string(factsOf(t, first)["calc.go"].body["bytes"]), string(factsOf(t, again)["calc.go"].body["bytes"]))

	g := newGitFixture(t)
	require.Nil(t, call(t, g, "open", map[string]any{}).Error)
	require.Nil(t, call(t, g, "write", map[string]any{"path": "e.txt", "content": "alpha\nbeta\n"}).Error)
	edit := map[string]any{"path": "e.txt", "old_string": "alpha", "new_string": "gamma", "shown": readShown(t, g, "e.txt")}
	efirst := g.do(t, "p.w1", "id-edit", "edit", edit)
	require.Nil(t, efirst.Error)
	require.Nil(t, call(t, g, "write", map[string]any{"path": "e.txt", "content": "changed since\n", "shown": readShown(t, g, "e.txt")}).Error)
	eagain := g.do(t, "p.w1", "id-edit", "edit", edit)
	require.Nil(t, eagain.Error)
	sameFact(t, "edit whose file changed since", factsOf(t, efirst)["e.txt"], factsOf(t, eagain)["e.txt"], false)
}
