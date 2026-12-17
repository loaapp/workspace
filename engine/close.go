package engine

import (
	"fmt"
	"path/filepath"
	"strings"
	"time"
)

// What Close waits for (docs/embedders.md, "Closing an engine"): every
// process the engine started reaped, every call that ran a foreground
// command answered (its output's file read and let go of), every background
// process's end recorded, and every change to the files finished, before it
// removes the workspace's short directories. It waits for CloseBound at
// most, on the engine's timer, whatever the caller's context says.

// CloseBound is how long Close waits for what it ended. A process killed
// with SIGKILL is gone at once; what takes longer is a background process's
// monitor, which gives the output's pipe outputGrace after the group's end,
// then keeps the output and records the end, and a change that puts its
// files back after its check was killed. Ten seconds is several times all
// of that.
const CloseBound = 10 * time.Second

// Unfinished is what Close answers when its bound passed before everything
// it ended had ended: what was left, and the bound. Close then removed
// nothing a process still living may use (the workspace's temporary and
// ports directories stay), and the embedder must not remove the
// workspace's directories on its word. A later Close waits again and, when
// everything has ended by then, removes them and answers nil.
type Unfinished struct {
	Bound time.Duration
	Left  []Unended
}

// Unended is one thing Close was waiting for when its bound passed: a
// background process (Process its id), a foreground command, a call that
// had not answered, a change to the files that had not finished, or a
// process a command detached that did not end.
type Unended struct {
	// What is "process", "command", "call", "change", or "detached" for a
	// process a command detached from its group that the look found and
	// that did not end when it was killed.
	What string
	// Process is the background process's id; "" for the others.
	Process string
	// PID is the process's pid (its group's too), 0 where there is none.
	PID int
	// Command is, for a process, a command or a call, the command line as
	// the caller gave it, redacted of the values of the workspace's exposed
	// secrets and cut to UnendedChars on one line; where the values are no
	// longer held to redact it with, the program's name alone. For a
	// detached process it is the program's name as the system gives it
	// (at most 16 characters on macOS, 15 on Linux), never its arguments.
	// Empty for a change.
	Command string
}

func (u *Unfinished) Error() string {
	parts := make([]string, 0, len(u.Left))
	for _, x := range u.Left {
		s := x.What
		if x.Process != "" {
			s += " " + x.Process
		}
		if x.PID != 0 {
			s += fmt.Sprintf(" (pid %d)", x.PID)
		}
		if x.Command != "" {
			s += ": " + oneLineCut(x.Command, 120)
		}
		parts = append(parts, s)
	}
	return fmt.Sprintf("engine: the workspace closed with %d things not ended after %s, and its directories were not removed: %s",
		len(u.Left), u.Bound, strings.Join(parts, "; "))
}

// commandLine is the command a started process runs: the argument after
// the engine's bash's -c, which every command the engine starts has, or
// the whole argv where there is none.
func (s *started) commandLine() string {
	if s.cmd == nil {
		return ""
	}
	args := s.cmd.Args
	for i := len(args) - 2; i >= 0; i-- {
		if args[i] == "-c" {
			return args[i+1]
		}
	}
	return strings.Join(args, " ")
}

// track notes a process the engine has started, until it has been reaped.
// One started after Close has begun is killed at once: Close waits for it
// too.
func (e *Engine) track(s *started, pr *prepared) {
	if pr != nil {
		s.mark, s.strategy = pr.mark, pr.run.Strategy
	}
	l := e.l
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.alive == nil {
		l.alive = map[*started]struct{}{}
	}
	l.alive[s] = struct{}{}
	if l.dropped {
		killGroup(s.pgid())
	}
}

// reaped notes that a process the engine started has been waited for.
func (e *Engine) reaped(s *started) {
	l := e.l
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.alive, s)
	l.settle()
}

// settle tells whoever waits for the workspace to settle that something
// ended. l.mu is held.
func (l *live) settle() {
	if l.settled != nil {
		close(l.settled)
		l.settled = nil
	}
}

// awaitEnds waits, until bound, for every process in procs to have its end
// recorded, then for every process the engine started to be reaped and
// every foreground call to have answered, then for any change to the files
// to finish. It answers what was left when the bound passed, nil when
// nothing was.
func (e *Engine) awaitEnds(procs []*process, bound <-chan time.Time) *Unfinished {
	l := e.l
	for _, p := range procs {
		select {
		case <-p.ended:
		case <-bound:
			return e.unended(procs, false)
		}
	}
	for {
		l.mu.Lock()
		if len(l.alive) == 0 && len(l.fg) == 0 {
			l.mu.Unlock()
			break
		}
		if l.settled == nil {
			l.settled = make(chan struct{})
		}
		ch := l.settled
		l.mu.Unlock()
		select {
		case <-ch:
		case <-bound:
			return e.unended(procs, false)
		}
	}
	// a change whose check was killed puts its files back, then lets go of
	// the lock: taking the lock once is knowing it has finished
	got := make(chan struct{})
	go func() {
		e.change.Lock()
		e.change.Unlock()
		close(got)
	}()
	select {
	case <-got:
		return nil
	case <-bound:
		return e.unended(procs, true)
	}
}

// unended is what is left: the processes whose end is not recorded, the
// processes not reaped, the calls not answered, and the change, when
// changing is true.
func (e *Engine) unended(procs []*process, changing bool) *Unfinished {
	u := &Unfinished{Bound: CloseBound}
	of := map[*started]*process{}
	for _, p := range procs {
		of[p.s] = p
		if p.running() {
			u.Left = append(u.Left, Unended{What: "process", Process: p.id, PID: p.pgid(), Command: e.shownCommand(p.s, p.command)})
		}
	}
	l := e.l
	l.mu.Lock()
	for s := range l.alive {
		if of[s] != nil {
			continue // named above, by its id
		}
		u.Left = append(u.Left, Unended{What: "command", PID: s.pgid(), Command: e.shownCommand(s, s.commandLine())})
	}
	for s := range l.fg {
		if _, alive := l.alive[s]; !alive {
			u.Left = append(u.Left, Unended{What: "call", PID: s.pgid(), Command: e.shownCommand(s, s.commandLine())})
		}
	}
	l.mu.Unlock()
	if changing {
		u.Left = append(u.Left, Unended{What: "change"})
	}
	return u
}

// UnendedChars is the most of a command line an Unended carries, before
// the mark that says it was cut.
const UnendedChars = 200

// shownCommand is a command line as an Unended carries it: redacted of the
// values of the workspace's exposed secrets with the values the command's
// own redactor still holds, then on one line and bounded. Where it holds
// none any more and the workspace exposes secrets, only the program's name
// (the first word's base name) is said, since the line can no longer be
// redacted.
func (e *Engine) shownCommand(s *started, line string) string {
	if s != nil && s.red != nil {
		if out, held := s.red.scrubbed(line); held {
			return oneLineCut(out, UnendedChars)
		}
	}
	if len(e.ExposedSecrets()) == 0 {
		return oneLineCut(line, UnendedChars)
	}
	return programOf(line)
}

// programOf is the base name of a command line's first word.
func programOf(line string) string {
	f := strings.Fields(line)
	if len(f) == 0 {
		return ""
	}
	return oneLineCut(filepath.Base(f[0]), UnendedChars)
}
