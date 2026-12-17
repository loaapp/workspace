package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/loaapp/workspace/engine/fault"
)

// A command as a process, typed, for an embedder that holds its callers'
// calls itself (docs/tool-layer-plan.md §4). Start makes a command a process
// at once and holds nothing; Await says whether a condition holds on a
// process now; Output reads what it printed, by bytes; Changed is closed
// when something about it changes, so that whoever holds a call knows when
// to ask Await again. The shell and process operations (Do) are as they
// were.

// Command is a command to start as a process.
type Command struct {
	// Command is one command line, run under bash -c.
	Command string
	// Cwd is where it runs, relative to the root ("": the root).
	Cwd string
	// KillAfter is how long it may run before the engine kills it, held to
	// the ceiling (TimeoutCeiling). Zero: it is not killed for running long.
	KillAfter time.Duration
	// Watches are patterns watched in its output from its first line, at
	// most MaxDeclaredWatches.
	Watches []WatchSpec
}

// WatchSpec is a watch to start a command with.
type WatchSpec struct{ Name, Pattern string }

// Why the engine killed a process it started with Start, as the process's
// Reason begins: a caller tells them apart by the prefix.
const (
	KilledAtTimeout = "it ran for its timeout"
	KilledForOutput = "its output passed the ceiling"
	KilledByRequest = "killed by request"
)

// TimeoutCeiling is the longest a command may be given before it is killed:
// the policy's, held to the embedder's.
func (e *Engine) TimeoutCeiling() time.Duration {
	ceiling := DefaultMaxTimeout
	if s := e.policy.Shell; s != nil && s.MaxTimeout > 0 {
		ceiling = time.Duration(s.MaxTimeout)
	}
	if e.d.MaxTimeout > 0 && ceiling > e.d.MaxTimeout {
		ceiling = e.d.MaxTimeout
	}
	return ceiling
}

// DefaultKill is the time after which the policy has a command killed when
// its caller named none: zero when the policy does not kill a command for
// running long (coding.shell.on_timeout is not kill).
func (e *Engine) DefaultKill() time.Duration {
	s := e.policy.Shell
	if s == nil || s.OnTimeout != OnTimeoutKill {
		return 0
	}
	d := DefaultShellTimeout
	if s.Timeout > 0 {
		d = time.Duration(s.Timeout)
	}
	return min(d, e.TimeoutCeiling())
}

// Holds says the engine holds commands for a person's approval (it was not
// built Unheld).
func (e *Engine) Holds() bool { return !e.d.Unheld }

// OutputCeiling is how many bytes a process may print before it is killed.
func (e *Engine) OutputCeiling() int64 { return e.maxOutputBytes() }

// judge refuses a command the approval rule holds, unless the call carries
// its approval.
func (e *Engine) judge(call Call, command string) error {
	if e.d.Unheld {
		return nil
	}
	why := Judge(command, e.policy.Approve)
	if why == "" {
		return nil
	}
	key := ApprovalKey(command)
	if call.Approved == key {
		return nil
	}
	details := []fault.Detail{
		{Field: "command", Code: DetailApprovalKey, Message: "the key an approval of this command is for", Value: key},
		{Field: "command", Code: DetailApprovalReason, Message: why}}
	if in := Instead(command); in != "" {
		details = append(details, fault.Detail{Field: "command", Code: DetailApprovalInstead, Message: "a form of the command the rule does not hold", Value: in})
	}
	return fault.New(CodeNeedsApproval, "this command needs a person's approval: "+why).WithRetryable(false).WithDetails(details...)
}

// checkWatches holds the watches a command is started with to their bounds.
func checkWatches(ws []watchArg) error {
	if len(ws) > MaxDeclaredWatches {
		return fault.Invalid(fmt.Sprintf("a command is started with at most %d watches; this one names %d (more are added to a running process with the watch action)", MaxDeclaredWatches, len(ws)),
			fault.FieldDetail("watch", "max_items", fmt.Sprint(MaxDeclaredWatches)))
	}
	seen := map[string]bool{}
	for _, wa := range ws {
		if _, err := checkWatch(wa.Name, wa.Pattern); err != nil {
			return err
		}
		if seen[wa.Name] || seen["\x00"+wa.Pattern] {
			return fault.Invalid(fmt.Sprintf("the watch %q is named, or its pattern given, twice", wa.Name), fault.FieldDetail("watch", "unique", "each watch's name and pattern once"))
		}
		seen[wa.Name], seen["\x00"+wa.Pattern] = true, true
	}
	return nil
}

