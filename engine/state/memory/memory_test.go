package memory_test

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/engine/fault"
	"github.com/loaapp/workspace/engine/state"
	"github.com/loaapp/workspace/engine/state/memory"
	"github.com/loaapp/workspace/engine/state/statetest"
)

func TestContract(t *testing.T) {
	statetest.Run(t, func(*testing.T) state.State { return memory.New() })
	statetest.RunRetention(t, func(_ *testing.T, keep state.Retention) state.State { return memory.NewKeeping(keep) })
}

// The memory state models a state that cannot be written, as a full disk
// makes one: the operation fails as unavailable, and what was stored is as
// it was. A test of the engine uses it to see what the engine does then.
func TestAFailedOperationLeavesWhatWasStored(t *testing.T) {
	ctx := context.Background()
	s := memory.New()
	p, _, err := s.CreateProcess(ctx, statetest.Sample("p1"))
	require.NoError(t, err)
	require.NoError(t, s.AppendOutput(ctx, "p1", []byte("before\n")))

	full := errors.New("no space left on device")
	s.Fail(memory.OpSave, full)
	s.Fail(memory.OpAppend, full)
	s.Fail(memory.OpCreate, full)
	s.Fail(memory.OpPut, full)

	p.State, p.Exit = state.Exited, 1
	err = s.SaveProcess(ctx, p)
	assert.True(t, fault.HasCode(err, "unavailable"), "%v", err)
	assert.ErrorIs(t, err, full, "the cause is kept for the log")
	assert.True(t, fault.HasCode(s.AppendOutput(ctx, "p1", []byte("after\n")), "unavailable"))
	_, _, err = s.CreateProcess(ctx, statetest.Sample("p2"))
	assert.True(t, fault.HasCode(err, "unavailable"))
	_, err = s.PutBlob(ctx, []byte("x"))
	assert.True(t, fault.HasCode(err, "unavailable"))

	back, err := s.GetProcess(ctx, "p1")
	require.NoError(t, err, "reading still works")
	assert.Equal(t, state.Running, back.State, "the save that failed saved nothing")
	out, _, _ := s.ReadOutput(ctx, "p1", 0, 100)
	assert.Equal(t, "before\n", string(out))
	_, err = s.GetProcess(ctx, "p2")
	assert.True(t, fault.HasCode(err, state.CodeProcessNotFound))

	s.Fail(memory.OpSave, nil)
	require.NoError(t, s.SaveProcess(ctx, p), "and it works again when the fault is gone")
}
