package toolset

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/loaapp/workspace/contract"
	"github.com/loaapp/workspace/engine"
	"github.com/loaapp/workspace/engine/fault"
	"github.com/loaapp/workspace/engine/files"
	"github.com/loaapp/workspace/tool"
)

// The check of a change (docs/workspace-1.md §6.3): each changing tool takes
// `check`, `{command, timeout?}`, a command the engine runs against the
// tree once the change is applied and before it is kept, with the change
// lock held (engine.Check). It is run exactly where shell is listed, since
// it is a command as shell runs one: the same confinement, environment and
// approval rule, a process of the workspace whose output process_output
// reads. Where shell is not listed `check` is refused, as a server that runs
// no check refuses it (§10a), and `workspace` reports `checks` false.
//
// What can stop the command from starting is found before the change is
// made, and refused with nothing changed. A check that fails is refused,
// conflict.check_failed, with its output bounded as shell's is, and what it
// wrote outside the change where the workspace takes snapshots. Where no
// snapshot can be taken before the check, it runs with none, as a command
// does, and its result or refusal says so.

// checkArg is `check` as a caller sends it.
type checkArg struct {
	Command string `json:"command"`
	Timeout int    `json:"timeout"`
}

// checkResult is what a passed check adds to a change's result: the check's
// process, its exit code, and its output, bounded as shell's is.
type checkResult struct {
	Process     string `json:"process"`
	Exit        int    `json:"exit"`
	OutputBytes int64  `json:"output_bytes"`
	Cut         bool   `json:"cut"`
	NextOffset  *int64 `json:"next_offset,omitempty"`
	// Snapshot is the snapshot taken before the change and its check, where
	// one was: restore_files to it undoes both. NoSnapshot says why none was,
	// where the workspace takes snapshots, in the words of a command's.
	Snapshot   string `json:"snapshot,omitempty"`
	NoSnapshot string `json:"no_snapshot,omitempty"`
	Output     string `json:"output"`
}

// checking is a change's check while the call is made: the engine's check,
// and what to give back once the call has answered.
type checking struct {
	*engine.Check
	done func()
}

// checkOf makes the check a change carries, nil where it carries none.
// Every reason the check cannot be run that can be found before the change
// is made is refused here, and nothing is changed: no check is run here, the
// command is too long, its timeout is past the most, as many commands are
// waited on as may be, the approval rule holds it, no confinement can be set
// up, a secret it is given does not resolve, the workspace runs as many
// processes as it may. The caller calls done once the change has answered.
func (s *server) checkOf(ctx context.Context, name string, a *checkArg) (*checking, error) {
	if a == nil {
		return nil, nil
	}
	if !s.checks {
		return nil, s.noCheck(name)
	}
	if len(a.Command) > contract.TextBytes {
		return nil, tooLarge("check.command", len(a.Command), "send the check as a shorter command, a script the change writes or one already in the tree")
	}
	most := checkSeconds(s.cmd.bound)
	timeout := a.Timeout
	if timeout == 0 {
		timeout = most
	}
	if timeout > most {
		return nil, badArgument(name, "check.timeout", fmt.Sprintf("a check's timeout of %d seconds is past the most, %d: the change's lock is held while it runs, and the call answers within %d", timeout, most, seconds(s.cmd.bound)),
			fmt.Sprintf("call %s with a check.timeout of at most %d, or send the change without check and run the command with shell", name, most))
	}
	select {
	case s.cmd.held <- struct{}{}:
	default:
		return nil, s.tooMany(ctx, fmt.Sprintf("%d commands are being waited on already, the most at once here, and a check is one", contract.MaxCommands))
	}
	c, err := s.e.NewCheck(ctx, engine.Call{}, engine.CheckCommand{Command: a.Command, Timeout: time.Duration(timeout) * time.Second})
	if err != nil {
		<-s.cmd.held
		if fault.HasCode(err, engine.CodeTooMany) {
			return nil, s.tooMany(ctx, fmt.Sprintf("%d processes are running already, the most at once here, and a check is one", contract.MaxProcesses))
		}
		return nil, s.notStarted(ctx, name, err)
	}
	return &checking{Check: c, done: func() { c.Close(); <-s.cmd.held }}, nil
}

// files is the engine's check where there is one, for a change's arguments.
func (c *checking) files() files.Check {
	if c == nil {
		return nil
	}
	return c.Check
}

