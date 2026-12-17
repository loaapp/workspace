package engine_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/engine"
	"github.com/loaapp/workspace/engine/fault"
	"github.com/loaapp/workspace/engine/sandbox"
	"github.com/loaapp/workspace/engine/state"
	"github.com/loaapp/workspace/engine/state/memory"

	"github.com/loaapp/workspace/internal/testenv"
)

// wakes is the engine's wake (Config.Events): each time it says the
// workspace has events, signalled on a channel.
type wakes struct {
	sent chan uint64
}

func newWakes() *wakes { return &wakes{sent: make(chan uint64, 256)} }

func (n *wakes) take(_ context.Context, upTo uint64) error {
	n.sent <- upTo
	return nil
}

type procFixture struct {
	*shellFixture
	ts *timers
	n  *wakes
	// read is the test's place in p.bg's events, as an embedder commits it;
	// seen every event it has read.
	read engine.Cursor
	seen []engine.Event
	// lines is each line a foreground command wrote, as the engine's capture
	// took it (Config.Output): a test waits on one before it reads the capture
	lines chan string
}

func newProcFixture(t *testing.T) *procFixture {
	t.Helper()
	f := newShellFixture(t, nil, hosts{})
	ts, n := newTimers(), newWakes()
	lines := make(chan string, 256)
	f.Config.IsSecretRef, f.Config.Secrets = nil, nil
	f.Config.After, f.Config.Events = ts.after, n.take
	f.Config.Output = func(_ string, chunk []byte) {
		select {
		case lines <- string(chunk):
		default:
		}
	}
	return &procFixture{shellFixture: f, ts: ts, n: n, lines: lines}
}

// start starts a background command on the workspace p.bg and answers its
// process id, firing the first second's timer.
func (f *procFixture) start(t *testing.T, command string) (string, reply) {
	t.Helper()
	done := make(chan reply, 1)
	go func() { done <- f.call(t, "p.bg", "shell", map[string]any{"command": command, "background": true}) }()
	f.ts.fire(t, time.Second)
	r := <-done
	require.Nil(t, r.Error, "%+v", r.Error)
	return r.str(t, "process"), r
}

// wait asks whether a condition holds on a process now.
func (f *procFixture) wait(t *testing.T, args map[string]any) reply {
	t.Helper()
	args["action"] = "wait"
	return f.call(t, "p.bg", "process", args)
}

// event reads p.bg's events, as an embedder's step does, until one of kind
// for process is among them, and answers it. It waits on the engine's wake
// (a hang guard of 10s), never on time: an event is a fact.
func (f *procFixture) event(t *testing.T, kind, process string) engine.Event {
	t.Helper()
	guard := time.After(10 * time.Second)
	for {
		r, err := f.eng(t, "p.bg").EventsAfter(context.Background(), f.read, 0)
		require.NoError(t, err)
		require.False(t, r.Gap, "the test's reader met a gap at %+v (newest %d)", f.read, r.Last)
		f.read.Epoch = r.At.Epoch
		for _, ev := range r.Events {
			require.Equal(t, f.read.Seq+1, ev.Seq, "the numbers have no gaps")
			// one event at a time, so that an event after the one asked for
			// is still there for the next ask
			f.read.Seq = ev.Seq
			f.seen = append(f.seen, ev)
			if ev.Kind == kind && ev.Process == process {
				return ev
			}
		}
		select {
		case <-f.n.sent:
		case <-guard:
			t.Fatalf("no %s event came for %s; read so far: %+v", kind, process, f.seen)
		}
	}
}

// processes is the workspace's processes as its list shows them.
func (f *procFixture) processes(t *testing.T) map[string]engine.ProcessView {
	t.Helper()
	list := f.call(t, "p.bg", "process", map[string]any{"action": "list"})
	require.Nil(t, list.Error, "%+v", list.Error)
	var vs []engine.ProcessView
	require.NoError(t, json.Unmarshal(list.Result["processes"], &vs))
	out := map[string]engine.ProcessView{}
	for _, v := range vs {
		out[v.ID] = v
	}
	return out
}

