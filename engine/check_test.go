package engine_test

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/engine"
	"github.com/loaapp/workspace/engine/enginetest"
	"github.com/loaapp/workspace/engine/fault"
	"github.com/loaapp/workspace/engine/files"
	"github.com/loaapp/workspace/engine/sandbox"
	"github.com/loaapp/workspace/engine/state"
)

// checkFixture is a workspace whose commands run unconfined, with the
// engine's timers in the test's hands.
func checkFixture(t *testing.T, change func(*enginetest.Fixture)) (*enginetest.Space, *timers) {
	t.Helper()
	f := enginetest.NewFixture(t)
	ts := newTimers()
	f.Config.Sandbox = sandbox.NewNode(nil, []string{sandbox.None}, nil)
	f.Policy.Sandbox = sandbox.None
	f.Config.After = ts.after
	if change != nil {
		change(f)
	}
	sp, err := f.Open(t, "c.w1", enginetest.Open{})
	require.NoError(t, err)
	return sp, ts
}

// checkOf makes a check of command with a timeout of 30 seconds.
func checkOf(t *testing.T, e *engine.Engine, command string) *engine.Check {
	t.Helper()
	c, err := e.NewCheck(context.Background(), engine.Call{}, engine.CheckCommand{Command: command, Timeout: 30 * time.Second})
	require.NoError(t, err)
	t.Cleanup(c.Close)
	return c
}

func onDisk(t *testing.T, root, rel string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(root, rel))
	require.NoError(t, err)
	return string(b)
}

// A check that exits 0 lets the change be kept: the receipt committed, and
// the check a process of the workspace, with its output kept.
func TestACheckThatPassesKeepsTheChange(t *testing.T) {
	sp, _ := checkFixture(t, nil)
	e := sp.Engine
	tr, err := e.Files()
	require.NoError(t, err)
	c := checkOf(t, e, "grep -c a calc.go; grep -q 'a + b' calc.go")
	r, err := tr.Write(context.Background(), files.WriteArgs{Path: "calc.go", Content: strings.Replace(enginetest.CalcGo, "a - b", "a + b", 1),
		Shown: files.Hash([]byte(enginetest.CalcGo)), Check: c})
	require.NoError(t, err)
	got, err := sp.State.GetReceipt(context.Background(), r.Receipt.ID)
	require.NoError(t, err)
	assert.Equal(t, state.Committed, got.State)
	row, ran := c.Process()
	require.True(t, ran)
	assert.Equal(t, engine.ProcessExited, row.State)
	assert.Equal(t, 0, row.Exit)
	assert.Equal(t, "2\n", outputOf(t, e, row.ID), "the check's output is kept, as a command's is")
	rows, err := e.ProcessRows(context.Background())
	require.NoError(t, err)
	require.Len(t, rows, 1, "the check is a process of the workspace")
	assert.Equal(t, row.ID, rows[0].ID)
}

// A check that fails, by its exit code or by a signal, puts the change
// back, resolves the receipt put back and says how the check ended.
func TestACheckThatFailsPutsTheChangeBack(t *testing.T) {
	for _, c := range []struct{ command, says string }{
		{"echo no; exit 1", "exited with code 1"},
		{"kill -9 $$", "was killed by signal 9 (killed), exit code 137"},
	} {
		t.Run(c.says, func(t *testing.T) {
			sp, _ := checkFixture(t, nil)
			e := sp.Engine
			tr, err := e.Files()
			require.NoError(t, err)
			chk := checkOf(t, e, c.command)
			_, err = tr.Write(context.Background(), files.WriteArgs{Path: "calc.go", Content: "package calc\n", Shown: files.Hash([]byte(enginetest.CalcGo)), Check: chk})
			require.Error(t, err)
			require.True(t, fault.HasCode(err, engine.CodeCheckFailed), "%v", err)
			assert.True(t, files.PutBackWhole(err))
			assert.Contains(t, fault.As(err).Reason, c.says)
			assert.Equal(t, enginetest.CalcGo, onDisk(t, sp.Root, "calc.go"))
			row, _ := chk.Process()
			assert.Equal(t, row.ID, detailOf(err, engine.DetailCheckProcess))
			assert.Equal(t, "put_back", detailOf(err, engine.DetailCheckApplied), "the change was written and every file put back")
			assert.False(t, files.CheckGateRejected(err))
			got, err := sp.State.GetReceipt(context.Background(), "r1")
			require.NoError(t, err)
			assert.Equal(t, state.PutBack, got.State)
		})
	}
}

