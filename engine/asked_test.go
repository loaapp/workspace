package engine_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/engine"
	"github.com/loaapp/workspace/engine/fault"
	"github.com/loaapp/workspace/engine/files"
	"github.com/loaapp/workspace/engine/sandbox"
)

// doRaw makes method on the workspace named name as the call callID with
// args exactly as given, so that a test can spell them as it likes.
func (f *gitFixture) doRaw(t testing.TB, name, callID, method, args string) reply {
	t.Helper()
	out, err := f.method(t, context.Background(), name, engine.Call{ID: callID}, method, json.RawMessage(args))
	require.NoError(t, err, method)
	var r reply
	require.NoError(t, json.Unmarshal(out, &r), string(out))
	return r
}

// with is args with the fields of more set over them.
func with(args map[string]any, more map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range args {
		out[k] = v
	}
	for k, v := range more {
		out[k] = v
	}
	return out
}

// sendAgain is one operation's case for the rule an id is held to: the
// arguments of its first call (with the fields an embedder adds beside
// them), the same arguments with their keys in another order, and the
// arguments that make it another call.
type sendAgain struct {
	name string
	op   string
	// prepare makes what the first call needs and answers its arguments.
	prepare func(t *testing.T, f *gitFixture, root string) map[string]any
	// reordered is first's arguments spelled with their keys in another order.
	reordered func(first map[string]any) string
	// others are first's arguments changed into another call's.
	others map[string]func(first map[string]any) map[string]any
}

func readShown(t *testing.T, f *gitFixture, path string) string {
	t.Helper()
	r := call(t, f, "read", map[string]any{"path": path})
	require.Nil(t, r.Error, "%+v", r.Error)
	return r.State.Shown[path]
}

// rawObject spells the pairs as a JSON object in the order given.
func rawObject(pairs ...any) string {
	b := []byte("{")
	for i := 0; i < len(pairs); i += 2 {
		if i > 0 {
			b = append(b, ',', ' ')
		}
		k, _ := json.Marshal(pairs[i])
		v, _ := json.Marshal(pairs[i+1])
		b = append(append(append(b, k...), ':'), v...)
	}
	return string(append(b, '}'))
}

