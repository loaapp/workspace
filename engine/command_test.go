package engine_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/engine"
	"github.com/loaapp/workspace/engine/fault"
	"github.com/loaapp/workspace/engine/sandbox"
)

// until holds a call as an embedder does: it takes the process's signal,
// asks Await, and waits on the signal while the condition neither holds nor
// is over. Nothing sleeps; the guard is against a hang.
func until(t *testing.T, e *engine.Engine, id string, c engine.Condition) engine.Awaited {
	t.Helper()
	guard := time.After(20 * time.Second)
	for {
		changed := e.Changed(id)
		if c.Until == engine.UntilOutput && c.Name == "" {
			changed = e.Printed(id) // a pattern nobody watches: every line is news
		}
		got, err := e.Await(context.Background(), id, c)
		require.NoError(t, err)
		if got.Met || got.Over {
			return got
		}
		select {
		case <-changed:
		case <-guard:
			t.Fatalf("process %s never came to %+v; it is %+v", id, c, got.Process)
		}
	}
}

func cmdFixture(t *testing.T, name string) (*procFixture, *engine.Engine) {
	t.Helper()
	f := newProcFixture(t)
	openShell(t, f.shellFixture, name, sandbox.None)
	return f, f.eng(t, name)
}

func outputOf(t *testing.T, e *engine.Engine, id string) string {
	t.Helper()
	out, err := e.Output(context.Background(), id, 0, 1<<20)
	require.NoError(t, err)
	return string(out.Bytes)
}

// Start makes a command a process at once and waits for nothing it does.
// Await says what is true of it now, Changed says when to ask again, and
// Output reads what it printed by bytes, the same while it runs and after.
func TestStartMakesACommandAProcessAndHoldsNothing(t *testing.T) {
	f, e := cmdFixture(t, "p.c")
	ctx := context.Background()
	row, repeated, err := e.Start(ctx, engine.Call{ID: "call-1"}, engine.Command{Command: "echo one; while [ ! -e go ]; do sleep 0.05; done; echo two; exit 3"})
	require.NoError(t, err)
	assert.False(t, repeated)
	assert.Equal(t, "p1", row.ID)
	assert.Equal(t, engine.ProcessRunning, row.State)
	assert.Equal(t, "call-1", row.Call, "the call's id is on what the call made")

	got, err := e.Await(ctx, "p1", engine.Condition{Until: engine.UntilExit})
	require.NoError(t, err)
	assert.False(t, got.Met || got.Over, "it runs: nothing is held, and the answer says so")

	line := until(t, e, "p1", engine.Condition{Until: engine.UntilOutput, Pattern: "^one$"})
	assert.True(t, line.Met)
	assert.Equal(t, "one", line.Line)
	assert.Zero(t, line.Offset)
	assert.Equal(t, "one\n", outputOf(t, e, "p1"))
	at, ok := e.LastOutput("p1")
	assert.True(t, ok)
	assert.False(t, at.IsZero())

	// a pattern looked for from an offset passes over what came before it
	later, err := e.Await(ctx, "p1", engine.Condition{Until: engine.UntilOutput, Pattern: "o", Offset: 4})
	require.NoError(t, err)
	assert.False(t, later.Met, "`one` is before byte 4")

	require.NoError(t, os.WriteFile(filepath.Join(f.Space("p.c").Root, "go"), nil, 0o644))
	end := until(t, e, "p1", engine.Condition{Until: engine.UntilExit})
	assert.True(t, end.Met)
	assert.Equal(t, engine.ProcessExited, end.Process.State)
	assert.Equal(t, 3, end.Process.Exit)

	later, err = e.Await(ctx, "p1", engine.Condition{Until: engine.UntilOutput, Pattern: "o", Offset: 4})
	require.NoError(t, err)
	assert.True(t, later.Met)
	assert.Equal(t, "two", later.Line)
	assert.Equal(t, int64(4), later.Offset, "where the line begins in the whole output")

	// by bytes, from an offset, and the tail
	out, err := e.Output(ctx, "p1", 4, 100)
	require.NoError(t, err)
	assert.Equal(t, engine.OutputRead{Bytes: []byte("two\n"), Offset: 4, Total: 8}, out)
	out, err = e.Output(ctx, "p1", -1, 3)
	require.NoError(t, err)
	assert.Equal(t, engine.OutputRead{Bytes: []byte("wo\n"), Offset: 5, Total: 8}, out)
	out, err = e.Output(ctx, "p1", 99, 10)
	require.NoError(t, err)
	assert.Equal(t, int64(8), out.Offset, "past the end there is nothing, and the offset is the end")
	assert.Empty(t, out.Bytes)

	// what can no longer hold says so
	never := until(t, e, "p1", engine.Condition{Until: engine.UntilListen})
	assert.True(t, never.Over)
	assert.False(t, never.Met)
	_, ok = e.LastOutput("p1")
	assert.False(t, ok, "an ended process is not one this engine runs")

	_, err = e.Await(ctx, "p9", engine.Condition{Until: engine.UntilExit})
	assert.Equal(t, engine.CodeProcessNotFound, fault.CodeOf(err))
	_, err = e.Await(ctx, "p1", engine.Condition{Until: "soon"})
	assert.True(t, fault.HasCode(err, "req.invalid"))
	_, err = e.Await(ctx, "p1", engine.Condition{Until: engine.UntilOutput, Name: "nope"})
	assert.Equal(t, engine.CodeWatchNotFound, fault.CodeOf(err))
	_, _, err = e.Start(ctx, engine.Call{}, engine.Command{Command: "  "})
	assert.True(t, fault.HasCode(err, "req.invalid"))
	_, _, err = e.Start(ctx, engine.Call{}, engine.Command{Command: "true", Cwd: "../.."})
	assert.Error(t, err, "a cwd outside the root")
}

