package toolset_test

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/engine/enginetest"
	"github.com/loaapp/workspace/engine/state"
	"github.com/loaapp/workspace/engine/state/memory"
	"github.com/loaapp/workspace/tool"
	"github.com/loaapp/workspace/toolset"
)

// looked is a state that counts the looks up of a call's receipt and, once
// asked to, runs between a look up and its answer what the test hands it:
// another caller's change made under the same id after the look found
// nothing.
type looked struct {
	*held
	mu      sync.Mutex
	looks   int
	between func(call string)
}

func (l *looked) ReceiptByCall(ctx context.Context, call string) (state.Receipt, bool, error) {
	r, ok, err := l.held.ReceiptByCall(ctx, call)
	l.mu.Lock()
	l.looks++
	between := l.between
	l.between = nil
	l.mu.Unlock()
	if between != nil {
		between(call)
	}
	return r, ok, err
}

func (l *looked) count() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.looks
}

// Two calls of write with one id, sent through one server's tools, never
// reach the engine together: the second waits in the tools' queue while the
// first is inside the engine's change, and once it has the turn its own look
// finds the first's receipt. It is answered as the repeat, and the change is
// made once.
func TestTwoCallsWithOneIdAreHeldApartByTheQueue(t *testing.T) {
	st := &looked{held: &held{State: memory.New()}}
	joined := make(chan int, 4)
	f := newFixture(t, func(f *enginetest.Fixture) { f.NewState = func(testing.TB) state.State { return st } })
	reg, err := toolset.NewJoined(toolset.Config{Engine: f.sp.Engine}, func(n int) { joined <- n })
	require.NoError(t, err)

	st.entered, st.release = make(chan struct{}), make(chan struct{})
	entered := st.entered
	args, _ := json.Marshal(map[string]any{"path": "once.txt", "content": "once\n"})
	type answer struct {
		out      json.RawMessage
		ref      *tool.Refusal
		repeated bool
	}
	send := func(done chan<- answer) {
		c := &tool.Call{ID: "same"}
		out, ref := reg.Call(tool.WithCall(context.Background(), c), "write", args)
		done <- answer{out, ref, c.Repeated()}
	}
	first, second := make(chan answer, 1), make(chan answer, 1)
	go send(first)
	<-entered // the first is inside the engine's change, its receipt begun
	go send(second)
	require.Equal(t, 1, <-joined, "the second waits in the queue behind the first")
	assert.Equal(t, 2, st.count(), "the first's look and the engine's own; the second has not looked")
	close(st.release)

	a, b := <-first, <-second
	require.Nil(t, a.ref, "%+v", a.ref)
	require.Nil(t, b.ref, "%+v", b.ref)
	assert.False(t, a.repeated)
	assert.True(t, b.repeated, "the second is the repeat")
	assert.JSONEq(t, string(a.out), string(b.out), "answered as the first was")
	assert.Equal(t, 3, st.count(), "the second's own look found the receipt: it never reached the engine")
	all, err := st.ListReceipts(context.Background())
	require.NoError(t, err)
	assert.Len(t, all, 1, "the change was made once")
}

// The engine itself answers a repeat when a change under the same recorded
// id is made between the tools' look and their change: two servers of
// tools over one engine, each with its own queue, as an embedder may build,
// are sent the same call with one id, the second made whole while the first
// has looked and found nothing. The first reaches the engine, which answers
// that the call made its change already (files.Repeated), and the tools
// answer it as the repeat: the second's answer, and the change made once.
//
// For edit and patch the look is the look up of the call's receipt, and the
// other call is made as it answers nothing. A write looks at the file too,
// after that: made after both looks, just before the write is handed to the
// engine, the other call is answered by the engine; made after the look up
// of the id and before the look at the file, it leaves there the content
// this call would write, and the call is the repeat all the same, since a
// receipt of its id asking the same is found when the file is seen to hold
// it already.
func TestTheEngineAnswersARepeatTheToolsDidNotSee(t *testing.T) {
	for _, c := range []struct {
		name string
		args map[string]any
		path string
		want string
	}{
		{"write", map[string]any{"path": "once.txt", "content": "once\n"}, "once.txt", "once\n"},
		{"write, made before its look at the file", map[string]any{"path": "once.txt", "content": "once\n"}, "once.txt", "once\n"},
		{"edit", map[string]any{"path": "calc.go", "edits": []any{map[string]any{"old": "a - b", "new": "a + b"}}}, "calc.go", "package calc\n\nfunc Add(a, b int) int { return a + b }\n"},
		{"patch", map[string]any{"patch": "*** Begin Patch\n*** Update File: calc.go\n-func Add(a, b int) int { return a - b }\n+func Add(a, b int) int { return a + b }\n*** Add File: p.txt\n+p\n*** End Patch\n"},
			"calc.go", "package calc\n\nfunc Add(a, b int) int { return a + b }\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			tool, _, _ := strings.Cut(c.name, ",")
			st := &looked{held: &held{State: memory.New()}}
			f := newFixture(t, func(f *enginetest.Fixture) { f.NewState = func(testing.TB) state.State { return st } })
			other, err := toolset.New(toolset.Config{Engine: f.sp.Engine})
			require.NoError(t, err)

			var made map[string]any
			between := func() {
				// another server's call with the same id, made whole between
				// the first server's look and its change
				m, ref, repeated := callAs(t, other, "same", tool, c.args)
				require.Nil(t, ref, "%+v", ref)
				require.False(t, repeated)
				made = m
			}
			reg := f.reg
			if c.name == "write" {
				// made after both looks
				reg, err = toolset.NewLooked(toolset.Config{Engine: f.sp.Engine}, func(string) {
					if made == nil {
						between()
					}
				})
				require.NoError(t, err)
			} else {
				st.between = func(string) { between() }
			}
			got, ref, repeated := callAs(t, reg, "same", tool, c.args)
			require.Nil(t, ref, "%+v", ref)
			require.NotNil(t, made, "the other call was made between the look and the change")
			assert.True(t, repeated, "answered as the repeat")
			if c.name == "edit" {
				// what the receipt does not hold of an edit is left out
				// (§3.7): each edit's outcome and the region
				delete(made, "edits")
				delete(made, "region")
			}
			assert.Equal(t, made, got, "the other call's answer")
			assert.Equal(t, c.want, f.onDisk(t, c.path))
			all, err := st.ListReceipts(context.Background())
			require.NoError(t, err)
			assert.Len(t, all, 1, "the change was made once")
		})
	}
}
