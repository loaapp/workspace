package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/loaapp/workspace/engine/fault"
	"github.com/loaapp/workspace/engine/files"
	"github.com/loaapp/workspace/engine/sandbox"
	statefiles "github.com/loaapp/workspace/engine/state/files"
)

// A workspace's background processes (docs/coding-tools-design.md §2.8): a
// command started with background (or a foreground one past its timeout
// under on_timeout background) runs on in the workspace's sandbox, its
// output read into a capture and spilled, its row in coding_process. The
// process operation lists them, reads one's output, kills one, watches one's
// output for a pattern, and says whether a condition holds on one now: that
// it exited, that it listens on a loopback port, or that a line of its
// output matched. The engine holds nobody's call. What happens to a process
// (it started, exited, began listening, matched a watch, was found lost) is
// an event of the workspace (events.go), and an embedder that holds a call
// answers it from those.

// The process operation and its actions.
const (
	OpProcess    = "process"
	FactProcess  = "coding.process"
	ActionList   = "list"
	ActionOutput = "output"
	ActionKill   = "kill"
	ActionWait   = "wait"
	ActionWatch  = "watch"
	UntilExit    = "exit"
	UntilListen  = "listening"
	UntilOutput  = "output"
	firstOutput  = time.Second
	outputLines  = 100
)

// The limits (docs/coding-tools-design.md §3 "Limits").
const (
	// MaxProcesses is the background processes running in one workspace.
	MaxProcesses = 8
	// MaxCommands is the commands running at once in one workspace (its
	// foreground commands and checks).
	MaxCommands = 4
	// MaxNodeProcesses is the background processes running on one node.
	MaxNodeProcesses = 64
	// DefaultWatchEvery is the watcher's tick.
	DefaultWatchEvery = 500 * time.Millisecond
)

// CodeTooMany is a process or a command past a limit.
const CodeTooMany = "conflict.coding_limit"

// process is one background process of a workspace on this node.
type process struct {
	mu      sync.Mutex
	id      string
	command string
	s       *started
	ended   chan struct{}
	killing string
	// watches are the patterns watched in its output, in the order they
	// were added (events.go).
	watches []*liveWatch
	// rowMu makes the changes to its row one at a time (updateRow).
	rowMu sync.Mutex
	// release gives back its place under the embedder's ceiling, when it
	// took one.
	release func()
	// changed is closed when something about the process next changes, and
	// lined when it next prints a line, for whoever asked (Changed,
	// Printed); lastOut is when it last printed a line.
	changed chan struct{}
	lined   chan struct{}
	// snapshotted says a snapshot was taken before the process started, so
	// one is taken when it ends.
	snapshotted bool
	lastOut     time.Time
	// endSignal is the signal that ended it, once it has ended by one.
	endSignal string
}

// killReason is why the engine killed the process, "" when it did not.
func (p *process) killReason() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.killing
}

// signalled is the signal that ended the process, "" when none did.
func (p *process) signalled() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.endSignal
}

func (p *process) pgid() int {
	if p == nil || p.s == nil {
		return 0
	}
	return p.s.pgid()
}

// kill ends the process's group, saying why.
func (p *process) kill(reason string) {
	p.markKilling(reason)
	killGroup(p.pgid())
}

// markKilling notes why the engine is about to kill the process, unless it
// has noted a reason already. It comes before any signal reaches the
// group, so that the monitor, which may see the end at once, records it as
// killed.
func (p *process) markKilling(reason string) {
	p.mu.Lock()
	if p.killing == "" {
		p.killing = reason
	}
	p.mu.Unlock()
}

func (p *process) running() bool {
	select {
	case <-p.ended:
		return false
	default:
		return true
	}
}

// ProcessView is a process as the workspace's projection and its results
// show it.
type ProcessView struct {
	ID        string `json:"id"`
	Command   string `json:"command"`
	State     string `json:"state"`
	Exit      *int   `json:"exit,omitempty"`
	Ports     []int  `json:"ports,omitempty"`
	StartedAt string `json:"started_at,omitempty"`
	EndedAt   string `json:"ended_at,omitempty"`
	Reason    string `json:"reason,omitempty"`
	// Watches are the patterns watched in its output, each with its first
	// match once it has one: what a reader that met a gap in the events
	// answers its held calls from.
	Watches []Watch `json:"watches,omitempty"`
	// Cost is what the process cost the tenant while it ran, on the entry
	// of the reply that first shows it ended (a remote provider's word, raw
	// as Reply.Cost; docs/workspace-protocol.md §7 "A process's cost").
	Cost json.RawMessage `json:"cost,omitempty"`
}