// A call sent twice makes one process: the second answers the process the
// first made, and it does so after the engine's restart, when the process
// itself is gone.
func TestACallSentTwiceStartsOneProcess(t *testing.T) {
	f, e := cmdFixture(t, "p.c")
	ctx := context.Background()
	first, repeated, err := e.Start(ctx, engine.Call{ID: "same"}, engine.Command{Command: "echo ran >> runs.txt; sleep 60"})
	require.NoError(t, err)
	require.False(t, repeated)
	second, repeated, err := e.Start(ctx, engine.Call{ID: "same"}, engine.Command{Command: "echo ran >> runs.txt; sleep 60"})
	require.NoError(t, err)
	assert.True(t, repeated)
	assert.Equal(t, first.ID, second.ID)

	other, repeated, err := e.Start(ctx, engine.Call{ID: "another"}, engine.Command{Command: "true"})
	require.NoError(t, err)
	assert.False(t, repeated)
	assert.NotEqual(t, first.ID, other.ID)
	_, repeated, err = e.Start(ctx, engine.Call{}, engine.Command{Command: "true"})
	require.NoError(t, err)
	assert.False(t, repeated, "without an id every call is new")

	killed, err := e.Kill(ctx, first.ID)
	require.NoError(t, err)
	assert.Equal(t, engine.ProcessKilled, killed.State)
	assert.Equal(t, engine.KilledByRequest, killed.Reason)
	again, err := e.Kill(ctx, first.ID)
	require.NoError(t, err)
	assert.Equal(t, killed, again, "killing one that has ended answers its row")

	sp, err := f.Restart(t, "p.c")
	require.NoError(t, err)
	after, repeated, err := sp.Engine.Start(ctx, engine.Call{ID: "same"}, engine.Command{Command: "echo ran >> runs.txt; sleep 60"})
	require.NoError(t, err)
	assert.True(t, repeated, "the id is on the row, which the restart kept")
	assert.Equal(t, first.ID, after.ID)
	b, err := os.ReadFile(filepath.Join(sp.Root, "runs.txt"))
	require.NoError(t, err)
	assert.Equal(t, "ran\n", string(b), "the command ran once")
}