func detailOf(err error, code string) string {
	for _, d := range fault.As(err).Details {
		if d.Code == code {
			return d.Value
		}
	}
	return ""
}

// started waits until a change's check holds the engine's change lock. The
// guard is against a hang.
func started(t *testing.T, e *engine.Engine) {
	t.Helper()
	select {
	case <-e.CheckStarted():
	case <-time.After(20 * time.Second):
		t.Fatal("no check started")
	}
}

// groupGone waits until no process of the group pgid is left: the fact a
// check's end is held to. The guard is against a hang.
func groupGone(t *testing.T, pgid int) {
	t.Helper()
	guard := time.After(20 * time.Second)
	for syscall.Kill(-pgid, 0) == nil {
		select {
		case <-guard:
			t.Fatalf("the process group %d is still there", pgid)
		default:
			runtime.Gosched()
		}
	}
}

// A check runs for at most its timeout, on the engine's timer: then it and
// everything it started is killed, the change is put back, and the failure
// says so.
func TestACheckPastItsTimeoutIsKilledAndTheChangePutBack(t *testing.T) {
	sp, ts := checkFixture(t, nil)
	e := sp.Engine
	tr, err := e.Files()
	require.NoError(t, err)
	c, err := e.NewCheck(context.Background(), engine.Call{}, engine.CheckCommand{Command: "sleep 1000 & echo started; wait", Timeout: 3 * time.Second})
	require.NoError(t, err)
	defer c.Close()
	done := make(chan error, 1)
	go func() {
		_, err := tr.Write(context.Background(), files.WriteArgs{Path: "new.txt", Content: "new\n", Check: c})
		done <- err
	}()
	ts.fire(t, 3*time.Second)
	err = <-done
	require.Error(t, err)
	assert.Contains(t, fault.As(err).Reason, "ran past its 3 seconds and was killed, with everything it started")
	assert.NoFileExists(t, filepath.Join(sp.Root, "new.txt"))
	row, _ := c.Process()
	assert.Equal(t, engine.ProcessKilled, row.State)
	groupGone(t, row.PID)
}

// A check's process group is ended when the check ends: a process it
// started in the background does not outlive it, though the check passed.
func TestNothingOfACheckRunsOn(t *testing.T) {
	sp, _ := checkFixture(t, nil)
	e := sp.Engine
	tr, err := e.Files()
	require.NoError(t, err)
	c := checkOf(t, e, "(sleep 1000 &); exit 0")
	_, err = tr.Write(context.Background(), files.WriteArgs{Path: "new.txt", Content: "new\n", Check: c})
	require.NoError(t, err)
	row, _ := c.Process()
	groupGone(t, row.PID)
}

// Every reason a check cannot start that can be found before the change is
// made is refused when the check is made: an empty command, a timeout past
// the ceiling, a command the approval rule holds, a secret that does not
// resolve, the workspace's limit of processes. Nothing is changed.
func TestACheckThatCannotStartIsRefusedBeforeTheChange(t *testing.T) {
	sp, _ := checkFixture(t, func(f *enginetest.Fixture) {
		f.Config.IsSecretRef = func(v string) bool { return strings.HasPrefix(v, "secret:") }
		f.Config.Secrets = func(context.Context, string) (string, error) {
			return "", fault.New("not_found.secret", "no such secret")
		}
	})
	e := sp.Engine
	ctx := context.Background()
	_, err := e.NewCheck(ctx, engine.Call{}, engine.CheckCommand{Command: " ", Timeout: time.Second})
	assert.True(t, fault.HasCode(err, "req.invalid"), "%v", err)
	_, err = e.NewCheck(ctx, engine.Call{}, engine.CheckCommand{Command: "true", Timeout: time.Hour})
	assert.True(t, fault.HasCode(err, "req.invalid"), "%v", err)
	_, err = e.NewCheck(ctx, engine.Call{}, engine.CheckCommand{Command: "rm -rf src", Timeout: time.Second})
	assert.True(t, fault.HasCode(err, engine.CodeNeedsApproval), "%v", err)
	c, err := e.NewCheck(ctx, engine.Call{Approved: engine.ApprovalKey("rm -rf src")}, engine.CheckCommand{Command: "rm -rf src", Timeout: time.Second})
	require.NoError(t, err, "an approved command is a check like any other")
	c.Close()

	// eight processes run: a ninth, a check, is refused
	var running []string
	for i := 0; i < engine.MaxProcesses; i++ {
		row, _, err := e.Start(ctx, engine.Call{}, engine.Command{Command: "sleep 1000"})
		require.NoError(t, err)
		running = append(running, row.ID)
	}
	_, err = e.NewCheck(ctx, engine.Call{}, engine.CheckCommand{Command: "true", Timeout: time.Second})
	assert.True(t, fault.HasCode(err, engine.CodeTooMany), "%v", err)
	for _, id := range running {
		_, err := e.Kill(ctx, id)
		require.NoError(t, err)
	}
	got, err := sp.State.ListReceipts(ctx)
	require.NoError(t, err)
	assert.Empty(t, got, "no change was begun")
}

