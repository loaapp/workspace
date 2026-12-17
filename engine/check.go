package engine

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/loaapp/workspace/engine/fault"
	"github.com/loaapp/workspace/engine/files"
)

// The check of a change (docs/workspace-1.md §6.3): a command run against
// the real tree once a change of write, edit, patch or change is applied
// and before it is kept, with the change lock held throughout. It is a
// command as shell runs one: confined the same way, with the same
// environment and network, judged by the same approval rule, a process of
// the workspace with an id, its output kept and redacted, and, where
// snapshots are on, a snapshot taken before it and one after, by a
// command's rule. The snapshot before is taken before the change is
// applied, so that restore_files to it undoes the change and the check
// together.
//
// Everything that can stop a command from starting is found when the check
// is made (NewCheck), before the change is verified or a file written: an
// empty command, one the approval rule holds, no confinement, a secret
// that does not resolve, the workspace's limit of processes. What can be met
// only at the start (the command does not start) puts the change back.
//
// A check ends with its process group: what it started in the background is
// killed when it ends, so nothing of a check runs on. A check runs for at
// most its timeout, on the engine's timer, and is then killed.

// CodeCheckFailed is a change put back because its check exited non-zero,
// ran past its timeout or was killed; also the edit gate's rejection, before
// anything was written (DetailCheckApplied says which).
const CodeCheckFailed = files.CodeCheckFailed

// The details of a CodeCheckFailed failure, by their Code.
const (
	// DetailCheckProcess's Value is the check's process.
	DetailCheckProcess = "check_process"
	// DetailCheckUntil's Value is when the check that holds the change lock
	// is killed if it has not ended (RFC 3339), on a busy refusal.
	DetailCheckUntil = "check_until"
	// DetailCheckApplied's Value is files.CheckPutBack here: the change was
	// written and every file was put back. The edit gate's failure of the
	// same code says files.CheckNotApplied.
	DetailCheckApplied = files.DetailCheckApplied
)

// CheckCommand is a check a change carries: the command line, run under
// bash -c in the root, and how long it may run.
type CheckCommand struct {
	Command string
	Timeout time.Duration
}

// Check is one change's check, made by NewCheck and handed to the change
// (files.Check). Close gives back what it holds once the change has
// answered, whether it ran or not.
type Check struct {
	e    *Engine
	call Call
	c    CheckCommand
	pr   *prepared
	// release gives back the check's place under the workspace's limit of
	// processes, until its process takes it over.
	release func()
	before  *Taken

	mu  sync.Mutex
	p   *process
	row Process
	ran bool
}

// NewCheck makes a check for a change: every reason the command cannot
// start that can be found before the change is made is found here, and
// refused, and nothing is changed. It takes a place under the workspace's
// limit of processes, and Close gives it back.
func (e *Engine) NewCheck(ctx context.Context, call Call, c CheckCommand) (*Check, error) {
	if e.isClosed() {
		return nil, errClosed()
	}
	if strings.TrimSpace(c.Command) == "" {
		return nil, fault.Invalid("a check is a command: give check.command", fault.FieldDetail("check.command", "required", "the command line"))
	}
	if c.Timeout <= 0 || c.Timeout > e.TimeoutCeiling() {
		return nil, fault.Invalid(fmt.Sprintf("a check runs for more than nothing and at most %s", e.TimeoutCeiling()),
			fault.FieldDetail("check.timeout", "range", fmt.Sprintf("1 to %d seconds", int(e.TimeoutCeiling()/time.Second))))
	}
	if err := e.judge(call, c.Command); err != nil {
		return nil, err
	}
	pr, err := e.prepare(ctx, nil)
	if err != nil {
		return nil, err
	}
	release, err := e.limitCheck()
	if err != nil {
		_ = pr.run.Close()
		return nil, err
	}
	return &Check{e: e, call: call, c: c, pr: pr, release: release}, nil
}

// Ready takes the snapshot before the change, where snapshots are on, by
// the rule of a command's (before). The snapshot is an extra way back, as
// it is for a command: it lets restore_files undo what the check wrote
// outside the change's files. What puts a failed check's change back is
// the change's receipt, which needs none. So where none can be had (the
// repository is past the guard, or its files kept changing as it was
// taken) the check runs with none, and its process says why and how far
// back the files can still be put; only where the embedder said a command
// is refused then is the change refused, CodeNoSnapshot, before anything
// is written.
func (c *Check) Ready(ctx context.Context) error {
	if !c.e.SnapshotsOn() {
		return nil
	}
	t, err := c.e.before(ctx, "the change was not made and its check did not run")
	if err != nil {
		return err
	}
	c.before = &t
	return nil
}

// NoSnapshot says no snapshot could be taken before the check (missed), and
// why, in the engine's words and without how far back the files can be
// put, which the check's process says after it (Process.NoSnapshot).
func (c *Check) NoSnapshot() (why string, missed bool) {
	if c.before == nil || !c.before.Missed {
		return "", false
	}
	return c.before.Why, true
}

