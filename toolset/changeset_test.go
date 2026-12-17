package toolset_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/contract"
	"github.com/loaapp/workspace/engine"
	"github.com/loaapp/workspace/engine/enginetest"
	"github.com/loaapp/workspace/engine/files"
	"github.com/loaapp/workspace/engine/state"
	"github.com/loaapp/workspace/engine/state/memory"
	"github.com/loaapp/workspace/tool"
	"github.com/loaapp/workspace/toolset"
)

// held is a state whose receipts' begin waits, once asked to, until the
// test lets it go: a change held part way, as a long one is.
type held struct {
	state.State
	entered, release chan struct{}
}

func (h *held) BeginReceipt(ctx context.Context, c state.Change) (bool, error) {
	kept, err := h.State.BeginReceipt(ctx, c)
	if h.entered != nil {
		close(h.entered)
		h.entered = nil
		<-h.release
	}
	return kept, err
}

// A change while the engine's lock is held from outside the tools' queue
// (here the engine's own change, held part way; a check, later) is refused
// at once: the contract's unavailable.busy, what is true now, the same call
// as the one that works next, and that it may be tried again.
func TestAChangeWhileTheLockIsHeldFromOutsideIsBusy(t *testing.T) {
	st := &held{State: memory.New()}
	f := newFixture(t, func(f *enginetest.Fixture) { f.NewState = func(testing.TB) state.State { return st } })
	st.entered, st.release = make(chan struct{}), make(chan struct{})
	entered := st.entered
	done := make(chan error)
	go func() {
		tr, err := f.sp.Engine.Files()
		if err == nil {
			_, err = tr.Write(context.Background(), files.WriteArgs{Path: "first.txt", Content: "one\n"})
		}
		done <- err
	}()
	<-entered
	ref := f.refused(t, "write", map[string]any{"path": "second.txt", "content": "two\n"}, contract.CodeBusy)
	assert.Equal(t, tool.RetryYes, ref.Retry)
	assert.Contains(t, ref.Now, "another change to the workspace's files is being made")
	assert.Equal(t, "call write again, the same call, once that change is made", ref.Next)
	f.refused(t, "edit", map[string]any{"path": "calc.go", "edits": []any{map[string]any{"old": "a - b", "new": "a + b"}}}, contract.CodeBusy)
	close(st.release)
	require.NoError(t, <-done)
	assert.NoFileExists(t, filepath.Join(f.sp.Root, "second.txt"))
	f.ok(t, "write", map[string]any{"path": "second.txt", "content": "two\n"})
}

// A change that failed and could not be put back whole does not say that
// nothing was changed: it is refused with a code of its own,
// conflict.not_put_back, which no layer in front retries; it names, in the
// engine's words, the paths that are not as they were, with the version
// each is at now, and says to read them before anything else.
func TestAFailedPutBackIsSaidToTheCaller(t *testing.T) {
	// the change cannot be made durable, and calc.go, once it holds what
	// the change wrote (marked), cannot be written back
	root, marked := "", "a + b"
	f := newFixture(t, func(f *enginetest.Fixture) {
		f.Config.Disk = enginetest.FailingDisk{Fail: func(op, abs string) bool {
			if op == "sync_dir" && abs == root {
				return true
			}
			b, _ := os.ReadFile(filepath.Join(root, "calc.go"))
			return op == "write" && abs == filepath.Join(root, "calc.go") && strings.Contains(string(b), marked)
		}}
	})
	root = f.sp.Root
	m, ref := f.call(t, "edit", map[string]any{"path": "calc.go", "edits": []any{map[string]any{"old": "a - b", "new": "a + b"}}})
	require.NotNil(t, ref, "%v", m)
	assert.Equal(t, contract.CodeNotPutBack, ref.Code)
	assert.Contains(t, ref.Reason, "these paths are not as they were: calc.go")
	now := v(f.onDisk(t, "calc.go"))
	assert.Equal(t, "these paths are not as they were before the call: calc.go is at version "+now+"; every other path of the change was put back", ref.Now)
	assert.NotContains(t, ref.Now, "nothing was changed")
	assert.Equal(t, "each path named is as `now` says: read calc.go before anything else, to see what it holds, then make the change again against that", ref.Next)
	assert.Equal(t, tool.RetryNo, ref.Retry)
	assert.Equal(t, tool.RetryNo, contract.Retry(contract.CodeNotPutBack), "the contract's own retry for the code")
	assert.Contains(t, f.onDisk(t, "calc.go"), "a + b", "the one path not put back")

	// a patch's paths, each said as it is now: the one written and not put
	// back at its version, the one put back absent
	marked = "a * b"
	m, ref = f.call(t, "patch", map[string]any{"patch": "*** Begin Patch\n*** Add File: added.txt\n+new\n*** Update File: calc.go\n-func Add(a, b int) int { return a + b }\n+func Add(a, b int) int { return a * b }\n*** End Patch\n"})
	require.NotNil(t, ref, "%v", m)
	assert.Equal(t, contract.CodeNotPutBack, ref.Code, "%+v", ref)
	assert.Equal(t, "these paths are not as they were before the call: calc.go is at version "+v(f.onDisk(t, "calc.go"))+"; every other path of the change was put back", ref.Now)
	assert.NoFileExists(t, filepath.Join(root, "added.txt"), "put back")
}