// A background command (docs/coding-tools-design.md §2.8) answers at once
// with its id and its first second of output and lives on; list shows it,
// output reads its tail, kill ends its group; the workspace's projection
// carries the processes; its start and its end are events of the workspace.
func TestABackgroundProcessLivesOnUntilKilled(t *testing.T) {
	f := newProcFixture(t)
	openShell(t, f.shellFixture, "p.bg", sandbox.None)
	id, r := f.start(t, "echo booting; echo ready; sleep 60")
	assert.Equal(t, "p1", id)
	assert.Equal(t, "coding.process", r.Fact.Kind)
	require.Len(t, r.State.Processes, 1)
	assert.Equal(t, engine.ProcessRunning, r.State.Processes[0].State)
	started := f.event(t, engine.EventStarted, "p1")
	assert.Equal(t, uint64(1), started.Seq, "a workspace's first event is number 1")

	list := f.call(t, "p.bg", "process", map[string]any{"action": "list"})
	require.Nil(t, list.Error)
	assert.Contains(t, list.text(t), "p1")
	assert.Contains(t, list.text(t), "sleep 60")

	// the output reaches the capture as the process writes it: read until it is there
	guard := time.After(10 * time.Second)
	for {
		out := f.call(t, "p.bg", "process", map[string]any{"action": "output", "id": "p1"})
		require.Nil(t, out.Error, "%+v", out.Error)
		if strings.Contains(out.text(t), "ready") {
			assert.Contains(t, out.text(t), "booting")
			break
		}
		select {
		case <-guard:
			t.Fatalf("the output never showed: %s", out.text(t))
		default:
			runtime.Gosched()
		}
	}

	kill := f.call(t, "p.bg", "process", map[string]any{"action": "kill", "id": "p1"})
	require.Nil(t, kill.Error, "%+v", kill.Error)
	ended := f.event(t, engine.EventExited, "p1")
	assert.Equal(t, engine.ProcessKilled, ended.State)
	assert.Equal(t, "killed by request", ended.Reason)
	assert.Equal(t, engine.ProcessKilled, f.processes(t)["p1"].State, "the list says what the event said")
	row, err := f.Space("p.bg").State.GetProcess(context.Background(), "p1")
	require.NoError(t, err)
	assert.Equal(t, engine.ProcessKilled, row.State)
	gone(t, row.PID)

	_, r2 := f.start(t, "echo quick")
	quick := f.event(t, engine.EventExited, r2.str(t, "process"))
	assert.Equal(t, engine.ProcessExited, quick.State)
	assert.Zero(t, quick.Exit)
	row, err = f.Space("p.bg").State.GetProcess(context.Background(), r2.str(t, "process"))
	require.NoError(t, err)
	assert.Equal(t, engine.ProcessExited, row.State)
	assert.Zero(t, row.Exit)
}

// wait holds nothing: on a process that runs it answers waiting, with the
// workspace's newest event number. The process's end is an event, and wait
// then answers the exit code.
func TestWaitAnswersWhatIsTrueNowAndTheExitIsAnEvent(t *testing.T) {
	f := newProcFixture(t)
	openShell(t, f.shellFixture, "p.bg", sandbox.None)
	w := f.Space("p.bg")
	id, _ := f.start(t, "while [ ! -e go ]; do sleep 0.05; done; exit 7")
	f.event(t, engine.EventStarted, id)
	now := f.wait(t, map[string]any{"id": id, "until": "exit"})
	require.Nil(t, now.Error, "%+v", now.Error)
	assert.Equal(t, "true", string(now.Result["waiting"]), "it runs: nothing is held, and the answer says so")
	var at engine.Cursor
	require.NoError(t, json.Unmarshal(now.Result["events"], &at))
	assert.Equal(t, f.read, at, "with the place the workspace's events stand at")
	assert.Empty(t, now.Result["exit"])

	require.NoError(t, os.WriteFile(filepath.Join(w.Root, "go"), nil, 0o644))
	ended := f.event(t, engine.EventExited, id)
	assert.Equal(t, engine.ProcessExited, ended.State)
	assert.Equal(t, 7, ended.Exit)

	// a process that ended answers at once
	now = f.wait(t, map[string]any{"id": id, "until": "exit"})
	require.Nil(t, now.Error)
	assert.Empty(t, now.Result["waiting"])
	assert.Equal(t, float64(7), jsonNum(t, now.Result["exit"]))
	// and a condition that can no longer hold says so
	now = f.wait(t, map[string]any{"id": id, "until": "listening"})
	require.Nil(t, now.Error)
	assert.Empty(t, now.Result["waiting"])
	assert.Contains(t, now.text(t), "before it was listening")
}

func jsonNum(t *testing.T, raw json.RawMessage) float64 {
	t.Helper()
	var n float64
	require.NoError(t, json.Unmarshal(raw, &n), string(raw))
	return n
}

// A watch is a pattern watched in a process's output: the first line that
// matches is an event carrying the line and where it begins. The ports a
// process listens on are read on the watcher's tick and are an event too.
func TestAWatchsMatchAndListeningAreEvents(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		testenv.Skip(t, "python3 is not on this machine's PATH: the test's dev server is a python one-liner")
	}
	f := newProcFixture(t)
	openShell(t, f.shellFixture, "p.bg", sandbox.None)
	w := f.Space("p.bg")
	id, _ := f.start(t, py+` -u -c "
import socket,time,os
while not os.path.exists('go'): time.sleep(0.05)
print('compiling'); print('Local: http://localhost:%d/' % 0)
s=socket.socket(); s.bind(('127.0.0.1',0)); s.listen()
open('port','w').write(str(s.getsockname()[1]))
print('ready on', s.getsockname()[1], flush=True)
time.sleep(60)"`)
	// a pattern nobody watches: the lines printed so far are read once, and nothing is left watching
	out := f.wait(t, map[string]any{"id": id, "until": "output", "pattern": `ready on \d+`})
	require.Nil(t, out.Error, "%+v", out.Error)
	assert.Equal(t, "true", string(out.Result["waiting"]))
	assert.Empty(t, f.processes(t)[id].Watches)

	watch := f.call(t, "p.bg", "process", map[string]any{"action": "watch", "id": id, "name": "ready", "pattern": `ready on \d+`})
	require.Nil(t, watch.Error, "%+v", watch.Error)
	assert.Equal(t, "false", string(watch.Result["matched"]))
	require.NoError(t, os.WriteFile(filepath.Join(w.Root, "go"), nil, 0o644))
	m := f.event(t, engine.EventMatched, id)
	assert.Equal(t, "ready", m.Watch)
	assert.Contains(t, m.Line, "ready on")
	assert.Equal(t, int64(len("compiling\nLocal: http://localhost:0/\n")), m.Offset, "where the line begins in the output")

	// what the event carried, the list carries: a reader that met a gap loses nothing
	ws := f.processes(t)[id].Watches
	require.Len(t, ws, 1)
	assert.Equal(t, engine.Watch{Name: "ready", Pattern: `ready on \d+`, Matched: true, Line: m.Line, Offset: m.Offset}, ws[0])
	// and wait answers it, by the watch's name or by its pattern
	for _, by := range []map[string]any{{"name": "ready"}, {"pattern": `ready on \d+`}} {
		by["id"], by["until"] = id, "output"
		got := f.wait(t, by)
		require.Nil(t, got.Error, "%+v", got.Error)
		assert.Equal(t, m.Line, got.str(t, "line"))
		assert.Equal(t, "ready", got.str(t, "watch"))
	}

	b, err := os.ReadFile(filepath.Join(w.Root, "port"))
	require.NoError(t, err)
	port, _ := strconv.Atoi(string(b))
	require.NoError(t, f.eng(t, "p.bg").Watch(context.Background())) // the watcher's tick reads the table
	l := f.event(t, engine.EventListening, id)
	assert.Contains(t, l.Ports, port)
	listen := f.wait(t, map[string]any{"id": id, "until": "listening"})
	require.Nil(t, listen.Error)
	assert.Equal(t, float64(port), jsonNum(t, listen.Result["port"]))
	row, _ := f.Space("p.bg").State.GetProcess(context.Background(), id)
	assert.Contains(t, row.Ports, port)
	assert.Contains(t, f.eng(t, "p.bg").BoundPorts(), port, "the proxy admits it now")
}