// A command is killed for running long only when it was started with a
// time to be killed at; then the engine's own timer kills it and its row
// says why.
func TestACommandIsKilledAtTheTimeItWasGiven(t *testing.T) {
	f, e := cmdFixture(t, "p.c")
	ctx := context.Background()
	row, _, err := e.Start(ctx, engine.Call{}, engine.Command{Command: "echo started; sleep 60", KillAfter: 7 * time.Second})
	require.NoError(t, err)
	free, _, err := e.Start(ctx, engine.Call{}, engine.Command{Command: "echo free; sleep 60"})
	require.NoError(t, err)

	// the command has printed before its time comes: a kill that came
	// first would leave nothing to keep, and prove nothing about keeping
	printed := until(t, e, row.ID, engine.Condition{Until: engine.UntilOutput, Pattern: "^started$"})
	require.True(t, printed.Met)
	f.ts.fire(t, 7*time.Second)
	end := until(t, e, row.ID, engine.Condition{Until: engine.UntilExit})
	assert.Equal(t, engine.ProcessKilled, end.Process.State)
	assert.True(t, strings.HasPrefix(end.Process.Reason, engine.KilledAtTimeout), end.Process.Reason)
	assert.Contains(t, end.Process.Reason, "7s")
	assert.Equal(t, "started\n", outputOf(t, e, row.ID), "what it printed is kept")

	still, err := e.Await(ctx, free.ID, engine.Condition{Until: engine.UntilExit})
	require.NoError(t, err)
	assert.False(t, still.Met || still.Over, "one started with no time runs on")
	_, err = e.Kill(ctx, free.ID)
	require.NoError(t, err)

	assert.Equal(t, 600*time.Second, e.TimeoutCeiling())
	assert.Zero(t, e.DefaultKill(), "the policy kills nothing for running long unless it says so")
}

// A process whose output passes the ceiling is killed, whoever is or is not
// waiting on it, and its row says why. What it printed up to the ceiling is
// kept.
func TestAProcessPastTheOutputCeilingIsKilled(t *testing.T) {
	f := newProcFixture(t)
	f.Config.MaxOutputBytes = 4 << 10
	openShell(t, f.shellFixture, "p.c", sandbox.None)
	e := f.eng(t, "p.c")
	row, _, err := e.Start(context.Background(), engine.Call{}, engine.Command{Command: "yes 0123456789abcdef"})
	require.NoError(t, err)
	end := until(t, e, row.ID, engine.Condition{Until: engine.UntilExit})
	assert.Equal(t, engine.ProcessKilled, end.Process.State)
	assert.True(t, strings.HasPrefix(end.Process.Reason, engine.KilledForOutput), end.Process.Reason)
	out, err := e.Output(context.Background(), row.ID, 0, 1<<20)
	require.NoError(t, err)
	assert.Equal(t, int64(4<<10), out.Total)
	assert.Zero(t, out.Dropped)
	assert.Equal(t, int64(4<<10), e.OutputCeiling())
}