func ViewOf(p Process) ProcessView {
	v := ProcessView{ID: p.ID, Command: p.Command, State: p.State, Ports: p.Ports, Reason: p.Reason, Watches: p.Watches}
	if !p.StartedAt.IsZero() {
		v.StartedAt = p.StartedAt.UTC().Format(time.RFC3339)
	}
	if p.Ended() {
		exit := p.Exit
		v.Exit = &exit
		if !p.EndedAt.IsZero() {
			v.EndedAt = p.EndedAt.UTC().Format(time.RFC3339)
		}
	}
	return v
}

// views are the workspace's processes as its projection shows them.
func (e *Engine) views(ctx context.Context) ([]ProcessView, error) {
	rows, err := e.d.State.ListProcesses(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]ProcessView, 0, len(rows))
	for _, r := range rows {
		out = append(out, ViewOf(r))
	}
	return out, nil
}

// procOf is the process the engine runs under that id, nil when it runs
// none.
func (e *Engine) procOf(id string) *process {
	l := e.l
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.procs[id]
}

// runningCount is the background processes running in the workspace.
func (e *Engine) runningCount() int {
	l := e.l
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, p := range l.procs {
		if p.running() {
			n++
		}
	}
	return n
}

// nextID is the workspace's next process id: p1, p2, ...
func (e *Engine) nextID(ctx context.Context) (string, error) {
	rows, err := e.d.State.ListProcesses(ctx)
	if err != nil {
		return "", err
	}
	n := 0
	for _, r := range rows {
		if k, err := strconv.Atoi(strings.TrimPrefix(r.ID, "p")); err == nil && k > n {
			n = k
		}
	}
	return "p" + strconv.Itoa(n+1), nil
}

// limitCheck refuses a new background process past the workspace's limit or
// the ceiling the embedder shares among its engines. What it answers gives
// the place under that ceiling back: the process's monitor calls it at its
// end, and whoever could not start the process calls it at once.
func (e *Engine) limitCheck() (func(), error) {
	if mine := e.runningCount(); mine >= MaxProcesses {
		return nil, fault.Conflict(CodeTooMany, fmt.Sprintf("this workspace runs %d background processes already, its limit of %d: kill one first (the process operation, action kill)", mine, MaxProcesses)).WithRetryable(false)
	}
	if e.d.Limiter == nil {
		return func() {}, nil
	}
	if !e.d.Limiter.take() {
		return nil, fault.Conflict(CodeTooMany, fmt.Sprintf("this machine runs as many background processes as it may, %d: kill one first", e.d.Limiter.Max())).WithRetryable(false)
	}
	var once sync.Once
	return func() { once.Do(e.d.Limiter.release) }, nil
}

// adopt makes a started command a background process of w: its row, its
// live entry, its monitor.
func (e *Engine) adopt(ctx context.Context, call Call, pr *prepared, a shellArgs, dir string, s *started, release func()) (*process, Process, error) {
	// The next id is read from the rows there are and then taken by making
	// a row: one adoption at a time, or two commands started at once would
	// read the same next id, and the second would run under the first's row
	// with no row of its own.
	e.ids.Lock()
	id, err := e.nextID(ctx)
	if err != nil {
		e.ids.Unlock()
		killGroup(s.pgid())
		release()
		return nil, Process{}, err
	}
	row := Process{ID: id, Command: a.Command, Cwd: relOf(e.root, dir), PID: s.pgid(), State: ProcessRunning, Call: call.ID, StartedAt: e.d.Clock.Now()}
	if a.before != nil {
		row.Snapshot, row.NoSnapshot, row.SnapshotSeconds = a.before.Snapshot.ID, a.before.None, a.before.Seconds
	}
	// The live entry is made before the row can be seen: a reader that finds
	// a running row and no entry takes the process for one this engine does
	// not run and marks it lost (Await, Kill). An entry with no row yet is
	// harmless to every reader of the entries: each looks a process up by a
	// row it has read, or acts on all of them as Close and the quota do.
	p := &process{id: id, command: a.Command, s: s, ended: make(chan struct{}), release: release,
		snapshotted: a.before != nil && a.before.Snapshot.ID != ""}
	s.cap.hook(e.onLine(p))
	l := e.l
	l.mu.Lock()
	registered := !l.dropped
	if registered {
		l.procs[id] = p
	}
	l.mu.Unlock()
	// leave takes the entry out again for a start that did not become a
	// process, and ends it, so that a Close that found it does not wait
	leave := func() {
		l.mu.Lock()
		delete(l.procs, id)
		l.mu.Unlock()
		close(p.ended)
	}
	row, created, err := e.d.State.CreateProcess(ctx, row)
	e.ids.Unlock()
	if err == nil && !created {
		// the state held a process of that id already: something else writes
		// this workspace's state, and this command has no row to run under
		err = fault.Internal(fmt.Sprintf("engine: the state already holds a process %s", id), nil)
	}
	if err != nil {
		killGroup(s.pgid())
		release()
		if registered {
			leave()
		}
		return nil, Process{}, err
	}
	if !registered {
		// Close began before the command had its entry, so Close did not see
		// it: it does not run on. A Close that began after found the entry,
		// has killed the group and waits for its end, which the monitor below
		// records; the command's call then answers as for any killed command
		killGroup(s.pgid())
		release()
		row.State, row.Reason, row.EndedAt = ProcessKilled, "the workspace was closed", e.d.Clock.Now()
		row.Ports = nil
		_ = e.d.State.SaveProcess(ctx, row)
		return nil, Process{}, errClosed()
	}
	e.emit(Event{Kind: EventStarted, Process: id})
	// the watches it was started with, after the event that it started: a
	// line it has printed already may match one at once
	for _, wa := range a.Watch {
		if _, _, err := e.addWatch(ctx, p, wa.Name, wa.Pattern); err != nil {
			e.d.Logger.WarnContext(ctx, "coding: a declared watch was not added", slog.String("process", id), slog.Any("error", err))
		}
	}
	if len(a.Watch) > 0 {
		if r, err := e.d.State.GetProcess(ctx, id); err == nil {
			row = r
		}
	}
	go e.monitor(p, pr.dirs)
	return p, row, nil
}