func sendAgainCases() []sendAgain {
	return []sendAgain{{
		name: "write", op: engine.OpWrite,
		prepare: func(t *testing.T, f *gitFixture, root string) map[string]any {
			return map[string]any{"path": "notes.txt", "content": "one\n", "shown": ""}
		},
		reordered: func(a map[string]any) string {
			return rawObject("shown", a["shown"], "content", a["content"], "path", a["path"], "at", "h9")
		},
		others: map[string]func(map[string]any) map[string]any{
			"another shown": func(a map[string]any) map[string]any {
				return with(a, map[string]any{"shown": files.Hash([]byte("else\n"))})
			},
			"other content":   func(a map[string]any) map[string]any { return with(a, map[string]any{"content": "two\n"}) },
			"another path":    func(a map[string]any) map[string]any { return with(a, map[string]any{"path": "other.txt"}) },
			"a field it adds": func(a map[string]any) map[string]any { return with(a, map[string]any{"mode": "x"}) },
		},
	}, {
		name: "edit", op: engine.OpEdit,
		prepare: func(t *testing.T, f *gitFixture, root string) map[string]any {
			require.Nil(t, call(t, f, "write", map[string]any{"path": "e.txt", "content": "alpha\nbeta\n"}).Error)
			require.Nil(t, call(t, f, "write", map[string]any{"path": "other.txt", "content": "alpha\nbeta\n"}).Error)
			return map[string]any{"path": "e.txt", "old_string": "alpha", "new_string": "gamma", "shown": readShown(t, f, "e.txt")}
		},
		reordered: func(a map[string]any) string {
			return rawObject("shown", a["shown"], "new_string", a["new_string"], "path", a["path"], "old_string", a["old_string"])
		},
		others: map[string]func(map[string]any) map[string]any{
			"another shown": func(a map[string]any) map[string]any {
				return with(a, map[string]any{"shown": files.Hash([]byte("else\n"))})
			},
			"other content": func(a map[string]any) map[string]any { return with(a, map[string]any{"new_string": "delta"}) },
			"another path":  func(a map[string]any) map[string]any { return with(a, map[string]any{"path": "other.txt"}) },
		},
	}, {
		name: "edit with edits", op: engine.OpEdit,
		prepare: func(t *testing.T, f *gitFixture, root string) map[string]any {
			require.Nil(t, call(t, f, "write", map[string]any{"path": "m.txt", "content": "alpha\nbeta\n"}).Error)
			require.Nil(t, call(t, f, "write", map[string]any{"path": "other.txt", "content": "alpha\nbeta\n"}).Error)
			return map[string]any{"path": "m.txt", "shown": readShown(t, f, "m.txt"),
				"edits": []any{map[string]any{"old_string": "alpha", "new_string": "gamma"}, map[string]any{"old_string": "beta", "new_string": "delta"}}}
		},
		reordered: func(a map[string]any) string {
			return `{"edits": [{"new_string": "gamma", "old_string": "alpha"}, {"new_string": "delta", "old_string": "beta"}], "shown": "` + a["shown"].(string) + `", "path": "m.txt"}`
		},
		others: map[string]func(map[string]any) map[string]any{
			"another shown": func(a map[string]any) map[string]any {
				return with(a, map[string]any{"shown": files.Hash([]byte("else\n"))})
			},
			"other content": func(a map[string]any) map[string]any {
				return with(a, map[string]any{"edits": []any{map[string]any{"old_string": "alpha", "new_string": "omega"}}})
			},
			"another path": func(a map[string]any) map[string]any { return with(a, map[string]any{"path": "other.txt"}) },
		},
	}, {
		name: "patch", op: engine.OpPatch,
		prepare: func(t *testing.T, f *gitFixture, root string) map[string]any {
			return map[string]any{"patch": "*** Begin Patch\n*** Add File: p.txt\n+p\n*** End Patch\n"}
		},
		reordered: func(a map[string]any) string {
			return rawObject("timeout", 5, "patch", a["patch"], "call", "c9")
		},
		others: map[string]func(map[string]any) map[string]any{
			"a shown": func(a map[string]any) map[string]any {
				return with(a, map[string]any{"shown": files.Hash([]byte("else\n"))})
			},
			"other content": func(a map[string]any) map[string]any {
				return with(a, map[string]any{"patch": "*** Begin Patch\n*** Add File: p.txt\n+q\n*** End Patch\n"})
			},
			"another path": func(a map[string]any) map[string]any {
				return with(a, map[string]any{"patch": "*** Begin Patch\n*** Add File: other.txt\n+p\n*** End Patch\n"})
			},
		},
	}}
}

// treeImage is every file under root but .git, by its path, with its content.
func treeImage(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	require.NoError(t, filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == ".git" {
				return filepath.SkipDir
			}
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		out[rel] = string(b)
		return nil
	}))
	return out
}