// Run runs the check against the tree as the change left it, and waits for
// its end: nil when it exited 0, and otherwise a failure, CodeCheckFailed,
// saying how it ended. A command that does not start is the start's own
// failure. While it runs, the change lock is said to be held by it until
// its timeout (CheckHolding).
func (c *Check) Run(ctx context.Context) error {
	e := c.e
	a := shellArgs{Command: c.c.Command, Background: true, before: c.before}
	s, err := e.start(c.pr, []string{e.bash(), "-c", c.c.Command}, e.root, e.limitsOf(e.policy, 0))
	if err != nil {
		return err
	}
	release := c.release
	c.release = nil
	p, row, err := e.adopt(ctx, c.call, c.pr, a, e.root, s, release)
	if err != nil {
		return err
	}
	c.mu.Lock()
	c.p, c.row, c.ran = p, row, true
	c.mu.Unlock()
	e.holding(row.ID, row.StartedAt.Add(c.c.Timeout))
	defer e.holding("", time.Time{})
	go e.mind(p, c.c.Timeout)
	<-p.ended
	got, err := e.d.State.GetProcess(ctx, p.id)
	if err != nil {
		// the state is gone (the engine is closing): the process's end is
		// what it said itself
		got = row
		got.State, got.Reason = ProcessKilled, p.killReason()
	}
	c.mu.Lock()
	c.row = got
	c.mu.Unlock()
	if got.State == ProcessExited && got.Exit == 0 {
		return nil
	}
	return fault.New(CodeCheckFailed, c.failure(got, p.signalled())).WithRetryable(false).
		WithDetails(fault.Detail{Code: DetailCheckProcess, Value: got.ID}, fault.Detail{Code: DetailCheckApplied, Value: files.CheckPutBack})
}

// failure says how a check that did not pass ended.
func (c *Check) failure(row Process, signal string) string {
	cmd := fmt.Sprintf("the check `%s`", oneLineCut(c.c.Command, 120))
	switch {
	case row.State == ProcessKilled && strings.HasPrefix(row.Reason, KilledAtTimeout):
		return fmt.Sprintf("%s ran past its %d seconds and was killed, with everything it started", cmd, int(c.c.Timeout/time.Second))
	case row.State == ProcessKilled && strings.HasPrefix(row.Reason, KilledForOutput):
		return fmt.Sprintf("%s printed more than %d bytes and was killed", cmd, c.e.maxOutputBytes())
	case row.State == ProcessKilled:
		return fmt.Sprintf("%s was killed: %s", cmd, row.Reason)
	case signal != "":
		return fmt.Sprintf("%s was killed by signal %d (%s), exit code %d", cmd, row.Exit-128, signal, row.Exit)
	}
	return fmt.Sprintf("%s exited with code %d", cmd, row.Exit)
}

// Process is the check's process as it is now, and whether it was started.
func (c *Check) Process() (Process, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.row, c.ran
}

// Timeout is how long the check may run.
func (c *Check) Timeout() time.Duration { return c.c.Timeout }

// Close gives back what the check holds: its confinement's preparation,
// and its place under the limit of processes where it never started.
func (c *Check) Close() {
	if c.release != nil {
		c.release()
		c.release = nil
	}
	if c.pr != nil {
		if _, ran := c.Process(); ran {
			_ = c.pr.run.Close() // the process removes its ports' directory at its end
		} else {
			_ = c.pr.Close()
		}
		c.pr = nil
	}
}

var _ files.Check = (*Check)(nil)

// RunCheck runs a check where its call changes no file (a write of the
// content the file already holds): under the change lock, as any check is,
// with its snapshot before it where snapshots are on and one can be taken
// (Ready), and nothing to put back. It answers as Run does; another change
// holding the lock is files.Busy, as for a change.
func (e *Engine) RunCheck(ctx context.Context, c *Check) error {
	release, err := e.holdChange()
	if err != nil {
		return err
	}
	defer release()
	if err := c.Ready(ctx); err != nil {
		return err
	}
	return c.Run(context.WithoutCancel(ctx))
}

// checkHold is what holds the change lock while a check runs: its process
// and when it is killed if it has not ended.
type checkHold struct {
	mu      sync.Mutex
	process string
	until   time.Time
	// started is closed when a check next holds the lock (CheckStarted).
	started chan struct{}
}

// holding says a check's process holds the change lock until a time; ""
// says none does.
func (e *Engine) holding(process string, until time.Time) {
	e.checkHeld.mu.Lock()
	defer e.checkHeld.mu.Unlock()
	e.checkHeld.process, e.checkHeld.until = process, until
	if process != "" && e.checkHeld.started != nil {
		close(e.checkHeld.started)
		e.checkHeld.started = nil
	}
}

// CheckStarted answers a channel that is closed once a change's check holds
// the change lock: at once where one does now. For whoever must act while a
// check runs (a test, an embedder that shows it) without asking again and
// again.
func (e *Engine) CheckStarted() <-chan struct{} {
	e.checkHeld.mu.Lock()
	defer e.checkHeld.mu.Unlock()
	if e.checkHeld.process != "" {
		return closedSignal
	}
	if e.checkHeld.started == nil {
		e.checkHeld.started = make(chan struct{})
	}
	return e.checkHeld.started
}

// CheckHolding says a change's check holds the change lock now: its
// process, and when it is killed if it has not ended. For a refusal of a
// change that waited for the lock, which says how long it may yet be held.
func (e *Engine) CheckHolding() (process string, until time.Time, ok bool) {
	e.checkHeld.mu.Lock()
	defer e.checkHeld.mu.Unlock()
	return e.checkHeld.process, e.checkHeld.until, e.checkHeld.process != ""
}

// oneLineCut is s on one line, at most n bytes, cut on a rune's boundary.
func oneLineCut(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "…"
}