// Where snapshots are on, the refusal of a change not put back also names
// restore_files and the latest snapshot as the wider way back, and says
// what that puts back: everything since it, for no snapshot is taken before
// a change of the file tools.
func TestAFailedPutBackNamesTheLatestSnapshot(t *testing.T) {
	var root string
	f := newFixture(t, func(f *enginetest.Fixture) {
		f.Config.Snapshots = steady(engine.Snapshots{})
		f.Config.Disk = enginetest.FailingDisk{Fail: func(op, abs string) bool {
			if op == "sync_dir" && abs == root {
				return true
			}
			b, _ := os.ReadFile(filepath.Join(root, "calc.go"))
			return op == "write" && abs == filepath.Join(root, "calc.go") && strings.Contains(string(b), "a + b")
		}}
	})
	root = f.sp.Root
	f.ok(t, "shell", map[string]any{"command": "true"})
	snaps := f.ok(t, "file_snapshots", nil)["snapshots"].([]any)
	latest := snaps[0].(map[string]any)["snapshot"].(string)
	ref := f.refused(t, "edit", map[string]any{"path": "calc.go", "edits": []any{map[string]any{"old": "a - b", "new": "a + b"}}}, contract.CodeNotPutBack)
	assert.True(t, strings.HasPrefix(ref.Next, "each path named is as `now` says: read calc.go before anything else"), "the cheaper way first: %s", ref.Next)
	assert.Contains(t, ref.Next, "; or, as the wider way back, restore_files with snapshot "+latest+", the latest of the repository at . (which holds calc.go;")
	assert.Contains(t, ref.Next, "undoing everything changed since and not this change alone, since a change of write, edit, patch or change takes no snapshot unless it carries a check")
	assert.Contains(t, ref.Next, "a path git ignores is in no snapshot", "said where snapshots leave out what git ignores")
	assert.Equal(t, latest, f.ok(t, "file_snapshots", nil)["snapshots"].([]any)[0].(map[string]any)["snapshot"], "the change took no snapshot of its own")
}

// Where an embedder adds a tool that reverts a receipt (the hosted sandbox service's undo)
// and names it in the configuration, a change not put back names that tool,
// with the change's receipt, as the way back in place of restore_files, and
// the changing tools' descriptions say it reverts a receipt. A name that is
// not one of the added tools is refused when the tools are made.
func TestAFailedPutBackNamesTheToolThatRevertsAReceipt(t *testing.T) {
	undo := tool.Tool{Def: tool.Def{Name: "undo", Description: "Reverts a change by its receipt.",
		Input:  map[string]any{"type": "object", "properties": map[string]any{"receipt": map[string]any{"type": "string"}}, "required": []any{"receipt"}},
		Output: map[string]any{"type": "object", "properties": map[string]any{}}, Hints: tool.Hints{Destructive: true}},
		Handler: func(context.Context, json.RawMessage) (any, error) { return map[string]any{}, nil }}
	var root string
	f := newFixtureWith(t, toolset.Config{Tools: []tool.Tool{undo}, Revert: "undo"}, func(f *enginetest.Fixture) {
		f.Config.Snapshots = steady(engine.Snapshots{})
		f.Config.Disk = enginetest.FailingDisk{Fail: func(op, abs string) bool {
			if op == "sync_dir" && abs == root {
				return true
			}
			b, _ := os.ReadFile(filepath.Join(root, "calc.go"))
			return op == "write" && abs == filepath.Join(root, "calc.go") && strings.Contains(string(b), "a + b")
		}}
	})
	root = f.sp.Root
	f.ok(t, "shell", map[string]any{"command": "true"})
	ref := f.refused(t, "edit", map[string]any{"path": "calc.go", "edits": []any{map[string]any{"old": "a - b", "new": "a + b"}}}, contract.CodeNotPutBack)
	assert.True(t, strings.HasPrefix(ref.Next, "each path named is as `now` says: read calc.go before anything else"), ref.Next)
	assert.Contains(t, ref.Next, "; or undo with receipt r1, the change's")
	assert.NotContains(t, ref.Next, "restore_files")
	for _, name := range []string{"write", "edit", "patch", "change"} {
		assert.Contains(t, f.describes(t, name), "no tool here reads one; undo reverts one.", name)
	}

	_, err := toolset.New(toolset.Config{Engine: f.sp.Engine, Revert: "undo"})
	assert.ErrorContains(t, err, `names "undo" as the tool that reverts a receipt, and no tool of that name is added`)
}