// monitor waits for a process's end: its group's leftovers killed, its
// output kept in the state, its row ended, the workspace told.
func (e *Engine) monitor(p *process, d dirs) {
	err := <-p.s.waited
	r := e.settle(p.s, err, ran{})
	ctx := e.svc
	p.mu.Lock()
	reason := p.killing
	p.endSignal = r.signal
	p.mu.Unlock()
	if p.release != nil {
		p.release()
	}
	exit := r.exit
	if at, ok := refusedThreads(p.s.spill, r.exit); ok && reason == "" {
		// the sandbox's helper died of the process limit: what the command
		// printed before is kept, the runtime's text is not
		if err := cutAt(p.s.spill, at); err == nil {
			reason, exit = KilledForProcessLimit, -1
		}
	}
	// the spill is removed only once the output is stored: until then it is the one
	// place that holds it, and every reader takes the spill while it is there
	serr := e.keepOutput(ctx, p)
	if serr != nil {
		e.d.Logger.WarnContext(ctx, "coding: a process's output was not stored; its output file is kept and read from there while this engine runs", slog.String("process", p.id), slog.Any("error", serr))
	} else {
		_ = os.Remove(p.s.spill)
	}
	if p.s.ports != "" {
		_ = os.RemoveAll(p.s.ports)
	}
	removeProbe(e.d.Logger, p.s.probe, false)
	ev := Event{Kind: EventExited, Process: p.id, State: ProcessExited, Exit: exit}
	if reason != "" {
		ev.State, ev.Reason = ProcessKilled, reason
	}
	// the snapshot after a command that had one before it: taken before
	// its end is recorded, so that whoever sees the end sees what changed
	after := ""
	if p.snapshotted && !e.isClosed() {
		if t, terr := e.take(ctx, "after "+p.id, e.SnapshotGuard(), false); terr == nil {
			after = t.Snapshot.ID
		} else {
			e.d.Logger.WarnContext(ctx, "engine: the snapshot after a command was not taken", slog.String("process", p.id), slog.Any("error", terr))
		}
	}
	ended := false
	err = e.updateRow(ctx, p, func(row *Process) {
		if row.Ended() {
			return // the workspace's end recorded it already
		}
		ended = true
		if serr != nil {
			row.OutputLost = "the state refused it at the process's end"
		}
		row.State, row.Exit, row.Reason, row.EndedAt = ev.State, exit, ev.Reason, e.d.Clock.Now()
		row.SnapshotAfter = after
		row.Ports = nil // a process that has ended listens on nothing
	})
	if err != nil {
		e.d.Logger.WarnContext(ctx, "coding: a process's end was not recorded", slog.String("process", p.id), slog.Any("error", err))
	}
	// the event before the end is seen, so a kill's answer finds it raised
	if ended || err != nil {
		e.emit(ev)
	}
	close(p.ended)
	p.signal()
}