// The engine's own changing operations hold an id to its arguments, as the
// contract's tools do (docs/workspace-1.md §3.7): the same id with the same
// arguments, however spelled and whatever an embedder adds beside them
// (engine.UnaskedFields), is answered as the repeat, with the fact of the
// change marked as a repeat's, and the change is made once; the same id with other arguments (shown among them) is refused,
// req.invalid.params, and nothing is changed.
func TestAnIDNamesOneCallWithItsArguments(t *testing.T) {
	for _, c := range sendAgainCases() {
		t.Run(c.name, func(t *testing.T) {
			f := newGitFixture(t)
			require.Nil(t, call(t, f, "open", map[string]any{}).Error)
			sp := f.Space("p.w1")
			first := c.prepare(t, f, sp.Root)
			added := map[string]any{"at": "h1", "call": "c1", "asker": "a1", "confirm": false, "timeout": 10}
			made := f.do(t, "p.w1", "id-1", c.op, with(first, added))
			require.Nil(t, made.Error, "%+v", made.Error)
			after := treeImage(t, sp.Root)
			receipts := func() int {
				all, err := sp.State.ListReceipts(context.Background())
				require.NoError(t, err)
				return len(all)
			}
			kept := receipts()

			repeats := map[string]reply{
				"the same arguments":    f.do(t, "p.w1", "id-1", c.op, with(first, added)),
				"without what it adds":  f.do(t, "p.w1", "id-1", c.op, first),
				"keys in another order": f.doRaw(t, "p.w1", "id-1", c.op, c.reordered(first)),
			}
			for _, name := range engine.UnaskedFields {
				repeats["another "+name] = f.do(t, "p.w1", "id-1", c.op, with(first, map[string]any{name: "other-" + name}))
			}
			for name, r := range repeats {
				require.Nil(t, r.Error, "%s: %+v", name, r.Error)
				assert.Contains(t, r.text(t), "a repeated call", name)
				// the repeat makes no change, and carries the fact of the
				// change its call made, marked as a repeat's
				// (TestARepeatCarriesTheFactOfTheChange)
				facts := r.Facts
				if r.Fact != nil {
					facts = append(facts, *r.Fact)
				}
				require.NotEmpty(t, facts, name)
				for _, fact := range facts {
					assert.JSONEq(t, "true", string(fact.Body["repeated"]), name)
				}
			}
			assert.Equal(t, after, treeImage(t, sp.Root), "the change was made once")
			assert.Equal(t, kept, receipts())

			for name, other := range c.others {
				r := f.do(t, "p.w1", "id-1", c.op, other(first))
				require.NotNil(t, r.Error, "%s: refused", name)
				assert.Equal(t, files.CodeOtherCall, r.Error.Code, name)
				assert.Contains(t, r.Error.Reason, "was used for another call, with other arguments", name)
				assert.Contains(t, r.Error.Reason, "nothing was changed", name)
				assert.Equal(t, after, treeImage(t, sp.Root), "%s: nothing changed", name)
				assert.Equal(t, kept, receipts(), name)
			}
		})
	}
}

// To a caller of Do the same id with other arguments is a fault it can read,
// files.OtherCall, req.invalid.params, not to be retried; Refusal and Method
// say it as a refusal the asker reads, not as the node's failure.
func TestAnotherCallUnderAnIDIsARefusalToDoAndMethod(t *testing.T) {
	f := newGitFixture(t)
	require.Nil(t, call(t, f, "open", map[string]any{}).Error)
	e := f.Space("p.w1").Engine
	ctx := context.Background()
	_, err := e.Do(ctx, engine.Call{ID: "d-1"}, engine.OpWrite, mustRaw(map[string]any{"path": "d.txt", "content": "one\n"}))
	require.NoError(t, err)

	_, err = e.Do(ctx, engine.Call{ID: "d-1"}, engine.OpWrite, mustRaw(map[string]any{"path": "d.txt", "content": "two\n"}))
	var other *files.OtherCall
	require.True(t, errors.As(err, &other), "%v", err)
	fe := fault.As(err)
	require.NotNil(t, fe)
	assert.Equal(t, files.CodeOtherCall, fe.Code)
	assert.False(t, fe.Retryable)

	refused, err := engine.Refusal(err)
	require.NoError(t, err, "a refusal, not the node's failure")
	require.NotNil(t, refused.Error)
	assert.Equal(t, files.CodeOtherCall, refused.Error.Code)

	raw, err := e.Method(ctx, engine.Call{ID: "d-1"}, engine.OpWrite, mustRaw(map[string]any{"path": "d.txt", "content": "two\n"}))
	require.NoError(t, err)
	var r reply
	require.NoError(t, json.Unmarshal(raw, &r))
	require.NotNil(t, r.Error)
	assert.Equal(t, files.CodeOtherCall, r.Error.Code)
	assert.Contains(t, r.Error.Reason, "was used for another call, with other arguments")
	b, err := os.ReadFile(filepath.Join(f.Space("p.w1").Root, "d.txt"))
	require.NoError(t, err)
	assert.Equal(t, "one\n", string(b))
}