// Start starts a command as a process of the workspace and answers its row
// at once: it waits for nothing the command does. The call's id is recorded
// on the process, and a call whose id a process already carries answers
// that process and starts nothing (repeated is then true), which holds
// across the engine's restart (docs/workspace-1.md §3.7).
//
// The engine kills the process when it has run for c.KillAfter (when that is
// set) and when its output passes the ceiling, and says which in the
// process's Reason.
func (e *Engine) Start(ctx context.Context, call Call, c Command) (row Process, repeated bool, err error) {
	if e.isClosed() {
		return Process{}, false, errClosed()
	}
	if call.ID != "" {
		// one start at a time for calls that carry an id, so that the same
		// call sent twice at once makes one process
		e.starts.Lock()
		defer e.starts.Unlock()
		rows, err := e.d.State.ListProcesses(ctx)
		if err != nil {
			return Process{}, false, err
		}
		for _, r := range rows {
			if r.Call == call.ID {
				return r, true, nil
			}
		}
	}
	if strings.TrimSpace(c.Command) == "" {
		return Process{}, false, fault.Invalid("a command is required: give command", fault.FieldDetail("command", "required", "the command line"))
	}
	dir, err := e.cwdOf(c.Cwd)
	if err != nil {
		return Process{}, false, err
	}
	if err := e.judge(call, c.Command); err != nil {
		return Process{}, false, err
	}
	a := shellArgs{Command: c.Command, Cwd: c.Cwd, Background: true}
	for _, w := range c.Watches {
		a.Watch = append(a.Watch, watchArg{Name: w.Name, Pattern: w.Pattern})
	}
	if err := checkWatches(a.Watch); err != nil {
		return Process{}, false, err
	}
	pr, err := e.prepare(ctx, call.Env)
	if err != nil {
		return Process{}, false, err
	}
	defer pr.run.Close()
	release, err := e.limitCheck()
	if err != nil {
		return Process{}, false, err
	}
	if e.SnapshotsOn() {
		// the tree as it is before the command touches it
		t, err := e.before(ctx, "the command was not run")
		if err != nil {
			release()
			return Process{}, false, err
		}
		a.before = &t
	}
	s, err := e.start(pr, []string{e.bash(), "-c", c.Command}, dir, e.limitsOf(e.policy, 0))
	if err != nil {
		release()
		return Process{}, false, err
	}
	p, row, err := e.adopt(ctx, call, pr, a, dir, s, release)
	if err != nil {
		return Process{}, false, err
	}
	go e.mind(p, min(c.KillAfter, e.TimeoutCeiling()))
	return row, false, nil
}

// mind kills a started process at its time, or when its output passes the
// ceiling, and says which.
func (e *Engine) mind(p *process, killAfter time.Duration) {
	var timer <-chan time.Time
	if killAfter > 0 {
		timer = e.d.After(killAfter)
	}
	select {
	case <-p.ended:
	case <-timer:
		p.kill(fmt.Sprintf("%s of %s", KilledAtTimeout, killAfter))
	case <-p.s.cap.over:
		p.kill(fmt.Sprintf("%s of %d bytes", KilledForOutput, p.s.cap.max))
	}
}

// signal tells whoever waits on the process that something about it
// changed. Whoever waits on its next line is told too, so that a wait for a
// line ends with the process.
func (p *process) signal() {
	p.mu.Lock()
	if p.changed != nil {
		close(p.changed)
		p.changed = nil
	}
	if p.lined != nil {
		close(p.lined)
		p.lined = nil
	}
	p.mu.Unlock()
}

var closedSignal = func() chan struct{} { c := make(chan struct{}); close(c); return c }()

