package engine_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/engine"
	"github.com/loaapp/workspace/engine/sandbox"
	"github.com/loaapp/workspace/engine/state"
	"github.com/loaapp/workspace/engine/state/memory"
)

// heldCreate is a state whose CreateProcess answers only when the test lets
// it, after the row is made: Start is held at the moment its row can be seen.
// It holds Start between the row's creation and the process's entry in memory.
type heldCreate struct {
	state.State
	created chan struct{}
	release chan struct{}
}

func (h *heldCreate) CreateProcess(ctx context.Context, p state.Process) (state.Process, bool, error) {
	r, ok, err := h.State.CreateProcess(ctx, p)
	close(h.created)
	<-h.release
	return r, ok, err
}

// A reader that finds the row of a process being started, before Start has
// returned, finds a process the engine runs: it is not marked lost. (A wait
// that came between the row and the live entry once reported a command lost,
// and the command's timeout then could not end it: a defect found in use.)
func TestAProcessIsNotLostWhileItsRowIsBeingMade(t *testing.T) {
	f := newProcFixture(t)
	held := &heldCreate{State: memory.New(), created: make(chan struct{}), release: make(chan struct{})}
	f.NewState = func(testing.TB) state.State { return held }
	openShell(t, f.shellFixture, "p.e43", sandbox.None)
	e := f.eng(t, "p.e43")
	ctx := context.Background()
	done := make(chan error, 1)
	go func() {
		_, _, err := e.Start(ctx, engine.Call{}, engine.Command{Command: "echo before; sleep 60", KillAfter: 5e9})
		done <- err
	}()
	<-held.created
	got, err := e.Await(ctx, "p1", engine.Condition{Until: engine.UntilOutput, Pattern: "^before$"})
	require.NoError(t, err)
	close(held.release)
	require.NoError(t, <-done)
	require.NotEqual(t, engine.ProcessLost, got.Process.State, "reason %q", got.Process.Reason)
	_, err = e.Kill(ctx, "p1")
	require.NoError(t, err)
}

// A Close that begins while a started process's row is being made, after the
// process has its entry, ends that process as any other: the start is not
// refused, Close waits for the process's end, and the row says it was killed
// with Close's reason. (Refusing it left the command's call with nothing to
// answer and Close waiting on a call that never came.)
func TestACloseDuringAStartEndsTheProcessItFound(t *testing.T) {
	f := newProcFixture(t)
	held := &heldCreate{State: memory.New(), created: make(chan struct{}), release: make(chan struct{})}
	f.NewState = func(testing.TB) state.State { return held }
	openShell(t, f.shellFixture, "p.cs", sandbox.None)
	e := f.eng(t, "p.cs")
	ctx := context.Background()
	done := make(chan error, 1)
	go func() {
		_, _, err := e.Start(ctx, engine.Call{}, engine.Command{Command: "sleep 60"})
		done <- err
	}()
	<-held.created
	closed := make(chan error, 1)
	go func() { closed <- e.Close(ctx, "the test closed it") }()
	// Close has taken the processes and waits, bounded, for their ends
	f.ts.armed(t, engine.CloseBound)
	close(held.release)
	require.NoError(t, <-done, "a start that Close found is not refused")
	require.NoError(t, <-closed)
	rows, err := held.State.ListProcesses(ctx)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, engine.ProcessKilled, rows[0].State, "reason %q", rows[0].Reason)
	require.Contains(t, rows[0].Reason, "the test closed it")
}
