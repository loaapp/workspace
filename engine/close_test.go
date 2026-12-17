package engine_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/engine"
	"github.com/loaapp/workspace/engine/files"
	"github.com/loaapp/workspace/engine/sandbox"
	"github.com/loaapp/workspace/engine/state"
	"github.com/loaapp/workspace/engine/state/memory"
)

// What Close waits for before it removes anything and returns: every
// process it ended reaped, every call that ran one answered (its output's
// file read and let go of), every change to the files finished; and for
// how long: a bound of its own (engine.CloseBound, on the engine's timer),
// whatever the caller's context says. At the bound it stops waiting, removes
// nothing a process still living may use, and says what did not end.

// armed waits (a hang guard of 10s) until a timer of d is armed, and leaves
// it unfired.
func (ts *timers) armed(t *testing.T, d time.Duration) {
	t.Helper()
	guard := time.After(10 * time.Second)
	for {
		ts.mu.Lock()
		for _, x := range ts.asked {
			if x.d == d {
				ts.mu.Unlock()
				return
			}
		}
		ts.mu.Unlock()
		select {
		case <-ts.cond:
		case <-guard:
			t.Fatalf("no timer of %s was armed", d)
		}
	}
}

// heldBlobs is a state whose PutBlob waits for the test's word, saying when
// it is entered: a call that keeps a command's whole output is held there.
type heldBlobs struct {
	state.State
	entered chan []byte
	release chan struct{}
}

func (h *heldBlobs) PutBlob(ctx context.Context, data []byte) (string, error) {
	h.entered <- data
	<-h.release
	return h.State.PutBlob(ctx, data)
}

// reaped says pid is no process, not even one dead and not yet waited for
// (signal 0 reaches a zombie).
func reaped(pid int) bool { return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) }

func pidIn(t *testing.T, path string) int {
	t.Helper()
	exists(t, path)
	b, err := os.ReadFile(path)
	require.NoError(t, err)
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	require.NoError(t, err)
	return pid
}

// A foreground command running when Close is called: Close returns only
// after the command's process has been reaped and its call has answered,
// having read the command's whole output from its file; the workspace's
// temporary directory is removed after that, never before.
func TestCloseWaitsForAForegroundCommandAndItsCall(t *testing.T) {
	f := newShellFixture(t, nil, hosts{})
	ts := newTimers()
	f.withTimers(t, ts, 0)
	held := &heldBlobs{State: memory.New(), entered: make(chan []byte, 1), release: make(chan struct{})}
	f.NewState = func(testing.TB) state.State { return held }
	f.Policy.Shell = &engine.Shell{OutputChars: 200}
	openShell(t, f, "p.cw", sandbox.None)
	sp := f.Space("p.cw")
	temp := filepath.Join(sp.Config.Runtime, "t")

	done := make(chan reply, 1)
	go func() {
		done <- f.call(t, "p.cw", "shell", map[string]any{"command": "seq 1 2000; echo $$ > pid.tmp; mv pid.tmp pid; exec sleep 60"})
	}()
	pid := pidIn(t, filepath.Join(sp.Root, "pid"))

	closed := make(chan error, 1)
	go func() { closed <- sp.Engine.Close(context.Background(), "the test closed it") }()
	data := <-held.entered
	assert.True(t, strings.HasPrefix(string(data), "1\n2\n3\n"), "the call read the output's file whole")
	ts.armed(t, engine.CloseBound)
	select {
	case err := <-closed:
		t.Fatalf("Close returned (%v) while the command's call was still building its reply", err)
	default:
	}
	_, err := os.Stat(temp)
	assert.NoError(t, err, "the temporary directory is there while the call reads under it")

	close(held.release)
	require.NoError(t, <-closed)
	assert.True(t, reaped(pid), "when Close returns the command's process has been reaped")
	select {
	case r := <-done:
		require.Nil(t, r.Error, "%+v", r.Error)
		assert.Contains(t, r.text(t), "killed")
		assert.NotEmpty(t, r.str(t, "output_ref"), "its whole output was kept")
	case <-time.After(30 * time.Second): // a hang guard: the call's goroutine hands its reply over a moment after the engine has answered
		t.Fatal("when Close returns the command's call has answered")
	}
	assert.NoDirExists(t, temp, "the temporary directory is removed once the call has let go of it")
}