// end gives back what the check holds; nothing for no check.
func (c *checking) end() {
	if c != nil {
		c.done()
	}
}

// notStarted is the refusal of a check that could not be made: the
// engine's refusal, saying that nothing was changed and that a change can
// also be sent without its check.
func (s *server) notStarted(ctx context.Context, name string, err error) error {
	ref := s.refuse(ctx, name, err)
	if ref.Code == contract.CodeParams || ref.Code == contract.CodeInternal {
		return ref
	}
	ref.Now = "nothing was changed, and the check did not run: " + ref.Now
	ref.Next += "; or call " + name + " again without check"
	return ref
}

// passed is what a check that passed adds to its change's result.
func (s *server) passed(ctx context.Context, c *checking) (*checkResult, error) {
	if c == nil {
		return nil, nil
	}
	row, ran := c.Process()
	if !ran {
		return nil, nil
	}
	text, total, next, err := s.headAndTail(ctx, row.ID)
	if err != nil {
		return nil, err
	}
	return &checkResult{Process: row.ID, Exit: row.Exit, OutputBytes: total, Cut: next != nil, NextOffset: next, Snapshot: row.Snapshot, NoSnapshot: row.NoSnapshot, Output: text}, nil
}

// changeFailed says a change's failure where it carried a check: the check
// failed, and the change was put back (checkFailed); or the check could not
// start once the change was made, and the change was put back. Any other
// failure, and every failure of a change with no check, is said as the
// engine's (refuse). paths are the paths of the change.
func (s *server) changeFailed(ctx context.Context, name string, c *checking, err error, paths []string) error {
	if c == nil {
		return err
	}
	if left := files.NotPutBack(err); len(left) > 0 {
		// the check's snapshot before the change is the wider way back, and
		// the latest is the one after the check, which holds the change;
		// where none was taken before it, the latest there is
		row, _ := c.Process()
		why, _ := c.NoSnapshot()
		return s.notPutBack(ctx, fault.As(err), left, row.Snapshot, why)
	}
	if fault.HasCode(err, engine.CodeCheckFailed) && !files.CheckGateRejected(err) {
		return s.checkFailed(ctx, name, c, err, paths)
	}
	if _, ran := c.Process(); !ran && files.PutBackWhole(err) {
		ref := s.refuse(ctx, name, err)
		ref.Reason = "the check could not start once the change was made: " + ref.Reason
		ref.Now = "the change was put back: nothing of it was kept, and the check did not run"
		return ref
	}
	return err
}

// checkAlone runs the check of a call that changes no file, a write of the
// content the file already holds: the call asks that the file hold this
// and that it be checked, and the file holds it, so the check is run, under
// the change lock as any is, and nothing is put back (engine.RunCheck). It
// answers what a passed check adds to the result, or the refusal of one
// that failed, whose `now` says that nothing was changed or put back.
func (s *server) checkAlone(ctx context.Context, name string, a *checkArg, path string) (*checkResult, error) {
	chk, err := s.checkOf(ctx, name, a)
	if err != nil {
		return nil, err
	}
	defer chk.end()
	if err := s.e.RunCheck(ctx, chk.Check); err != nil {
		if fault.HasCode(err, engine.CodeCheckFailed) {
			return nil, s.refused(ctx, name, chk, err, []string{path}, "the file already held this content, so this call changed nothing and there was nothing to put back. ")
		}
		ref := s.refuse(ctx, name, err)
		if _, ran := chk.Process(); !ran && ref.Code != contract.CodeBusy {
			ref.Now = "nothing was changed: the file already held this content, and the check did not run"
		}
		return nil, ref
	}
	return s.passed(ctx, chk)
}

// checkFailed is the refusal of a change whose check failed: what the check
// came to, that the change was put back, what the check wrote elsewhere
// where the workspace knows it, and the check's output, bounded as shell's
// is and with the same mark where it was cut.
func (s *server) checkFailed(ctx context.Context, name string, c *checking, err error, paths []string) error {
	return s.refused(ctx, name, c, err, paths, "the change was put back: every file it named is as it was before the call. ")
}

