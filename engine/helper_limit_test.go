package engine_test

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/engine"
)

// goTrace is what a Go program prints when the kernel refuses it a thread, as
// the sandbox helper did under a container's pids limit
// (docs/notes/2026-12-15-report-docker-spike.md, 3f): the runtime's two lines,
// the fatal error and the stack, then the exit code 2.
const goTrace = `runtime: failed to create new OS thread (have 7 already; errno=11)
runtime: may need to increase max user processes (ulimit -u)
fatal error: newosproc

runtime stack:
runtime.throw({0x1a2b3c, 0x9})
	/usr/local/go/src/runtime/panic.go:1094 +0x38
runtime.newosproc(0x4000100000)
	/usr/local/go/src/runtime/os_linux.go:200 +0x144

goroutine 1 [runnable]:
github.com/loaapp/workspace/engine/sandbox.HelperMain({0x4000010120, 0x8, 0x8})
	/src/engine/sandbox/helper.go:110 +0x6c4
main.main()
	/src/cmd/workspace/main.go:31 +0x58
`

// A command whose sandbox helper died of the process limit is not handed the
// helper's Go stack as its output: the process says it was stopped by the
// limit, what it printed before is kept, and nothing of the runtime is.
func TestAHelperThatDiesOfTheProcessLimitLeavesNoStackInTheOutput(t *testing.T) {
	_, e := cmdFixture(t, "p.l")
	ctx := context.Background()
	row, _, err := e.Start(ctx, engine.Call{ID: "limit"}, engine.Command{Command: "echo before the limit; cat >&2 <<'TRACE'\n" + goTrace + "TRACE\nexit 2"})
	require.NoError(t, err)
	end := until(t, e, row.ID, engine.Condition{Until: engine.UntilExit})
	out := outputOf(t, e, row.ID)

	assert.Equal(t, engine.ProcessKilled, end.Process.State, "stopped, not exited with a code of its own")
	assert.Contains(t, end.Process.Reason, "process limit")
	assert.Equal(t, "before the limit\n", out, "what it printed before is kept, the runtime's text is not")
	assert.NotContains(t, out, "goroutine")
	assert.NotContains(t, out, "runtime:")
}

// A command that exits 2 and prints no such signature is left as it was.
func TestAnExitOfTwoWithoutTheSignatureIsTheCommandsOwn(t *testing.T) {
	_, e := cmdFixture(t, "p.m")
	ctx := context.Background()
	row, _, err := e.Start(ctx, engine.Call{ID: "two"}, engine.Command{Command: "echo usage: tool >&2; exit 2"})
	require.NoError(t, err)
	end := until(t, e, row.ID, engine.Condition{Until: engine.UntilExit})
	assert.Equal(t, engine.ProcessExited, end.Process.State)
	assert.Equal(t, 2, end.Process.Exit)
	assert.Equal(t, "usage: tool\n", outputOf(t, e, row.ID))
}

// A command that is itself a Go program (go test, a binary it built) and dies
// of the same limit prints the same first line and exits 2, but the stack is
// its own, the caller's evidence about their program: it is not the helper's
// death, and the output and the exit are left as they were.
func TestAGoProgramThatDiesOfTheLimitKeepsItsOwnStackAndExit(t *testing.T) {
	_, e := cmdFixture(t, "p.g")
	own := strings.ReplaceAll(goTrace, "github.com/loaapp/workspace/engine/sandbox.HelperMain({0x4000010120, 0x8, 0x8})", "example.com/tool/cmd.run({0x4000010120, 0x8, 0x8})")
	own = strings.ReplaceAll(own, "/src/engine/sandbox/helper.go:110", "/src/cmd/run.go:110")
	require.NotContains(t, own, "HelperMain")
	row, _, err := e.Start(context.Background(), engine.Call{ID: "own"}, engine.Command{Command: "cat >&2 <<'TRACE'\n" + own + "TRACE\nexit 2"})
	require.NoError(t, err)
	end := until(t, e, row.ID, engine.Condition{Until: engine.UntilExit})
	assert.Equal(t, engine.ProcessExited, end.Process.State)
	assert.Equal(t, 2, end.Process.Exit)
	assert.Equal(t, own, outputOf(t, e, row.ID), "its whole output is kept")
}