// A context already done does not make Close skip its wait or its
// removals: a background process is waited for until its end is recorded,
// and the workspace's directories are removed after it.
func TestCloseWaitsWhateverItsContextSays(t *testing.T) {
	f := newProcFixture(t)
	openShell(t, f.shellFixture, "p.bg", sandbox.None)
	sp := f.Space("p.bg")
	id, _ := f.start(t, "sleep 60")
	row, err := sp.State.GetProcess(context.Background(), id)
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	require.NoError(t, sp.Engine.Close(ctx, "the workspace ended"))
	assert.True(t, reaped(row.PID), "the process was reaped before Close returned")
	row, err = sp.State.GetProcess(context.Background(), id)
	require.NoError(t, err)
	assert.Equal(t, engine.ProcessKilled, row.State, "its end was recorded before Close returned")
	assert.NoDirExists(t, filepath.Join(sp.Config.Runtime, "t"))
	assert.NoDirExists(t, filepath.Join(sp.Config.Runtime, "ports"))
}

// A check running when the engine closes: Close returns after the check's
// process has ended and the change it checked has been put back.
func TestCloseWaitsForACheckAndItsChange(t *testing.T) {
	sp, _ := checkFixture(t, nil)
	e := sp.Engine
	tr, err := e.Files()
	require.NoError(t, err)
	c := checkOf(t, e, "echo $$ > check.tmp; mv check.tmp check.pid; while :; do sleep 0.05; done")
	done := make(chan error, 1)
	go func() {
		_, err := tr.Write(context.Background(), files.WriteArgs{Path: "new.txt", Content: "new\n", Check: c})
		done <- err
	}()
	started(t, e)
	pid := pidIn(t, filepath.Join(sp.Root, "check.pid"))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	require.NoError(t, e.Close(ctx, "the test closed it"))
	assert.True(t, reaped(pid), "the check's process was reaped before Close returned")
	select {
	case err := <-done:
		assert.Error(t, err)
	default:
		t.Fatal("when Close returns the change the check was for has finished")
	}
	assert.NoFileExists(t, filepath.Join(sp.Root, "new.txt"), "and was put back")
}

// At its bound, with a process that does not end, Close stops waiting,
// names what did not end in an *engine.Unfinished, and removes nothing that
// process may still use. Once it has ended, a second Close finds everything
// ended and removes the directories.
func TestCloseAtItsBoundSaysWhatDidNotEnd(t *testing.T) {
	f := newShellFixture(t, nil, hosts{})
	ts := newTimers()
	f.withTimers(t, ts, 0)
	openShell(t, f, "p.cb", sandbox.None)
	sp := f.Space("p.cb")
	r := f.call(t, "p.cb", "shell", map[string]any{"command": "true"})
	require.Nil(t, r.Error, "%+v", r.Error)
	ends := engine.HoldUnended(sp.Engine, "a command that will not die")

	closed := make(chan error, 1)
	go func() { closed <- sp.Engine.Close(context.Background(), "the test closed it") }()
	ts.fire(t, engine.CloseBound)
	err := <-closed
	var u *engine.Unfinished
	require.ErrorAs(t, err, &u)
	require.Len(t, u.Left, 1)
	assert.Equal(t, "a command that will not die", u.Left[0].Command)
	assert.Equal(t, engine.CloseBound, u.Bound)
	assert.Contains(t, err.Error(), "a command that will not die")
	assert.True(t, sp.StateClosed(), "the state is closed all the same: it gives its lock back")
	assert.DirExists(t, filepath.Join(sp.Config.Runtime, "t"), "nothing a process still living may use is removed")
	assert.DirExists(t, filepath.Join(sp.Config.Runtime, "ports"))

	ends()
	require.NoError(t, sp.Engine.Close(context.Background(), "the test closed it again"))
	assert.NoDirExists(t, filepath.Join(sp.Config.Runtime, "t"), "a second Close, with everything ended, removes them")
}