// Watches declared when a command starts see its output from the first
// line; one added later counts the lines already printed and answers at
// once what is already true.
func TestWatchesDeclaredAtTheStartAndAddedLater(t *testing.T) {
	f := newProcFixture(t)
	openShell(t, f.shellFixture, "p.bg", sandbox.None)
	done := make(chan reply, 1)
	go func() {
		done <- f.call(t, "p.bg", "shell", map[string]any{"command": "echo booting; echo listening on 5173; echo ready in 300 ms; sleep 60", "background": true,
			"watch": []map[string]any{{"name": "port", "pattern": `listening on \d+`}, {"name": "ready", "pattern": "^ready in"}}})
	}()
	f.ts.fire(t, time.Second)
	r := <-done
	require.Nil(t, r.Error, "%+v", r.Error)
	id := r.str(t, "process")

	got := map[string]engine.Event{}
	for len(got) < 2 {
		ev := f.event(t, engine.EventMatched, id)
		got[ev.Watch] = ev
	}
	assert.Equal(t, "listening on 5173", got["port"].Line)
	assert.Equal(t, int64(len("booting\n")), got["port"].Offset)
	assert.Equal(t, "ready in 300 ms", got["ready"].Line)
	assert.Equal(t, int64(len("booting\nlistening on 5173\n")), got["ready"].Offset)

	// added later, on a line already printed: answered in the same call, and raised as an event
	late := f.call(t, "p.bg", "process", map[string]any{"action": "watch", "id": id, "name": "boot", "pattern": "^booting$"})
	require.Nil(t, late.Error, "%+v", late.Error)
	assert.Equal(t, "true", string(late.Result["matched"]))
	assert.Equal(t, "booting", late.str(t, "line"))
	assert.Equal(t, float64(0), jsonNum(t, late.Result["offset"]))
	ev := f.event(t, engine.EventMatched, id)
	assert.Equal(t, "boot", ev.Watch)
	assert.Equal(t, float64(ev.Seq), jsonNum(t, late.Result["event"]), "the reply names the event it raised")
	assert.Len(t, f.processes(t)[id].Watches, 3)
}

// A process's watches are keyed by their pattern, so several waits on one
// pattern are one watch and nothing needs removing. A process has at most
// sixteen; a command is started with at most four.
func TestAWatchIsKeyedByItsPatternAndWatchesAreBounded(t *testing.T) {
	f := newProcFixture(t)
	openShell(t, f.shellFixture, "p.bg", sandbox.None)
	id, _ := f.start(t, "sleep 60")
	watch := func(name, pattern string) reply {
		return f.call(t, "p.bg", "process", map[string]any{"action": "watch", "id": id, "name": name, "pattern": pattern})
	}
	first := watch("call-1", "ready")
	require.Nil(t, first.Error, "%+v", first.Error)
	again := watch("call-2", "ready")
	require.Nil(t, again.Error, "%+v", again.Error)
	assert.Equal(t, "call-1", again.str(t, "watch"), "the watch there is answers, under the name it has")
	assert.Len(t, f.processes(t)[id].Watches, 1)

	clash := watch("call-1", "another pattern")
	require.NotNil(t, clash.Error, "a name another watch has")
	assert.Equal(t, engine.CodeWatchName, clash.Error.Code)

	for i := 1; i < engine.MaxWatches; i++ {
		require.Nil(t, watch(fmt.Sprintf("w%d", i), fmt.Sprintf("pattern %d", i)).Error)
	}
	over := watch("one-too-many", "a seventeenth pattern")
	require.NotNil(t, over.Error)
	assert.Equal(t, engine.CodeTooMany, over.Error.Code)
	assert.Contains(t, over.Error.Reason, fmt.Sprint(engine.MaxWatches))
	require.Nil(t, watch("call-3", "ready").Error, "a pattern already watched still answers at the bound")

	five := []map[string]any{}
	for i := range engine.MaxDeclaredWatches + 1 {
		five = append(five, map[string]any{"name": fmt.Sprintf("d%d", i), "pattern": fmt.Sprintf("declared %d", i)})
	}
	started := f.call(t, "p.bg", "shell", map[string]any{"command": "sleep 60", "background": true, "watch": five})
	require.NotNil(t, started.Error, "five watches at the start")
	assert.Contains(t, started.Error.Reason, fmt.Sprint(engine.MaxDeclaredWatches))
	twice := f.call(t, "p.bg", "shell", map[string]any{"command": "sleep 60", "background": true,
		"watch": []map[string]any{{"name": "a", "pattern": "x"}, {"name": "b", "pattern": "x"}}})
	require.NotNil(t, twice.Error, "one pattern twice at the start")
	assert.Len(t, f.processes(t), 1, "a command whose watches are refused does not start")
}