// background starts a command as a background process: its id and its
// first second of output at once.
func (e *Engine) background(ctx context.Context, call Call, pr *prepared, a shellArgs, dir string, l limits) (Reply, error) {
	if err := checkWatches(a.Watch); err != nil {
		return Reply{}, err
	}
	release, err := e.limitCheck()
	if err != nil {
		return Reply{}, err
	}
	s, err := e.start(pr, []string{e.bash(), "-c", a.Command}, dir, l)
	if err != nil {
		release()
		return Reply{}, err
	}
	p, row, err := e.adopt(ctx, call, pr, a, dir, s, release)
	if err != nil {
		return Reply{}, err
	}
	timer := e.d.After(firstOutput)
	select {
	case <-p.ended:
	case <-timer:
	case <-ctx.Done():
	}
	if !p.running() {
		if r, err := e.d.State.GetProcess(ctx, p.id); err == nil {
			row = r
		}
	}
	out, _ := s.cap.render()
	var text strings.Builder
	fmt.Fprintf(&text, "started process %s (%s)", p.id, a.Command)
	if row.Ended() {
		fmt.Fprintf(&text, "; it ended already: %s, exit code %d", row.State, row.Exit)
	} else {
		fmt.Fprintf(&text, "; it runs on: ask whether it is ready with the process operation, {action: \"wait\", id: %q, until: \"listening\" | \"exit\" | \"output\"}", p.id)
	}
	if out != "" {
		text.WriteString("\nits first output:\n" + out)
	}
	return e.processReply(ctx, row, map[string]any{"text": text.String(), "process": p.id, "output": out, "sandbox": pr.run.Strategy})
}

// overran is a foreground command past its timeout under on_timeout
// background: it runs on as a process the agent may wait on.
func (e *Engine) overran(ctx context.Context, call Call, pr *prepared, a shellArgs, dir string, s *started, r ran, l limits) (Reply, error) {
	release, err := e.limitCheck()
	if err != nil {
		killGroup(s.pgid())
		r = e.settle(s, <-s.waited, ran{timedOut: true, limit: l.timeout})
		defer s.forget()
		return e.shellReply(ctx, call, pr, a, dir, s, r)
	}
	p, row, err := e.adopt(ctx, call, pr, a, dir, s, release)
	if err != nil {
		return Reply{}, err
	}
	out, _ := s.cap.render()
	text := fmt.Sprintf("%s\n[still running after %s: it is now background process %s; wait for it with the process operation, {action: \"wait\", id: %q, until: \"exit\"}, or kill it]\n",
		strings.TrimRight(out, "\n"), l.timeout, p.id, p.id)
	return e.processReply(ctx, row, map[string]any{"text": text, "process": p.id, "output": out, "timed_out": true, "sandbox": pr.run.Strategy})
}

// processReply is a reply that moved a process: the result, the
// coding.process fact, the workspace's processes for its projection.
func (e *Engine) processReply(ctx context.Context, row Process, result map[string]any) (Reply, error) {
	vs, err := e.views(ctx)
	if err != nil {
		return Reply{}, err
	}
	return Reply{Result: mustJSON(result), Fact: &Fact{Kind: FactProcess, Body: mustJSON(map[string]any{"processes": []ProcessView{ViewOf(row)}})},
		State: StateDelta{Processes: vs}}, nil
}

type processArgs struct {
	Action string `json:"action"`
	ID     string `json:"id"`
	Until  string `json:"until"`
	// Pattern is the pattern a line must match (wait until output, watch);
	// Name a watch's name (watch, or wait until output on a watch there is).
	Pattern string `json:"pattern"`
	Name    string `json:"name"`
	Offset  int    `json:"offset"`
	Limit   int    `json:"limit"`
}

func (e *Engine) processOp(ctx context.Context, call Call, args json.RawMessage) (Reply, error) {
	var a processArgs
	if err := DecodeArgs(args, &a); err != nil {
		return Reply{}, err
	}
	switch a.Action {
	case ActionList, "":
		return e.processList(ctx)
	case ActionOutput:
		return e.processOutput(ctx, call, a)
	case ActionKill:
		return e.processKill(ctx, a)
	case ActionWait:
		return e.processWait(ctx, a)
	case ActionWatch:
		return e.processWatch(ctx, a)
	}
	return Reply{}, fault.Invalid(fmt.Sprintf("process does list, output, kill, wait or watch, not %q", a.Action), fault.FieldDetail("action", "enum", "list|output|kill|wait|watch"))
}