// A check whose engine's policy names a secret that does not resolve is
// refused, as a command is, when the check is made.
func TestACheckWithASecretThatDoesNotResolveIsRefused(t *testing.T) {
	sp, _ := checkFixture(t, func(f *enginetest.Fixture) {
		f.Config.IsSecretRef = func(v string) bool { return strings.HasPrefix(v, "secret:") }
		f.Config.Secrets = func(context.Context, string) (string, error) {
			return "", fault.New("not_found.secret", "no such secret")
		}
		f.Policy.Env = map[string]string{"TOKEN": "secret:missing"}
	})
	_, err := sp.Engine.NewCheck(context.Background(), engine.Call{}, engine.CheckCommand{Command: "true", Timeout: time.Second})
	assert.True(t, fault.HasCode(err, engine.CodeEnvUnresolved), "%v", err)
}

// While a check runs it holds the change lock: another change is refused
// busy, and the refusal says the check holds it, and until when.
func TestAChangeWhileACheckRunsIsBusyUntilTheChecksTime(t *testing.T) {
	sp, _ := checkFixture(t, nil)
	e := sp.Engine
	tr, err := e.Files()
	require.NoError(t, err)
	c := checkOf(t, e, "while [ ! -e go ]; do sleep 0.05; done")
	done := make(chan error, 1)
	go func() {
		_, err := tr.Write(context.Background(), files.WriteArgs{Path: "new.txt", Content: "new\n", Check: c})
		done <- err
	}()
	holding := func() (string, time.Time, bool) { return e.CheckHolding() }
	started(t, e)
	process, until, _ := holding()
	assert.Equal(t, enginetest.T0.Add(30*time.Second), until)
	_, err = tr.Write(context.Background(), files.WriteArgs{Path: "other.txt", Content: "other\n"})
	require.Error(t, err)
	assert.True(t, fault.HasCode(err, files.CodeBusy))
	for _, d := range fault.As(err).Details {
		if d.Code == engine.DetailCheckUntil {
			assert.Equal(t, process, d.Message)
			assert.Equal(t, until.UTC().Format(time.RFC3339), d.Value)
		}
	}
	assert.Equal(t, until.UTC().Format(time.RFC3339), detailOf(err, engine.DetailCheckUntil))
	require.NoError(t, os.WriteFile(filepath.Join(sp.Root, "go"), nil, 0o644))
	require.NoError(t, <-done)
	_, _, ok := holding()
	assert.False(t, ok, "the lock is given back with the check's end")
}

// Where snapshots are on, the check's snapshot before is taken before the
// change is applied: what the check's process changed is the change and
// what the check wrote, and a restore to it undoes them together.
func TestACheckSnapshotIsOfTheTreeBeforeTheChange(t *testing.T) {
	sp, _ := checkFixture(t, func(f *enginetest.Fixture) { f.Config.Snapshots = &engine.Snapshots{} })
	e := sp.Engine
	tr, err := e.Files()
	require.NoError(t, err)
	c := checkOf(t, e, "echo built > built.txt")
	_, err = tr.Write(context.Background(), files.WriteArgs{Path: "calc.go", Content: "package calc\n", Shown: files.Hash([]byte(enginetest.CalcGo)), Check: c})
	require.NoError(t, err)
	row, _ := c.Process()
	require.NotEmpty(t, row.Snapshot)
	require.NotEmpty(t, row.SnapshotAfter)
	changed, _, known, err := e.ChangedBy(context.Background(), row)
	require.NoError(t, err)
	require.True(t, known)
	var paths []string
	for _, f := range changed {
		paths = append(paths, f.Path)
	}
	assert.ElementsMatch(t, []string{"built.txt", "calc.go"}, paths)
	_, err = e.Restore(context.Background(), row.Snapshot)
	require.NoError(t, err)
	assert.Equal(t, enginetest.CalcGo, onDisk(t, sp.Root, "calc.go"))
	assert.NoFileExists(t, filepath.Join(sp.Root, "built.txt"))
}