// What wait and watch cannot judge is refused, naming the argument; a watch
// is added to a running process only.
func TestWaitAndWatchRefuseWhatTheyCannotJudge(t *testing.T) {
	f := newProcFixture(t)
	openShell(t, f.shellFixture, "p.bg", sandbox.None)
	id, _ := f.start(t, "sleep 60")
	for name, args := range map[string]map[string]any{
		"an unknown condition":            {"id": id, "until": "never"},
		"a pattern that does not compile": {"id": id, "until": "output", "pattern": "("},
		"output with nothing to match":    {"id": id, "until": "output"},
		"a watch the process has not":     {"id": id, "until": "output", "name": "nope"},
		"a process there is not":          {"id": "p99", "until": "exit"},
	} {
		assert.NotNil(t, f.wait(t, args).Error, name)
	}
	// a wait's timeout is the embedder's: sent anyway, it changes nothing
	still := f.wait(t, map[string]any{"id": id, "until": "exit", "timeout": 30})
	require.Nil(t, still.Error)
	assert.Equal(t, "true", string(still.Result["waiting"]))

	kill := f.call(t, "p.bg", "process", map[string]any{"action": "kill", "id": id})
	require.Nil(t, kill.Error, "%+v", kill.Error)
	ended := f.call(t, "p.bg", "process", map[string]any{"action": "watch", "id": id, "name": "late", "pattern": "x"})
	require.NotNil(t, ended.Error, "a watch on a process that has ended")
	assert.Equal(t, engine.CodeProcessState, ended.Error.Code)
	gone := f.call(t, "p.bg", "process", map[string]any{"action": "notice"})
	require.NotNil(t, gone.Error, "the notice action is gone")
}

// A foreground command past its timeout under on_timeout background (the
// default) is not killed: it becomes a process the agent may wait on.
func TestAnOverrunBecomesABackgroundProcess(t *testing.T) {
	f := newProcFixture(t)
	f.Policy.Shell = &engine.Shell{Timeout: engine.Duration(5 * time.Second)}
	openShell(t, f.shellFixture, "p.bg", sandbox.None)
	w := f.Space("p.bg")
	done := make(chan reply, 1)
	go func() {
		done <- f.call(t, "p.bg", "shell", map[string]any{"command": "echo slow start; touch ready; sleep 60"})
	}()
	exists(t, filepath.Join(w.Root, "ready"))
	// the file says the command ran, not that its output was read: the
	// capture takes a line when its reader gets to the pipe, and a loaded
	// runner fired the timeout first (CI, 2026-11-10). Wait for the line.
	for got := false; !got; {
		select {
		case l := <-f.lines:
			got = strings.Contains(l, "slow start")
		case <-time.After(10 * time.Second):
			t.Fatal("the command's first line never reached the capture")
		}
	}
	f.ts.fire(t, 5*time.Second)
	r := <-done
	require.Nil(t, r.Error, "%+v", r.Error)
	assert.Equal(t, "true", string(r.Result["timed_out"]))
	id := r.str(t, "process")
	require.NotEmpty(t, id)
	assert.Contains(t, r.text(t), "still running")
	assert.Contains(t, r.str(t, "output"), "slow start")
	row, err := f.Space("p.bg").State.GetProcess(context.Background(), id)
	require.NoError(t, err)
	assert.Equal(t, engine.ProcessRunning, row.State)
}

// The limits: at most 8 background processes running in a workspace; the
// processes die with the workspace, their rows killed.
func TestProcessLimitsAndTheWorkspacesEnd(t *testing.T) {
	f := newProcFixture(t)
	openShell(t, f.shellFixture, "p.bg", sandbox.None)
	var pids []int
	for i := 0; i < engine.MaxProcesses; i++ {
		id, _ := f.start(t, "sleep 60")
		row, err := f.Space("p.bg").State.GetProcess(context.Background(), id)
		require.NoError(t, err)
		pids = append(pids, row.PID)
	}
	over := f.call(t, "p.bg", "shell", map[string]any{"command": "sleep 60", "background": true})
	require.NotNil(t, over.Error)
	assert.Contains(t, over.Error.Reason, fmt.Sprint(engine.MaxProcesses))

	require.NoError(t, f.eng(t, "p.bg").Close(context.Background(), "the workspace ended"))
	assert.True(t, f.Space("p.bg").StateClosed(), "the engine closed its state, which gives its lock back")
	for _, pid := range pids {
		gone(t, pid)
	}
	rows, err := f.Space("p.bg").State.ListProcesses(context.Background())
	require.NoError(t, err)
	for _, r := range rows {
		assert.Equal(t, engine.ProcessKilled, r.State, r.ID)
	}
}