func (e *Engine) row(ctx context.Context, id string) (Process, error) {
	if id == "" {
		return Process{}, fault.Invalid("name the process: id (the process operation, action list, gives them)", fault.FieldDetail("id", "required", "a process id, p1"))
	}
	p, err := e.d.State.GetProcess(ctx, id)
	if fault.HasCode(err, CodeProcessNotFound) {
		ids := []string{}
		if rows, lerr := e.d.State.ListProcesses(ctx); lerr == nil {
			for _, r := range rows {
				ids = append(ids, r.ID)
			}
		}
		return Process{}, fault.New(CodeProcessNotFound, fmt.Sprintf("this workspace has no process %s (it has: %s)", id, listOrNone(ids)))
	}
	return p, err
}

func (e *Engine) processList(ctx context.Context) (Reply, error) {
	vs, err := e.views(ctx)
	if err != nil {
		return Reply{}, err
	}
	var b strings.Builder
	if len(vs) == 0 {
		b.WriteString("no background processes")
	}
	for i, v := range vs {
		if i > 0 {
			b.WriteByte('\n')
		}
		fmt.Fprintf(&b, "%s %s: %s", v.ID, v.State, v.Command)
		if len(v.Ports) > 0 {
			fmt.Fprintf(&b, " (listening on %s)", joinInts(v.Ports))
		}
		if v.Exit != nil {
			fmt.Fprintf(&b, " (exit code %d)", *v.Exit)
		}
		if v.StartedAt != "" {
			fmt.Fprintf(&b, " started %s", v.StartedAt)
		}
		for _, wt := range v.Watches {
			if wt.Matched {
				fmt.Fprintf(&b, "\n  watch %s matched: %s", wt.Name, wt.Line)
			} else {
				fmt.Fprintf(&b, "\n  watch %s: no line has matched %q yet", wt.Name, wt.Pattern)
			}
		}
	}
	return Reply{Result: mustJSON(map[string]any{"text": b.String(), "processes": vs}), State: StateDelta{Processes: vs}}, nil
}

func joinInts(xs []int) string {
	s := make([]string, len(xs))
	for i, x := range xs {
		s[i] = strconv.Itoa(x)
	}
	return strings.Join(s, ", ")
}

// processOutput is a process's output: the tail (outputLines) unless an
// offset pages it, from its spill while it runs, from its stored output
// after. Each was redacted as the output was taken in.
func (e *Engine) processOutput(ctx context.Context, call Call, a processArgs) (Reply, error) {
	row, err := e.row(ctx, a.ID)
	if err != nil {
		return Reply{}, err
	}
	var b []byte
	p := e.procOf(row.ID)
	if p != nil {
		// the spill while it is there; the monitor stores the output in the state before it
		// removes it (openSpill), so a gone spill means the state has it
		f, gone, err := openSpill(p)
		if err != nil {
			return Reply{}, err
		}
		if !gone {
			b, _ = io.ReadAll(f)
			f.Close()
		}
	}
	if len(b) == 0 {
		// what the state kept at its end; a process whose end was not
		// recorded yet still has what its capture holds
		kept, _, err := e.d.State.ReadOutput(ctx, row.ID, 0, int(e.maxOutputBytes()))
		if err != nil {
			return Reply{}, err
		}
		b = kept
		if len(b) == 0 && p != nil {
			out, _ := p.s.cap.render()
			b = []byte(out)
		}
	}
	if len(b) == 0 && row.OutputLost != "" {
		return Reply{Result: mustJSON(map[string]any{"text": fmt.Sprintf("process %s (%s): its output was not stored (%s) and is gone", row.ID, row.State, row.OutputLost)})}, nil
	}
	if len(b) == 0 {
		return Reply{Result: mustJSON(map[string]any{"text": fmt.Sprintf("process %s (%s) has printed nothing", row.ID, row.State)})}, nil
	}
	ra := files.ReadArgs{Offset: a.Offset, Limit: a.Limit}
	if a.Offset == 0 {
		total := strings.Count(string(b), "\n")
		if !strings.HasSuffix(string(b), "\n") {
			total++
		}
		limit := a.Limit
		if limit == 0 {
			limit = outputLines
		}
		ra.Offset = max(1, total-limit+1)
		ra.Limit = limit
	}
	r, err := files.ReadBytes(row.ID, b, ra)
	if err != nil {
		return Reply{}, err
	}
	head := fmt.Sprintf("process %s (%s), lines %d-%d of %d:\n", row.ID, row.State, r.From, r.To, r.Lines)
	return Reply{Result: mustJSON(map[string]any{"text": head + r.Text, "lines": r.Lines, "from": r.From, "to": r.To, "state": row.State})}, nil
}