// On nil, Close has removed what the engine made under the runtime
// directory, its temporary and ports directories, whatever is in them; it
// removes the runtime directory itself only when that is then empty, and a
// file of the embedder's own there is left, with the directory, and fails
// nothing.
func TestCloseRemovesWhatItMadeAndLeavesTheEmbeddersOwn(t *testing.T) {
	f := newShellFixture(t, nil, hosts{})
	openShell(t, f, "p.cr", sandbox.None)
	sp := f.Space("p.cr")
	r := f.call(t, "p.cr", "shell", map[string]any{"command": "echo hi > \"$TMPDIR/left-by-a-command\""})
	require.Nil(t, r.Error, "%+v", r.Error)
	mine := filepath.Join(sp.Config.Runtime, "the-embedders-own")
	require.NoError(t, os.WriteFile(mine, []byte("x"), 0o600))

	require.NoError(t, sp.Engine.Close(context.Background(), "the test closed it"))
	assert.NoDirExists(t, filepath.Join(sp.Config.Runtime, "t"), "the temporary directory, with what a command left in it")
	assert.NoDirExists(t, filepath.Join(sp.Config.Runtime, "ports"))
	assert.FileExists(t, mine, "a file of the embedder's own is left")

	g := newShellFixture(t, nil, hosts{})
	openShell(t, g, "p.cr2", sandbox.None)
	sp = g.Space("p.cr2")
	r = g.call(t, "p.cr2", "shell", map[string]any{"command": "true"})
	require.Nil(t, r.Error, "%+v", r.Error)
	require.NoError(t, sp.Engine.Close(context.Background(), "the test closed it"))
	left, _ := os.ReadDir(sp.Config.Runtime)
	var names []string
	for _, x := range left {
		names = append(names, x.Name())
	}
	assert.NoDirExists(t, sp.Config.Runtime, "with nothing of the embedder's in it, the runtime directory goes too: it holds %v", names)
}

// What did not end is named by its program and its command as the
// workspace's output would show it: a value of an exposed secret the
// command line holds is replaced by its label, and the line is bounded.
func TestUnfinishedNamesACommandRedactedAndBounded(t *testing.T) {
	f := newShellFixture(t, nil, hosts{})
	ts := newTimers()
	f.withTimers(t, ts, 0)
	openShell(t, f, "p.cu", sandbox.None)
	sp := f.Space("p.cu")
	r := f.call(t, "p.cu", "shell", map[string]any{"command": "true"})
	require.Nil(t, r.Error, "%+v", r.Error)
	long := "curl -H 'Authorization: tok-sekrit-value' https://example.test/" + strings.Repeat("x", 400)
	ends := engine.HoldUnendedWith(sp.Engine, long, map[string]string{"[API_TOKEN]": "tok-sekrit-value"})
	defer ends()
	closed := make(chan error, 1)
	go func() { closed <- sp.Engine.Close(context.Background(), "the test closed it") }()
	ts.fire(t, engine.CloseBound)
	var u *engine.Unfinished
	require.ErrorAs(t, <-closed, &u)
	require.Len(t, u.Left, 1)
	got := u.Left[0].Command
	assert.NotContains(t, got, "tok-sekrit-value", "the value is never named")
	assert.Contains(t, got, "[API_TOKEN]")
	assert.LessOrEqual(t, len(got), engine.UnendedChars+len("…"), "bounded")
	assert.NotContains(t, u.Error(), "tok-sekrit-value")
}

// A background process the close kills is recorded killed, with the close's
// reason, even when its end is seen after its group is signalled and before
// the close has gone on to the next step.
func TestAProcessTheCloseKillsIsRecordedKilledWhateverWhenItsEndIsSeen(t *testing.T) {
	f := newProcFixture(t)
	openShell(t, f.shellFixture, "p.bg", sandbox.None)
	sp := f.Space("p.bg")
	id, _ := f.start(t, "sleep 60")

	signalled, release := make(chan struct{}), make(chan struct{})
	engine.OnDropKilledGroups(sp.Engine, func() {
		close(signalled)
		<-release
	})
	changed := sp.Engine.Changed(id)
	closed := make(chan error, 1)
	go func() { closed <- sp.Engine.Close(context.Background(), "the workspace ended") }()

	<-signalled
	<-changed // its end is recorded while the close is held
	row, err := sp.State.GetProcess(context.Background(), id)
	close(release)
	require.NoError(t, <-closed)
	require.NoError(t, err)
	assert.Equal(t, engine.ProcessKilled, row.State, "reason %q", row.Reason)
	assert.Equal(t, "the workspace ended", row.Reason)
}