// A check that cannot start once the change is applied puts the change
// back: nothing of it is kept.
func TestACheckThatDoesNotStartPutsTheChangeBack(t *testing.T) {
	sp, _ := checkFixture(t, func(f *enginetest.Fixture) { f.Config.Bash = "/nonexistent/bash" })
	e := sp.Engine
	tr, err := e.Files()
	require.NoError(t, err)
	c := checkOf(t, e, "true")
	_, err = tr.Write(context.Background(), files.WriteArgs{Path: "new.txt", Content: "new\n", Check: c})
	require.Error(t, err)
	assert.True(t, files.PutBackWhole(err), "%v", err)
	assert.False(t, fault.HasCode(err, engine.CodeCheckFailed))
	assert.NoFileExists(t, filepath.Join(sp.Root, "new.txt"))
	_, ran := c.Process()
	assert.False(t, ran)
}

// The engine closing while a check runs kills the check, and the change is
// put back.
func TestAnEngineClosingWhileACheckRunsPutsTheChangeBack(t *testing.T) {
	sp, _ := checkFixture(t, nil)
	e := sp.Engine
	tr, err := e.Files()
	require.NoError(t, err)
	c := checkOf(t, e, "echo running; while :; do sleep 0.05; done")
	done := make(chan error, 1)
	go func() {
		_, err := tr.Write(context.Background(), files.WriteArgs{Path: "new.txt", Content: "new\n", Check: c})
		done <- err
	}()
	started(t, e)
	require.NoError(t, e.Close(context.Background(), "the test closed it"))
	err = <-done
	require.Error(t, err)
	assert.True(t, fault.HasCode(err, engine.CodeCheckFailed), "%v", err)
	assert.Contains(t, fault.As(err).Reason, "was killed: the test closed it")
	assert.NoFileExists(t, filepath.Join(sp.Root, "new.txt"))
}

// An engine that dies while a check runs leaves the change's receipt
// unfinished: the next engine puts the change back, as for any change a
// stop cut short, ends what the check left running, and does not run the
// check again.
func TestACrashDuringACheckIsPutBackAtTheNextStart(t *testing.T) {
	s := newStopped(t)
	s.f.Config.Sandbox = sandbox.NewNode(nil, []string{sandbox.None}, nil)
	s.f.Policy.Sandbox = sandbox.None
	// the fixture's first engine was made without commands: a second over
	// the same state is the one the test runs a check on
	_ = s.die()
	sp := s.restart(t)
	e := sp.Engine
	ran := filepath.Join(t.TempDir(), "ran")
	tr, err := e.Files()
	require.NoError(t, err)
	c := checkOf(t, e, "echo once >> "+strconv.Quote(ran)+"; while :; do sleep 0.05; done")
	done := make(chan error, 1)
	go func() {
		_, err := tr.Write(context.Background(), files.WriteArgs{Path: "new.txt", Content: "new\n", Check: c})
		done <- err
	}()
	started(t, e)
	require.FileExists(t, filepath.Join(sp.Root, "new.txt"), "the change is in the tree while its check runs")
	row, _ := c.Process()
	_ = s.die()
	next := s.restart(t)
	assert.NoFileExists(t, filepath.Join(next.Root, "new.txt"), "the change was put back")
	rs, err := s.held.ListReceipts(context.Background())
	require.NoError(t, err)
	require.Len(t, rs, 1)
	assert.Equal(t, state.PutBack, rs[0].State)
	groupGone(t, row.PID)
	got, err := s.held.GetProcess(context.Background(), row.ID)
	require.NoError(t, err)
	assert.True(t, got.Ended(), "the check's process is ended at the start")
	<-done // the first engine's call, its check killed, answers
	b, err := os.ReadFile(ran)
	require.NoError(t, err)
	assert.Equal(t, "once\n", string(b), "the check is not run again")
}