func (e *Engine) processKill(ctx context.Context, a processArgs) (Reply, error) {
	row, err := e.row(ctx, a.ID)
	if err != nil {
		return Reply{}, err
	}
	if row.Ended() {
		return Reply{Result: mustJSON(map[string]any{"text": fmt.Sprintf("process %s is %s already", row.ID, row.State)})}, nil
	}
	p := e.procOf(row.ID)
	if p == nil {
		// a row this engine does not run: it is lost
		if row, err = e.lose(ctx, row); err != nil {
			return Reply{}, err
		}
		return e.processReply(ctx, row, map[string]any{"text": fmt.Sprintf("process %s was not running: marked lost", row.ID)})
	}
	p.kill(KilledByRequest)
	select {
	case <-p.ended:
	case <-ctx.Done():
		return Reply{}, fault.Unavailable("the kill was cancelled with its step", ctx.Err())
	}
	row, err = e.d.State.GetProcess(ctx, row.ID)
	if err != nil {
		return Reply{}, err
	}
	return e.processReply(ctx, row, map[string]any{"text": fmt.Sprintf("killed process %s (%s)", row.ID, row.Command)})
}

// processWait says whether a condition holds on a process now. It holds
// nothing and waits for nothing: when the condition holds, or can no longer
// hold because the process ended, it answers the result; otherwise it
// answers waiting, with the process's state and the workspace's newest
// place in its events, and the caller learns the rest from the events.
//
// until output names a pattern, or a watch the process has (name). For a
// pattern the process does not watch, the lines it has printed are read
// once; nothing is left watching. A caller that will wait adds a watch.
func (e *Engine) processWait(ctx context.Context, a processArgs) (Reply, error) {
	switch a.Until {
	case UntilExit, UntilListen, UntilOutput:
	default:
		return Reply{}, fault.Invalid(fmt.Sprintf("wait until exit, listening or output, not %q", a.Until), fault.FieldDetail("until", "enum", "exit|listening|output"))
	}
	var re *regexp.Regexp
	if a.Until == UntilOutput {
		if a.Pattern == "" && a.Name == "" {
			return Reply{}, fault.Invalid("wait until output needs the pattern a line must match, or the name of a watch", fault.FieldDetail("pattern", "required", "a regular expression (RE2)"))
		}
		if a.Pattern != "" {
			var err error
			if re, err = regexp.Compile(a.Pattern); err != nil {
				return Reply{}, fault.Invalid("the pattern does not compile (RE2 syntax): "+err.Error(), fault.FieldDetail("pattern", "format.regexp", err.Error()))
			}
		}
	}
	row, err := e.row(ctx, a.ID)
	if err != nil {
		return Reply{}, err
	}
	base := map[string]any{"id": row.ID, "state": row.State}
	switch a.Until {
	case UntilListen:
		if len(row.Ports) > 0 {
			base["port"], base["ports"] = row.Ports[0], row.Ports
			base["text"] = fmt.Sprintf("process %s is listening on port %d (http://localhost:%d)", row.ID, row.Ports[0], row.Ports[0])
			return Reply{Result: mustJSON(base)}, nil
		}
	case UntilOutput:
		line, offset, ok := "", int64(0), false
		watched := false
		for _, wt := range row.Watches {
			if (a.Name != "" && wt.Name == a.Name) || (a.Pattern != "" && wt.Pattern == a.Pattern) {
				watched = true
				line, offset, ok = wt.Line, wt.Offset, wt.Matched
				base["watch"] = wt.Name
				break
			}
		}
		if !watched && a.Name != "" && re == nil {
			return Reply{}, fault.New(CodeWatchNotFound, fmt.Sprintf("process %s has no watch named %q", row.ID, a.Name)).WithRetryable(false)
		}
		if !watched && re != nil {
			// the lines it has printed, read once
			if p := e.procOf(row.ID); p != nil {
				if l, o, found := p.printed(re); found {
					line, offset, ok = l, o, true
				}
			} else if text, err := e.outputFrom(ctx, row, nil, 0); err == nil {
				// no process of this engine (after a restart): the output the state kept
				if l, o, found := firstLine(text, re); found {
					line, offset, ok = l, o, true
				}
			}
		}
		if ok {
			base["line"], base["offset"] = line, offset
			base["text"] = fmt.Sprintf("process %s printed: %s", row.ID, line)
			return Reply{Result: mustJSON(base)}, nil
		}
	}
	if row.Ended() {
		text := fmt.Sprintf("process %s %s with exit code %d", row.ID, row.State, row.Exit)
		if row.State == ProcessLost {
			// no exit code came: the reason is what is known
			base["reason"] = row.Reason
			text = fmt.Sprintf("process %s was lost (%s)", row.ID, row.Reason)
		} else {
			base["exit"] = row.Exit
			if row.Reason != "" {
				base["reason"] = row.Reason
			}
		}
		if a.Until != UntilExit {
			text += fmt.Sprintf(", before it was %s", map[string]string{UntilListen: "listening", UntilOutput: "printing a match"}[a.Until])
		}
		if _, size, err := e.d.State.ReadOutput(ctx, row.ID, 0, 0); err == nil && size > 0 {
			// the process's own output action reads it; how a caller is told to
			// ask is the tool layer's wording
			base["output_bytes"] = size
			text += fmt.Sprintf("; its output is kept (%d bytes)", size)
		}
		base["text"] = text
		return Reply{Result: mustJSON(base)}, nil
	}
	base["waiting"], base["events"] = true, e.cursorNow()
	base["text"] = fmt.Sprintf("process %s is running and is not yet %s", row.ID, map[string]string{UntilExit: "ended", UntilListen: "listening", UntilOutput: "printing a match"}[a.Until])
	return Reply{Result: mustJSON(base)}, nil
}