// An engine at its start finds the processes its state says were running,
// which an engine that stopped left: they are killed and marked lost, and
// an event says so in the new engine's numbering. A reader whose number is from before the
// engine started meets a gap, and the list of processes tells it what the
// events would have.
func TestAStartingWatcherEndsWhatACrashLeft(t *testing.T) {
	f := newProcFixture(t)
	openShell(t, f.shellFixture, "p.bg", sandbox.None)
	// the orphan says it runs before the new engine looks: right after a start the
	// kernel shows an empty command line for a moment (the new image's
	// arguments are not mapped yet), the engine then finds no match and leaves
	// the process alone, which a loaded runner hit (CI, 2026-11-10)
	orphan := exec.Command("/bin/sh", "-c", "echo up; sleep 60")
	orphan.SysProcAttr = sysProcGroup()
	up, err := orphan.StdoutPipe()
	require.NoError(t, err)
	require.NoError(t, orphan.Start())
	line, err := bufio.NewReader(up).ReadString('\n')
	require.NoError(t, err)
	require.Equal(t, "up\n", line)
	// the orphan's own wait is the fact that it died: polling kill(pid, 0)
	// answers nil for a zombie until it is reaped, and on a loaded runner
	// the reap lagged the group's kill past the guard once (CI, 2026-11-10)
	waited := make(chan struct{})
	go func() { _ = orphan.Wait(); close(waited) }()
	p := engine.Process{ID: "p1", Command: "sleep 60", PID: orphan.Process.Pid,
		State: engine.ProcessRunning, StartedAt: f.Clock.Now(),
		Watches: []engine.Watch{{Name: "ready", Pattern: "^up$", Matched: true, Line: "up", Offset: 0}}}
	_, _, err = f.Space("p.bg").State.CreateProcess(context.Background(), p)
	require.NoError(t, err)
	// the engine that held the workspace is gone without closing, and another
	// is constructed over the same tree and state
	_, err = f.Restart(t, "p.bg")
	require.NoError(t, err)
	select {
	case n := <-f.n.sent:
		t.Fatalf("the engine woke its embedder (%d) while it was being constructed, before the embedder held it", n)
	default:
	}
	require.NoError(t, f.eng(t, "p.bg").Watch(context.Background()))
	select {
	case n := <-f.n.sent:
		assert.Equal(t, uint64(1), n, "the wake that was owed is made at the first tick")
	case <-time.After(10 * time.Second):
		t.Fatal("the wake for what the start found was never made")
	}
	// the row first: a row still running means the start never saw it, a
	// lost row with the process alive means it saw it and did not kill
	rowNow, _ := f.Space("p.bg").State.GetProcess(context.Background(), "p1")
	select {
	case <-waited:
	case <-time.After(10 * time.Second):
		// what the runner shows when the orphan is still there: its state and
		// group, whether its command line holds the command the start matched,
		// and whether a kill of its group is even permitted from here
		pid := orphan.Process.Pid
		stat, _ := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
		cmdline, _ := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
		pgid, pgerr := syscall.Getpgid(pid)
		killErr := syscall.Kill(-pid, 0)
		t.Fatalf("process %d outlived its group's kill: row state after the start=%q reason=%q; stat=%q cmdline=%q pgid=%d (%v) kill(-pid, 0)=%v",
			pid, rowNow.State, rowNow.Reason, strings.TrimSpace(string(stat)), strings.ReplaceAll(string(cmdline), "\x00", " "), pgid, pgerr, killErr)
	}
	row, _ := f.Space("p.bg").State.GetProcess(context.Background(), "p1")
	assert.Equal(t, engine.ProcessLost, row.State)
	lost := f.event(t, engine.EventLost, "p1")
	assert.Equal(t, engine.ProcessLost, lost.State)
	assert.NotEmpty(t, lost.Reason)

	// an embedder whose committed place is from before the restart, at a
	// number below the newest: the epoch is what tells it
	stale, err := f.eng(t, "p.bg").EventsAfter(context.Background(), engine.Cursor{Epoch: "before-the-restart", Seq: 0}, 0)
	require.NoError(t, err)
	assert.True(t, stale.Gap)
	assert.Empty(t, stale.Events)
	assert.Equal(t, f.read, stale.At, "it goes on from the newest place")
	// and loses nothing: the list has the state, the reason and the watch's match
	v := f.processes(t)["p1"]
	assert.Equal(t, engine.ProcessLost, v.State)
	assert.Equal(t, lost.Reason, v.Reason)
	require.Len(t, v.Watches, 1)
	assert.True(t, v.Watches[0].Matched)
	assert.Equal(t, "up", v.Watches[0].Line)
	// wait answers from the row too
	ended := f.wait(t, map[string]any{"id": "p1", "until": "exit"})
	require.Nil(t, ended.Error)
	assert.Contains(t, ended.text(t), "lost")
}

func sysProcGroup() *syscall.SysProcAttr { return &syscall.SysProcAttr{Setpgid: true} }