// The output is kept with each secret's value replaced by its name, and an
// offset is of the output as it is kept: the same while the process runs
// and after, for a read, for a pattern and for a watch.
func TestOffsetsAreOfTheOutputAsItIsKept(t *testing.T) {
	f := newProcFixture(t)
	f.secrets = secretsMap{"npm": "tok-very-secret-and-long"}
	f.Config.IsSecretRef, f.Config.Secrets = isSecretRef, f.secrets.resolve
	f.Policy.Env = map[string]string{"NPM_TOKEN": "secret:npm"}
	openShell(t, f.shellFixture, "p.c", sandbox.None)
	e := f.eng(t, "p.c")
	ctx := context.Background()
	row, _, err := e.Start(ctx, engine.Call{}, engine.Command{
		Command: "echo token $NPM_TOKEN; echo marker here; while [ ! -e go ]; do sleep 0.05; done",
		Watches: []engine.WatchSpec{{Name: "mark", Pattern: "^marker"}},
	})
	require.NoError(t, err)

	watched := until(t, e, row.ID, engine.Condition{Until: engine.UntilOutput, Name: "mark"})
	require.True(t, watched.Met)
	running := outputOf(t, e, row.ID)
	assert.NotContains(t, running, "tok-very-secret-and-long")
	require.True(t, strings.HasSuffix(running, "marker here\n"), running)
	where := int64(strings.Index(running, "marker"))
	assert.Equal(t, where, watched.Offset, "a watch's offset is where its line begins in the output as it is kept")
	byPattern, err := e.Await(ctx, row.ID, engine.Condition{Until: engine.UntilOutput, Pattern: "^marker h"})
	require.NoError(t, err)
	assert.Equal(t, where, byPattern.Offset)
	part, err := e.Output(ctx, row.ID, where, 6)
	require.NoError(t, err)
	assert.Equal(t, "marker", string(part.Bytes))

	require.NoError(t, os.WriteFile(filepath.Join(f.Space("p.c").Root, "go"), nil, 0o644))
	until(t, e, row.ID, engine.Condition{Until: engine.UntilExit})
	assert.Equal(t, running, outputOf(t, e, row.ID), "and it is the same output once the process has ended")
	part, err = e.Output(ctx, row.ID, where, 6)
	require.NoError(t, err)
	assert.Equal(t, "marker", string(part.Bytes))
	ended, err := e.Await(ctx, row.ID, engine.Condition{Until: engine.UntilOutput, Name: "mark"})
	require.NoError(t, err)
	assert.Equal(t, where, ended.Offset)
}

// A command the approval rule holds is not started, and the refusal carries
// the key an approval is for.
func TestStartKeepsTheApprovalRule(t *testing.T) {
	f := newProcFixture(t)
	f.Policy.Approve = []string{"rm -rf *"}
	openShell(t, f.shellFixture, "p.c", sandbox.None)
	e := f.eng(t, "p.c")
	_, _, err := e.Start(context.Background(), engine.Call{}, engine.Command{Command: "rm -rf build"})
	require.Equal(t, engine.CodeNeedsApproval, fault.CodeOf(err))
	rows, err := e.ProcessRows(context.Background())
	require.NoError(t, err)
	assert.Empty(t, rows)
	row, _, err := e.Start(context.Background(), engine.Call{Approved: engine.ApprovalKey("rm -rf build")}, engine.Command{Command: "rm -rf build"})
	require.NoError(t, err)
	assert.True(t, until(t, e, row.ID, engine.Condition{Until: engine.UntilExit}).Met)
}

// Commands started at the same moment each get a process of their own: no
// two share an id, and none runs without a row. (Two starts once read the
// same next id, and the second ran under the first's row.)
func TestCommandsStartedAtOnceEachGetAProcess(t *testing.T) {
	_, e := cmdFixture(t, "p.c")
	ctx := context.Background()
	for round := range 6 {
		const n = 8
		ids := make(chan string, n)
		errs := make(chan error, n)
		begin := make(chan struct{})
		for i := range n {
			go func() {
				<-begin
				row, _, err := e.Start(ctx, engine.Call{}, engine.Command{Command: fmt.Sprintf("echo %d-%d", round, i)})
				errs <- err
				ids <- row.ID
			}()
		}
		close(begin)
		seen := map[string]bool{}
		for range n {
			require.NoError(t, <-errs)
			id := <-ids
			require.False(t, seen[id], "two commands were given the process %s", id)
			seen[id] = true
		}
		for id := range seen {
			until(t, e, id, engine.Condition{Until: engine.UntilExit})
		}
		rows, err := e.ProcessRows(ctx)
		require.NoError(t, err)
		require.Len(t, rows, (round+1)*n, "every command has a row")
	}
	rows, err := e.ProcessRows(ctx)
	require.NoError(t, err)
	said := map[string]bool{}
	for _, r := range rows {
		out, err := e.Output(ctx, r.ID, 0, 100)
		require.NoError(t, err)
		said[strings.TrimSpace(string(out.Bytes))] = true
	}
	assert.Len(t, said, 48, "and each row is its own command's: its output is that command's alone")
}