// CodeWatchNotFound is a wait on a watch the process does not have.
const CodeWatchNotFound = "not_found.watch"

// processWatch adds a watch to a running process, or answers the one it has
// on that pattern. What is already true is answered at once: when a line
// the process has printed matches, the reply carries the match and the
// number of its event.
func (e *Engine) processWatch(ctx context.Context, a processArgs) (Reply, error) {
	row, err := e.row(ctx, a.ID)
	if err != nil {
		return Reply{}, err
	}
	if _, err := checkWatch(a.Name, a.Pattern); err != nil {
		return Reply{}, err
	}
	for _, wt := range row.Watches {
		if wt.Pattern == a.Pattern {
			return e.watchReply(ctx, row.ID, wt, 0)
		}
	}
	p := e.procOf(row.ID)
	if row.Ended() || p == nil || !p.running() {
		return Reply{}, fault.Conflict(CodeProcessState, fmt.Sprintf("process %s is %s: a watch is added to a running process; ask what it printed with wait until output, or read its output", row.ID, row.State)).WithRetryable(false)
	}
	wt, seq, err := e.addWatch(ctx, p, a.Name, a.Pattern)
	if err != nil {
		return Reply{}, err
	}
	return e.watchReply(ctx, row.ID, wt, seq)
}

func (e *Engine) watchReply(ctx context.Context, id string, wt Watch, seq uint64) (Reply, error) {
	vs, err := e.views(ctx)
	if err != nil {
		return Reply{}, err
	}
	res := map[string]any{"id": id, "watch": wt.Name, "pattern": wt.Pattern, "matched": wt.Matched, "events": e.cursorNow()}
	res["text"] = fmt.Sprintf("process %s is watched for %q as %s; no line has matched yet", id, wt.Pattern, wt.Name)
	if wt.Matched {
		res["line"], res["offset"] = wt.Line, wt.Offset
		res["text"] = fmt.Sprintf("process %s printed: %s", id, wt.Line)
		if seq > 0 {
			res["event"] = seq
		}
	}
	return Reply{Result: mustJSON(res), State: StateDelta{Processes: vs}}, nil
}

// BoundPorts are the loopback ports the workspace's processes bound, as
// Watch last read them (what its proxy endpoint admits).
func (e *Engine) BoundPorts() []int { return e.boundPorts() }

func (e *Engine) boundPorts() []int {
	l := e.l
	l.mu.Lock()
	defer l.mu.Unlock()
	out := append([]int{}, l.ports...)
	sort.Ints(out)
	return slices.Compact(out)
}