// At most four commands run at once in one workspace; the fifth is
// refused, retryable, until one ends.
func TestAtMostFourCommandsRunAtOnce(t *testing.T) {
	f := newProcFixture(t)
	openShell(t, f.shellFixture, "p.bg", sandbox.None)
	w := f.Space("p.bg")
	done := make(chan reply, engine.MaxCommands)
	for i := 0; i < engine.MaxCommands; i++ {
		go func() {
			done <- f.call(t, "p.bg", "shell", map[string]any{"command": fmt.Sprintf("touch started%d; while [ ! -e go ]; do sleep 0.05; done", i)})
		}()
	}
	for i := 0; i < engine.MaxCommands; i++ {
		exists(t, filepath.Join(w.Root, fmt.Sprintf("started%d", i)))
	}
	over := f.call(t, "p.bg", "shell", map[string]any{"command": "true"})
	require.NotNil(t, over.Error)
	assert.Equal(t, engine.CodeTooMany, over.Error.Code)
	require.NoError(t, os.WriteFile(filepath.Join(w.Root, "go"), nil, 0o644))
	for i := 0; i < engine.MaxCommands; i++ {
		r := <-done
		require.Nil(t, r.Error, "%+v", r.Error)
	}
	again := f.call(t, "p.bg", "shell", map[string]any{"command": "true"})
	require.Nil(t, again.Error, "%+v", again.Error)
}

// Every reader of a process's output answers it in every stage of the process's
// ending. The monitor stores the whole output in the state, removes the spill,
// takes the snapshot after, records the row as ended, raises the event, then
// closes the process's ended channel; the readers take the spill while it is there
// and the state when it is gone (engine.openSpill). The stages no test can wait
// for are made by hand (EndTheProcessBeforeItsRow, AProcessWhoseSpillIsGoneAndRowIsNotEnded): A, spill removed and output
// stored, row not yet ended; B, row ended, channel open. The stage with the
// spill present is every test that reads a running process; the stage after the
// channel closes and the restart are read here as well.
func TestEveryReaderOfAnOutputAnswersInEveryStageOfTheEnding(t *testing.T) {
	const want = "first\nlast\n"
	stages := []struct {
		name    string
		stageA  bool // spill removed, output stored, row not ended (a made process)
		stageB  bool // row ended, channel open (a real one, its channel reopened)
		restart bool
	}{
		{name: "A: spill removed, output stored, row not ended", stageA: true},
		{name: "B: row ended, channel open", stageB: true},
		{name: "channel closed"},
		{name: "after a restart", restart: true},
	}
	for _, st := range stages {
		t.Run(st.name, func(t *testing.T) {
			f := newProcFixture(t)
			openShell(t, f.shellFixture, "p.bg", sandbox.None)
			var id string
			if st.stageA {
				var restore func()
				var err error
				id, restore, err = engine.AProcessWhoseSpillIsGoneAndRowIsNotEnded(f.Space("p.bg").Engine, want)
				require.NoError(t, err)
				defer restore()
			} else {
				id, _ = f.start(t, "echo first; echo last")
				f.event(t, engine.EventExited, id)
			}
			if st.restart {
				_, err := f.Restart(t, "p.bg")
				require.NoError(t, err)
			}
			e := f.Space("p.bg").Engine
			if st.stageB {
				restore, ok := engine.EndTheProcessBeforeItsRow(e, id)
				require.True(t, ok, "the monitor finished")
				defer restore()
			}
			ctx := context.Background()

			// process_output
			out := f.call(t, "p.bg", "process", map[string]any{"action": "output", "id": id})
			require.Nil(t, out.Error, "%+v", out.Error)
			assert.Contains(t, out.text(t), "1: first")
			assert.Contains(t, out.text(t), "2: last")

			// the shell's head and tail, and process_output's paging: Engine.Output
			whole, err := e.Output(ctx, id, 0, 1<<20)
			require.NoError(t, err)
			assert.Equal(t, want, string(whole.Bytes))
			assert.Equal(t, int64(len(want)), whole.Total)
			tail, err := e.Output(ctx, id, -1, 5)
			require.NoError(t, err)
			assert.Equal(t, "last\n", string(tail.Bytes))

			// the embedder's wait on an output match (Engine.Await), which reads the output
			// from an offset; the process_wait action matches the lines in the process's
			// memory (p.printed), which no stage of the ending touches
			aw, err := e.Await(ctx, id, engine.Condition{Until: engine.UntilOutput, Pattern: "^last"})
			require.NoError(t, err)
			assert.True(t, aw.Met, "the line is in the output whatever stage the ending is at")
			assert.Equal(t, "last", aw.Line)
			assert.Equal(t, int64(6), aw.Offset)

			// process_list: the rows alone, which say what the row says
			listed := f.processes(t)
			require.Contains(t, listed, id)
			if st.stageA {
				assert.Equal(t, engine.ProcessRunning, listed[id].State, "the row is not yet ended in stage A")
			} else {
				assert.NotEqual(t, engine.ProcessRunning, listed[id].State)
			}
		})
	}
}

// observedState is a state that fails the next puts of an output, and says whether the
// process's spill was still there at each put.
type observedState struct {
	state.State
	mu       sync.Mutex
	failures int
	partial  bool // a refused put first writes half of what it was given
	spill    func(id string) string
	puts     []bool
}

func (o *observedState) AppendOutput(ctx context.Context, id string, b []byte) error {
	o.mu.Lock()
	_, err := os.Stat(o.spill(id))
	o.puts = append(o.puts, err == nil)
	fail := o.failures > 0
	if fail {
		o.failures--
	}
	o.mu.Unlock()
	if fail {
		if o.partial {
			_ = o.State.AppendOutput(ctx, id, b[:len(b)/2])
		}
		return fault.Unavailable("state: append_output", errors.New("the state refused the put"))
	}
	return o.State.AppendOutput(ctx, id, b)
}