// shell's description says that a command is not held by the change lock.
func TestShellSaysACommandIsNotHeldByTheChangeLock(t *testing.T) {
	f := newFixture(t, nil)
	for _, d := range f.reg.Defs() {
		if d.Name == contract.ToolShell {
			assert.Contains(t, d.Description, "a command is not held by their change lock, so it may write a file while a change is being made")
			assert.Contains(t, toolset.ShellDescription(toolset.ShellFacts{Bound: 90, Ceiling: 600, OutputMiB: 64, Snapshots: true, Holds: true, Confined: true,
				Network: true, Hosts: []string{strings.Repeat("h", 2000)}, Secrets: []string{strings.Repeat("S", 2000)}}),
				"a command is not held by their change lock", "said in fewer words where the description has the most to say")
			return
		}
	}
	t.Fatal("shell is not listed")
}

// Several changes sent at once, as a model sends several edits in one turn,
// wait for each other in the tools' own queue: every one is made, and none
// is refused busy.
func TestChangesSentAtOnceWaitTheirTurn(t *testing.T) {
	f := newFixture(t, nil)
	const n = 12
	for i := range n {
		f.write(t, fmt.Sprintf("e%d.txt", i), "old\n")
	}
	refs := make(chan *tool.Refusal, 2*n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(2)
		go func() {
			defer wg.Done()
			args, _ := json.Marshal(map[string]any{"path": fmt.Sprintf("w%d.txt", i), "content": "new\n"})
			_, ref := f.reg.Call(context.Background(), "write", args)
			refs <- ref
		}()
		go func() {
			defer wg.Done()
			args, _ := json.Marshal(map[string]any{"path": fmt.Sprintf("e%d.txt", i), "edits": []any{map[string]any{"old": "old", "new": "new"}}})
			_, ref := f.reg.Call(context.Background(), "edit", args)
			refs <- ref
		}()
	}
	wg.Wait()
	close(refs)
	for ref := range refs {
		assert.Nil(t, ref, "%+v", ref)
	}
	for i := range n {
		assert.Equal(t, "new\n", f.onDisk(t, fmt.Sprintf("w%d.txt", i)))
		assert.Equal(t, "new\n", f.onDisk(t, fmt.Sprintf("e%d.txt", i)))
	}
}

// A change that failed and was put back whole says so: nothing was changed,
// and the same call may be sent again.
func TestAChangePutBackWholeSaysNothingWasChanged(t *testing.T) {
	var root string
	f := newFixture(t, func(f *enginetest.Fixture) {
		f.Config.Disk = enginetest.FailingDisk{Fail: func(op, abs string) bool { return op == "sync_dir" && abs == root }}
	})
	root = f.sp.Root
	before := f.onDisk(t, "calc.go")
	ref := f.refused(t, "edit", map[string]any{"path": "calc.go", "edits": []any{map[string]any{"old": "a - b", "new": "a + b"}}}, contract.CodeInternal)
	assert.Equal(t, "nothing was changed: every file the change touched was put back as it was", ref.Now)
	assert.Equal(t, "call edit again, the same call", ref.Next)
	assert.Equal(t, tool.RetryYes, ref.Retry)
	assert.Equal(t, before, f.onDisk(t, "calc.go"))
}