// refused is checkFailed with what is true of the change said first.
func (s *server) refused(ctx context.Context, name string, c *checking, err error, paths []string, first string) error {
	row, _ := c.Process()
	now := first + s.elsewhere(ctx, c, row, paths)
	text, total, _, oerr := s.headAndTail(ctx, row.ID)
	switch {
	case oerr != nil:
		now += fmt.Sprintf(". Its output could not be read here: read it with process_output {\"process\": %q}", row.ID)
	case total == 0:
		now += fmt.Sprintf(". The check was process %s, and printed nothing", row.ID)
	default:
		now += fmt.Sprintf(". The check was process %s; its output (%d bytes), as a JSON string: %s", row.ID, total, strconv.Quote(text))
	}
	next := fmt.Sprintf("correct the change so that the check passes, and send it again; or send %s without check", name)
	if row.State == engine.ProcessKilled && strings.HasPrefix(row.Reason, engine.KilledAtTimeout) {
		next = fmt.Sprintf("send %s again with a check that ends within its timeout, at most %d seconds; or send it without check and run the command with shell, which waits on a process", name, checkSeconds(s.cmd.bound))
	}
	return &tool.Refusal{Code: contract.CodeCheckFailed, Reason: oneLine(fault.As(err).Reason), Now: now,
		Next:  next,
		Retry: tool.RetryNo, Details: map[string]any{"process": row.ID, "exit": row.Exit}}
}

// elsewhere says what a check wrote outside its change's paths: what its
// process changed, less those paths, where the workspace takes snapshots
// and took both of the process's. Where no snapshot could be taken before
// the check, it says so and why, and how far back restore_files can go.
func (s *server) elsewhere(ctx context.Context, c *checking, row engine.Process, paths []string) string {
	if why, missed := c.NoSnapshot(); missed {
		return "No snapshot was taken before the change and its check: " + why + ". " + s.notUndone(ctx)
	}
	changed, hidden, known, err := s.e.ChangedBy(ctx, row)
	if err != nil || !known {
		return "What the check wrote outside the change stays, and this workspace cannot say what it was"
	}
	var out []string
	for _, f := range changed {
		if !slices.Contains(paths, f.Path) {
			out = append(out, f.Path)
		}
	}
	if len(out) == 0 && hidden == 0 {
		return "The check changed no other file"
	}
	n := len(out) + hidden
	if len(out) > contract.ChangedFiles {
		out = append(out[:contract.ChangedFiles], fmt.Sprintf("and %d more", len(out)-contract.ChangedFiles))
	}
	if hidden > 0 {
		// counted, never named
		out = append(out, fmt.Sprintf("and %d hidden path(s) the workspace keeps from every tool", hidden))
	}
	noun := "files"
	if n == 1 {
		noun = "file"
	}
	return fmt.Sprintf("What the check wrote outside the change stays: %d %s, %s", n, noun, strings.Join(out, ", "))
}

// notUndone says that what a check wrote outside its change stays and is
// not known, where no snapshot was taken before it, and how far back
// restore_files can put the files: the last snapshot there is, or none.
func (s *server) notUndone(ctx context.Context) string {
	const stays = "What the check wrote outside the change's files stays and is not known"
	if !s.lists(contract.ToolRestoreFiles) {
		return stays
	}
	snaps, err := s.e.Snapshots(ctx)
	switch {
	case err != nil:
		return stays
	case len(snaps) == 0:
		return stays + ", and restore_files cannot put it back: no snapshot has been taken yet"
	}
	return fmt.Sprintf("%s, and restore_files can put the files back no further than the last snapshot, %s, taken %s, which undoes everything changed since it as well",
		stays, snaps[0].ID, snaps[0].At.UTC().Format(time.RFC3339))
}

// heldBy says what holds the change lock where a check does: the check's
// process, and for at most how many more seconds, by the engine's clock;
// ok false where no check holds it.
func (s *server) heldBy() (process string, left int, ok bool) {
	if s.e == nil {
		return "", 0, false
	}
	process, until, ok := s.e.CheckHolding()
	if !ok {
		return "", 0, false
	}
	return process, max(1, int((until.Sub(s.e.Clock().Now())+time.Second-1)/time.Second)), true
}

// checkHolds is the reason and the retry of a busy refusal where a change's
// check holds the lock: the check is running, and may hold it for at most
// so many more seconds.
func checkHolds(process string, left int) string {
	return fmt.Sprintf("a change's check (process %s) is running, and holds the lock on the workspace's files for at most %d more seconds", process, left)
}

// changedPaths are the paths a change's result names.
func changedPaths(fs []patchFile) []string {
	out := make([]string, len(fs))
	for i, f := range fs {
		out[i] = f.Path
	}
	return out
}