func (o *observedState) seen() []bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]bool(nil), o.puts...)
}

func observedFixture(t *testing.T, failures int) (*procFixture, *observedState) {
	t.Helper()
	f := newProcFixture(t)
	obs := &observedState{State: memory.New(), failures: failures}
	obs.spill = func(id string) string { return engine.SpillOf(f.Space("p.bg").Engine, id) }
	f.NewState = func(testing.TB) state.State { return obs }
	openShell(t, f.shellFixture, "p.bg", sandbox.None)
	return f, obs
}

func readsWhole(t *testing.T, f *procFixture, id string) {
	t.Helper()
	out := f.call(t, "p.bg", "process", map[string]any{"action": "output", "id": id})
	require.Nil(t, out.Error, "%+v", out.Error)
	assert.Contains(t, out.text(t), "1: first")
	assert.Contains(t, out.text(t), "2: last")
	whole, err := f.Space("p.bg").Engine.Output(context.Background(), id, 0, 1<<20)
	require.NoError(t, err)
	assert.Equal(t, "first\nlast\n", string(whole.Bytes))
}

// The monitor removes a process's spill only after its output is stored: the state is
// asked while the spill is still there, so that one of the two always has the output.
// Moving the removal before the store fails this.
func TestTheSpillIsRemovedOnlyAfterTheOutputIsStored(t *testing.T) {
	f, obs := observedFixture(t, 0)
	id, _ := f.start(t, "echo first; echo last")
	f.event(t, engine.EventExited, id)
	assert.Equal(t, []bool{true}, obs.seen(), "the spill was there at the put")
	_, err := os.Stat(engine.SpillOf(f.Space("p.bg").Engine, id))
	assert.True(t, os.IsNotExist(err), "and is gone once the output is stored")
	readsWhole(t, f, id)
}

// A put that fails once is offered again, and the whole output is readable after, and after
// a restart (the wait's match over the stored output too).
func TestAFailedPutOfTheOutputIsOfferedAgain(t *testing.T) {
	f, obs := observedFixture(t, 1)
	id, _ := f.start(t, "echo first; echo last")
	f.event(t, engine.EventExited, id)
	assert.Equal(t, []bool{true, true}, obs.seen(), "the second put found the spill still there")
	readsWhole(t, f, id)

	_, err := f.Restart(t, "p.bg")
	require.NoError(t, err)
	readsWhole(t, f, id)
	w := f.wait(t, map[string]any{"id": id, "until": "output", "pattern": "^last"})
	require.Nil(t, w.Error, "%+v", w.Error)
	assert.Equal(t, `"last"`, string(w.Result["line"]), "the wait's match reads the stored output of a process of an earlier engine")
}

// When the state refused the output for good and the engine is restarted, the output is gone
// and the readers say it was not stored, which is not the same as printing nothing; the row
// records it at the ending.
func TestAnOutputThatCouldNotBeStoredIsSaidSoAfterARestart(t *testing.T) {
	f, _ := observedFixture(t, 100)
	id, _ := f.start(t, "echo first; echo last")
	f.event(t, engine.EventExited, id)
	row, err := f.Space("p.bg").State.GetProcess(context.Background(), id)
	require.NoError(t, err)
	assert.NotEmpty(t, row.OutputLost, "the row says the output was not stored")

	_, err = f.Restart(t, "p.bg")
	require.NoError(t, err)
	out := f.call(t, "p.bg", "process", map[string]any{"action": "output", "id": id})
	require.Nil(t, out.Error, "%+v", out.Error)
	assert.Contains(t, out.text(t), "not stored")
	assert.NotContains(t, out.text(t), "printed nothing")
	_, err = f.Space("p.bg").Engine.Output(context.Background(), id, 0, 100)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not stored")
}

// A put that fails after writing part of the output is not repeated whole: only what the state
// lacks is appended, so after a restart the output is exactly what the process printed.
func TestARetriedPutAfterAPartialWriteDoesNotDuplicateTheOutput(t *testing.T) {
	f, obs := observedFixture(t, 1)
	obs.partial = true
	id, _ := f.start(t, "echo first; echo last")
	f.event(t, engine.EventExited, id)
	_, err := f.Restart(t, "p.bg")
	require.NoError(t, err)
	kept, size, err := obs.State.ReadOutput(context.Background(), id, 0, 1<<20)
	require.NoError(t, err)
	assert.Equal(t, "first\nlast\n", string(kept))
	assert.Equal(t, int64(len(kept)), size)
	readsWhole(t, f, id)
}

// Finding the first matching line of a large output does not copy the rest of the text for
// each line: the bytes allocated stay near the text's own size (the old way copied the remainder
// per line, hundreds of gigabytes for this text). Bytes, not a count of allocations: the race
// detector makes the regexp's pool drop its machines.
func TestFirstLineDoesNotCopyTheRestOfTheTextPerLine(t *testing.T) {
	text := []byte(strings.Repeat("a line of output that does not match\n", 100_000))
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	if _, _, found := engine.FirstLine(text, "^zzz"); found {
		t.Fatal("matched")
	}
	runtime.ReadMemStats(&after)
	assert.Less(t, after.TotalAlloc-before.TotalAlloc, uint64(100*len(text)), "bytes allocated for %d bytes of text", len(text))
}