// A receipt made before the engine's operations kept what a call asked (no
// hash) cannot be told to be the same call as one that sends a hash: it is
// refused, on the safe side, as the contract's tools refuse it.
func TestAnIDWhoseReceiptKeptNoHashIsRefused(t *testing.T) {
	f := newGitFixture(t)
	require.Nil(t, call(t, f, "open", map[string]any{}).Error)
	sp := f.Space("p.w1")
	tree, err := sp.Engine.Files()
	require.NoError(t, err)
	_, err = tree.Write(context.Background(), files.WriteArgs{Path: "old.txt", Content: "one\n", Call: "old-1"})
	require.NoError(t, err)
	r, ok, err := sp.State.ReceiptByCall(context.Background(), "old-1")
	require.NoError(t, err)
	require.True(t, ok)
	require.Empty(t, r.Asked, "a receipt as one was made before the hash was kept")

	again := f.do(t, "p.w1", "old-1", engine.OpWrite, map[string]any{"path": "old.txt", "content": "one\n"})
	require.NotNil(t, again.Error)
	assert.Equal(t, files.CodeOtherCall, again.Error.Code)
	assert.Contains(t, again.Error.Reason, "before receipts kept what a call asked")
}

// A change that carries no id is not held to one: each is its own call.
func TestAChangeWithNoIDIsEachItsOwnCall(t *testing.T) {
	f := newGitFixture(t)
	require.Nil(t, call(t, f, "open", map[string]any{}).Error)
	sp := f.Space("p.w1")
	require.Nil(t, f.do(t, "p.w1", "", engine.OpWrite, map[string]any{"path": "n.txt", "content": "one\n"}).Error)
	second := f.do(t, "p.w1", "", engine.OpWrite, map[string]any{"path": "n.txt", "content": "two\n", "shown": files.Hash([]byte("one\n"))})
	require.Nil(t, second.Error, "%+v", second.Error)
	assert.NotContains(t, second.text(t), "a repeated call")
	b, err := os.ReadFile(filepath.Join(sp.Root, "n.txt"))
	require.NoError(t, err)
	assert.Equal(t, "two\n", string(b))
}

// The process operation is not held to an id's arguments: a wait sends one
// id with other arguments by design (an ask, a watch, another ask), and each
// is answered on its own.
func TestTheProcessOperationTakesOneIDWithOtherArguments(t *testing.T) {
	f := newProcFixture(t)
	openShell(t, f.shellFixture, "p.bg", sandbox.None)
	id, _ := f.start(t, "sleep 60")
	f.event(t, engine.EventStarted, id)
	asks := []map[string]any{
		{"action": "wait", "id": id, "until": "exit", "call": "c1", "at": "h1"},
		{"action": "watch", "id": id, "name": "ready", "pattern": "^ready$", "call": "c1", "at": "h2"},
		{"action": "wait", "id": id, "until": "output", "name": "ready", "call": "c1", "at": "h3"},
		{"action": "list"},
		{"action": "output", "id": id},
		{"action": "kill", "id": id},
	}
	for _, a := range asks {
		r := f.do(t, "p.bg", "wait-1", engine.OpProcess, a)
		require.Nil(t, r.Error, "%v: %+v", a, r.Error)
	}
	ended := f.event(t, engine.EventExited, id)
	assert.Equal(t, engine.ProcessKilled, ended.State)
}