// Watch is one tick of the engine, and the embedder ticks: each running
// process's bound ports read from the process table (a change recorded and
// raised as an event), the tree against its quota while processes run (a
// tree past it has its processes killed), and the wake that is owed made
// again. The engine makes no ticker of its own; DefaultWatchEvery is the
// tick it was written for.
func (e *Engine) Watch(ctx context.Context) error {
	if e.isClosed() {
		return nil
	}
	defer e.wakeDue()
	rows, err := e.d.State.ListProcesses(ctx)
	if err != nil {
		return err
	}
	running := 0
	var ports []int
	// under bubblewrap a process's network is its own, and its ports are
	// the ones its own helper published, in its own directory
	published := false
	if strat, err := e.Strategy(); err == nil && strat.Name() == sandbox.Bubblewrap {
		published = true
	}
	for _, row := range rows {
		if row.Ended() {
			continue
		}
		p := e.procOf(row.ID)
		if p == nil || !p.running() {
			continue
		}
		running++
		portsDir := ""
		if published {
			portsDir = p.s.ports
		}
		got, err := sandbox.Listening(ctx, p.pgid(), portsDir)
		if err == nil && len(got) > 0 {
			ports = append(ports, got...)
			if !slices.Equal(got, row.Ports) {
				if err := e.updateRow(ctx, p, func(row *Process) { row.Ports = got }); err != nil {
					return err
				}
				e.emit(Event{Kind: EventListening, Process: row.ID, Ports: got})
				p.signal()
			}
		}
	}
	l := e.l
	l.mu.Lock()
	l.ports = ports
	l.mu.Unlock()
	if running > 0 && e.d.Quota > 0 {
		if size := treeSize(e.root); size > e.d.Quota {
			l.mu.Lock()
			procs := make([]*process, 0, len(l.procs))
			for _, p := range l.procs {
				procs = append(procs, p)
			}
			l.mu.Unlock()
			for _, p := range procs {
				p.kill(fmt.Sprintf("the tree holds %d bytes, past its quota of %d", size, e.d.Quota))
			}
		}
	}
	return nil
}

// treeSize is the bytes of a work tree's regular files, .git aside.
func treeSize(root string) int64 {
	var n int64
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() && d.Name() == ".git" {
			return filepath.SkipDir
		}
		if d.Type().IsRegular() {
			if fi, err := d.Info(); err == nil {
				n += fi.Size()
			}
		}
		return nil
	})
	return n
}

// recover is the engine's start: every process the state says is running
// was left by an engine that stopped. Each is killed when its process group
// still runs the command it ran, marked lost with the reason (lostReason),
// and an event is raised for it in this engine's numbering. A reader whose
// cursor is from before is answered a gap and lists the processes. The wake
// is owed, and made at the first Watch.
func (e *Engine) recover(ctx context.Context) error {
	rows, err := e.d.State.ListProcesses(ctx)
	if err != nil {
		return err
	}
	lost := false
	for _, row := range rows {
		if row.Ended() {
			continue
		}
		// what a stop left is killed only when the pid still runs the row's
		// command; the decision and the kill's answer are logged, since a
		// process that outlives its engine is the operator's problem
		same := row.PID > 0 && sameCommand(row.PID, row.Command)
		var killErr error
		if same {
			killErr = killGroup(row.PID)
		}
		e.d.Logger.InfoContext(ctx, "engine: a process a stopped engine left", "process", row.ID, "pid", row.PID,
			"same_command", same, "kill_error", killErr)
		row.State, row.Reason, row.EndedAt = ProcessLost, e.lostReason(), e.d.Clock.Now()
		row.Ports = nil
		if err := e.d.State.SaveProcess(ctx, row); err != nil {
			return err
		}
		l := e.l
		l.mu.Lock()
		l.seq++
		l.events = append(l.events, Event{Seq: l.seq, At: row.EndedAt, Kind: EventLost, Process: row.ID, State: ProcessLost, Reason: row.Reason})
		l.mu.Unlock()
		lost = true
	}
	if lost {
		e.l.mu.Lock()
		e.l.due = true
		e.l.mu.Unlock()
	}
	return nil
}

// lostReason is why a process New finds is lost: the embedder's word
// (Config.LostReason), else that the engine stopped.
func (e *Engine) lostReason() string {
	if e.d.LostReason != "" {
		return e.d.LostReason
	}
	return "the engine stopped while it ran"
}

// sameCommand says the process pid still runs command (its command line
// holds it): a pid a crash left is killed only when it is still ours.
func sameCommand(pid int, command string) bool {
	if b, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid)); err == nil {
		return strings.Contains(strings.ReplaceAll(string(b), "\x00", " "), command)
	}
	out, err := exec.Command("/bin/ps", "-o", "command=", "-p", strconv.Itoa(pid)).Output()
	return err == nil && strings.Contains(string(out), command)
}

// PeekRunning says whether the state directory dir records a process as
// running, without opening it: for an embedder that, at its start, makes
// engines only for the workspaces that need one. It takes no lock and reads
// a directory another process may hold; each record is whole or absent, so
// what it reads was true at some moment. When it cannot say (the directory
// is from a newer version, or cannot be read), Unknown is true with the
// reason, and the embedder constructs the engine to find out.
func PeekRunning(dir string) Peek {
	running, err := statefiles.PeekRunning(dir)
	if err != nil {
		return Peek{Unknown: true, Reason: err.Error()}
	}
	return Peek{Running: running}
}

// Peek is what PeekRunning answers.
type Peek struct {
	Running bool
	Unknown bool
	Reason  string
}