// Changed answers a channel that is closed when something about the process
// next changes: the ports it listens on were read anew, a watch matched, or
// it ended. Whoever holds a call takes the channel, asks Await, and waits on
// the channel when the condition does not hold yet, so that no change falls
// between the asking and the waiting. For a process this engine does not
// run (it ended, or there is none) the channel is closed already: Await
// says what is true of it.
//
// A line the process prints is not a change in this sense, so that a wait
// for its end is not woken by every line of a process that prints a great
// deal. Printed is for a wait on a line.
func (e *Engine) Changed(id string) <-chan struct{} {
	p := e.procOf(id)
	if p == nil || !p.running() {
		return closedSignal
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.changed == nil {
		p.changed = make(chan struct{})
	}
	return p.changed
}

// Printed answers a channel that is closed when the process next prints a
// whole line, or changes as Changed says: what a wait for a pattern nobody
// declared as a watch waits on. Closed already for a process this engine
// does not run.
func (e *Engine) Printed(id string) <-chan struct{} {
	p := e.procOf(id)
	if p == nil || !p.running() {
		return closedSignal
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.lined == nil {
		p.lined = make(chan struct{})
	}
	return p.lined
}

// Condition is what Await asks of a process.
type Condition struct {
	// Until is UntilExit, UntilListen or UntilOutput.
	Until string
	// Name is a watch the process has (UntilOutput); Pattern, when Name is
	// empty, a pattern looked for in the output it has printed from the
	// byte Offset on. A pattern the process watches is answered from the
	// watch.
	Name    string
	Pattern string
	Offset  int64
}

// Awaited is what is true of a process now.
type Awaited struct {
	Process Process
	// Met says the condition holds. Over says it does not and no longer
	// can: the process ended first. Neither: the process runs and the
	// condition does not hold yet.
	Met, Over bool
	// Port is the first port it listens on (UntilListen).
	Port int
	// Watch is the watch that matched, when one did; Line the line that
	// matched, with secrets replaced; Offset where that line begins in the
	// process's output (UntilOutput).
	Watch  string
	Line   string
	Offset int64
}

// Await says whether a condition holds on a process now. It waits for
// nothing.
func (e *Engine) Await(ctx context.Context, id string, c Condition) (Awaited, error) {
	switch c.Until {
	case UntilExit, UntilListen, UntilOutput:
	default:
		return Awaited{}, fault.Invalid(fmt.Sprintf("wait until exit, listening or output, not %q", c.Until), fault.FieldDetail("until", "enum", "exit|listening|output"))
	}
	var re *regexp.Regexp
	if c.Until == UntilOutput {
		if c.Pattern == "" && c.Name == "" {
			return Awaited{}, fault.Invalid("wait until output needs the pattern a line must match, or the name of a watch", fault.FieldDetail("pattern", "required", "a regular expression (RE2)"))
		}
		if c.Name == "" {
			var err error
			if re, err = regexp.Compile(c.Pattern); err != nil {
				return Awaited{}, fault.Invalid("the pattern does not compile (RE2 syntax): "+err.Error(), fault.FieldDetail("pattern", "format.regexp", err.Error()))
			}
		}
	}
	row, err := e.row(ctx, id)
	if err != nil {
		return Awaited{}, err
	}
	p := e.procOf(row.ID)
	if !row.Ended() && p == nil {
		// a row this engine does not run: it is lost, and nothing more will
		// come of it
		if row, err = e.lose(ctx, row); err != nil {
			return Awaited{}, err
		}
	}
	out := Awaited{Process: row}
	switch c.Until {
	case UntilExit:
		out.Met = row.Ended()
		return out, nil
	case UntilListen:
		if len(row.Ports) > 0 {
			out.Met, out.Port = true, row.Ports[0]
			return out, nil
		}
	case UntilOutput:
		watched := false
		for _, wt := range row.Watches {
			if (c.Name != "" && wt.Name == c.Name) || (c.Name == "" && wt.Pattern == c.Pattern && c.Offset == 0) {
				watched, out.Watch = true, wt.Name
				out.Met, out.Line, out.Offset = wt.Matched, wt.Line, wt.Offset
				break
			}
		}
		if !watched && c.Name != "" {
			return Awaited{}, fault.New(CodeWatchNotFound, fmt.Sprintf("process %s has no watch named %q", row.ID, c.Name)).WithRetryable(false)
		}
		if !watched {
			text, err := e.outputFrom(ctx, row, p, c.Offset)
			if err != nil {
				return Awaited{}, err
			}
			if line, at, ok := firstLine(text, re); ok {
				out.Met, out.Line, out.Offset = true, line, c.Offset+at
			}
		}
		if out.Met {
			return out, nil
		}
	}
	out.Over = row.Ended()
	return out, nil
}

// firstLine is the first whole line of text that matches re and where it
// begins. A last line with no newline yet is not a line.
func firstLine(text []byte, re *regexp.Regexp) (string, int64, bool) {
	at := 0
	for at < len(text) {
		i := bytes.IndexByte(text[at:], '\n')
		if i < 0 {
			break
		}
		// the line is matched where it lies: nothing is copied for a line that does not match
		if line := text[at : at+i]; re.Match(line) {
			return string(line), int64(at), true
		}
		at += i + 1
	}
	return "", 0, false
}

// lose marks lost a process whose row says it runs and that this engine
// does not run.
func (e *Engine) lose(ctx context.Context, row Process) (Process, error) {
	row.State, row.Reason, row.EndedAt = ProcessLost, "this engine does not run it", e.d.Clock.Now()
	row.Ports = nil
	if err := e.d.State.SaveProcess(ctx, row); err != nil {
		return Process{}, err
	}
	e.emit(Event{Kind: EventLost, Process: row.ID, State: ProcessLost, Reason: row.Reason})
	return row, nil
}

// OutputRead is a part of a process's output.
type OutputRead struct {
	// Bytes are the output from Offset, with secrets replaced.
	Bytes  []byte
	Offset int64
	// Total is how many bytes the process has printed that are kept, and
	// Dropped how many from the start are no longer kept (the engine drops
	// none: it kills a process at the ceiling).
	Total, Dropped int64
}

// Output reads up to limit bytes of what a process printed, from the byte
// offset; a negative offset reads the last limit bytes. The offsets are of
// the output as it is kept, which is with each exposed secret's value
// replaced by its name: they are the same while the process runs and after.
func (e *Engine) Output(ctx context.Context, id string, offset int64, limit int) (OutputRead, error) {
	row, err := e.row(ctx, id)
	if err != nil {
		return OutputRead{}, err
	}
	if limit < 0 {
		limit = 0
	}
	p := e.procOf(row.ID)
	if p != nil {
		f, gone, err := openSpill(p)
		if err != nil {
			return OutputRead{}, err
		}
		if !gone {
			defer f.Close()
			fi, err := f.Stat()
			if err != nil {
				return OutputRead{}, fault.Unavailable("the process's output could not be read", err)
			}
			total := fi.Size()
			offset = startOf(offset, total, limit)
			b := make([]byte, min(int64(limit), total-offset))
			if _, err := io.ReadFull(io.NewSectionReader(f, offset, int64(len(b))), b); err != nil {
				return OutputRead{}, fault.Unavailable("the process's output could not be read", err)
			}
			return OutputRead{Bytes: b, Offset: offset, Total: total}, nil
		}
		// the monitor has stored the output and removed the spill: the state has it
	}
	_, total, err := e.d.State.ReadOutput(ctx, row.ID, 0, 0)
	if err != nil {
		return OutputRead{}, err
	}
	if total == 0 && row.OutputLost != "" {
		return OutputRead{}, fault.Unavailable("the process's output was not stored ("+row.OutputLost+") and is gone", nil)
	}
	offset = startOf(offset, total, limit)
	b, _, err := e.d.State.ReadOutput(ctx, row.ID, offset, limit)
	if err != nil {
		return OutputRead{}, err
	}
	return OutputRead{Bytes: b, Offset: offset, Total: total}, nil
}

// openSpill opens the file a running process's output goes to. gone says the
// file is not there: the monitor stores a process's whole output in the state
// before it removes the spill, so at every moment of a process's ending at least
// one of the two holds all of it, and a reader that finds the spill gone reads
// the state, whatever stage its row and its ended channel are at.
func openSpill(p *process) (f *os.File, gone bool, err error) {
	f, err = os.Open(p.s.spill)
	switch {
	case err == nil:
		return f, false, nil
	case errors.Is(err, fs.ErrNotExist):
		return nil, true, nil
	}
	return nil, false, fault.Unavailable("the process's output could not be read", err)
}

// startOf is where a read of limit bytes begins in an output of total
// bytes: offset held to the output, a negative one the last limit bytes.
func startOf(offset, total int64, limit int) int64 {
	if offset < 0 {
		offset = total - int64(limit)
	}
	return max(0, min(offset, total))
}

// outputFrom is a process's whole output from a byte offset, as it is
// kept: a running process's as it has printed it so far. Both were redacted
// as the output was taken in.
func (e *Engine) outputFrom(ctx context.Context, row Process, p *process, offset int64) ([]byte, error) {
	if p != nil {
		f, gone, err := openSpill(p)
		if err != nil {
			return nil, err
		}
		if !gone {
			defer f.Close()
			b, err := io.ReadAll(f)
			if err != nil {
				return nil, fault.Unavailable("the process's output could not be read", err)
			}
			return b[min(max(offset, 0), int64(len(b))):], nil
		}
	}
	b, _, err := e.d.State.ReadOutput(ctx, row.ID, max(offset, 0), int(e.maxOutputBytes()))
	return b, err
}

// Kill ends a process's group and answers its row once it has ended. One
// that has ended already answers its row as it is.
func (e *Engine) Kill(ctx context.Context, id string) (Process, error) {
	row, err := e.row(ctx, id)
	if err != nil {
		return Process{}, err
	}
	if row.Ended() {
		return row, nil
	}
	p := e.procOf(row.ID)
	if p == nil {
		return e.lose(ctx, row)
	}
	p.kill(KilledByRequest)
	select {
	case <-p.ended:
	case <-ctx.Done():
		return Process{}, fault.Unavailable("the kill was cancelled with its call", ctx.Err())
	}
	return e.d.State.GetProcess(ctx, row.ID)
}

// ProcessRows are the workspace's processes as the state holds them, in the
// order they were started.
func (e *Engine) ProcessRows(ctx context.Context) ([]Process, error) {
	return e.d.State.ListProcesses(ctx)
}

// LastOutput is when a running process last printed a line, or when it
// started if it has printed none; ok is false for a process this engine
// does not run.
func (e *Engine) LastOutput(id string) (at time.Time, ok bool) {
	p := e.procOf(id)
	if p == nil || !p.running() {
		return time.Time{}, false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.lastOut.IsZero() {
		return p.s.start, true
	}
	return p.lastOut, true
}