// A state that refuses every put leaves the spill where it is, and a reader of the engine
// that holds the process still gets the whole output from it. (After a restart a
// refused output is not there to read: the engine says it was not stored, in its log.)
func TestARefusedOutputStaysInItsSpill(t *testing.T) {
	f, obs := observedFixture(t, 100)
	id, _ := f.start(t, "echo first; echo last")
	f.event(t, engine.EventExited, id)
	assert.Equal(t, []bool{true, true, true}, obs.seen(), "three puts, each with the spill there")
	_, err := os.Stat(engine.SpillOf(f.Space("p.bg").Engine, id))
	assert.NoError(t, err, "the spill was kept")
	readsWhole(t, f, id)
}

// A process's whole output is kept in the workspace's state when it ends,
// with the values of the policy's references replaced before anything is
// written there: the output action reads it from then on, and wait says how
// much there is. Nothing of it goes to a store of the embedder's.
func TestAnEndedProcessesOutputIsKeptInTheStateRedacted(t *testing.T) {
	f := newProcFixture(t)
	f.Config.IsSecretRef, f.Config.Secrets = isSecretRef, secretsMap{"npm": "tok-very-secret"}.resolve
	f.Policy.Env = map[string]string{"NPM_TOKEN": "secret:npm"}
	openShell(t, f.shellFixture, "p.bg", sandbox.None)
	id, _ := f.start(t, "echo first; echo token=$NPM_TOKEN; echo last")
	ended := f.event(t, engine.EventExited, id)
	assert.Equal(t, engine.ProcessExited, ended.State)

	kept, size, err := f.Space("p.bg").State.ReadOutput(context.Background(), id, 0, 1<<20)
	require.NoError(t, err)
	assert.Equal(t, "first\ntoken=[NPM_TOKEN]\nlast\n", string(kept))
	assert.Equal(t, int64(len(kept)), size)
	assert.NotContains(t, string(kept), "tok-very-secret", "a secret's value is never written to the state")

	out := f.call(t, "p.bg", "process", map[string]any{"action": "output", "id": id})
	require.Nil(t, out.Error, "%+v", out.Error)
	assert.Contains(t, out.text(t), "1: first")
	assert.Contains(t, out.text(t), "3: last")
	assert.NotContains(t, out.text(t), "tok-very-secret")
	done := f.wait(t, map[string]any{"id": id, "until": "exit"})
	require.Nil(t, done.Error)
	assert.Equal(t, float64(size), jsonNum(t, done.Result["output_bytes"]))
	assert.Empty(t, f.processes(t)[id].Reason)
}

// The embedder's ceiling is shared by its engines: with room for one
// background process on the machine, a second workspace's is refused until
// the first one's has ended, and the place is given back then.
func TestALimiterIsSharedByTheEnginesOfAMachine(t *testing.T) {
	f := newProcFixture(t)
	f.Config.Limiter = engine.NewLimiter(1)
	openShell(t, f.shellFixture, "p.bg", sandbox.None)
	openShell(t, f.shellFixture, "p.other", sandbox.None)
	id, _ := f.start(t, "sleep 60")
	assert.Equal(t, 1, f.Config.Limiter.Running())

	over := f.call(t, "p.other", "shell", map[string]any{"command": "sleep 60", "background": true})
	require.NotNil(t, over.Error, "the machine's one place is taken")
	assert.Equal(t, engine.CodeTooMany, over.Error.Code)
	assert.Contains(t, over.Error.Reason, "this machine")
	assert.Equal(t, 1, f.Config.Limiter.Running(), "a refused start holds no place")

	kill := f.call(t, "p.bg", "process", map[string]any{"action": "kill", "id": id})
	require.Nil(t, kill.Error, "%+v", kill.Error)
	assert.Zero(t, f.Config.Limiter.Running(), "its end gave the place back")

	done := make(chan reply, 1)
	go func() {
		done <- f.call(t, "p.other", "shell", map[string]any{"command": "sleep 60", "background": true})
	}()
	f.ts.fire(t, time.Second)
	r := <-done
	require.Nil(t, r.Error, "%+v", r.Error)
	assert.Equal(t, 1, f.Config.Limiter.Running())
	require.NoError(t, f.eng(t, "p.other").Close(context.Background(), "the test is done with it"))
	assert.Zero(t, f.Config.Limiter.Running(), "a close gives back what the workspace held")
}

// Close ends a command that is running in the foreground too: its process
// group is killed, and the call that was waiting on it is answered, by the
// command's end or by the refusal of a closed workspace. Nothing of the
// workspace's runs on after its engine has closed.
func TestCloseEndsAForegroundCommandToo(t *testing.T) {
	f := newProcFixture(t)
	openShell(t, f.shellFixture, "p.bg", sandbox.None)
	w := f.Space("p.bg")
	done := make(chan reply, 1)
	go func() {
		done <- f.call(t, "p.bg", "shell", map[string]any{"command": "sleep 60 & echo $! > pid; touch started; sleep 60"})
	}()
	exists(t, filepath.Join(w.Root, "started"))
	b, err := os.ReadFile(filepath.Join(w.Root, "pid"))
	require.NoError(t, err)
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	require.NoError(t, err)

	require.NoError(t, f.eng(t, "p.bg").Close(context.Background(), "the workspace was let go"))
	select {
	case r := <-done:
		if r.Error != nil {
			assert.Equal(t, engine.CodeClosed, r.Error.Code)
		} else {
			assert.Contains(t, r.text(t), "killed")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the call that waited on the command was never answered")
	}
	gone(t, pid)
}
