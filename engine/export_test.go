package engine

import (
	"bytes"
	"io"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/loaapp/workspace/engine/files"
)

// WithChange is the engine's way to hold the change lock across a step
// (withChange), for the tests outside the package.
func WithChange(e *Engine, fn func(t *files.Tree) error) error { return e.withChange(fn) }

// HeldBy names the places the engine's process id still holds value in:
// the values its output is redacted of ("values"), the environment its
// command was started with ("environment"), what its capture keeps in memory
// ("capture"), and its output's file on disk ("spill"). It names them and
// never says what they hold, so that a failing test prints no more than the
// names.
func HeldBy(e *Engine, id, value string) []string {
	p := e.procOf(id)
	if p == nil {
		return nil
	}
	var out []string
	if p.s == nil {
		return nil
	}
	if r := p.s.red; r != nil {
		r.mu.Lock()
		for _, v := range r.values {
			if v.value == value {
				out = append(out, "values")
				break
			}
		}
		r.mu.Unlock()
	}
	for _, kv := range p.s.cmd.Env {
		if strings.Contains(kv, value) {
			out = append(out, "environment")
			break
		}
	}
	c := p.s.cap
	c.mu.Lock()
	for _, b := range [][]byte{c.buf, c.head, c.tail, c.partial} {
		if bytes.Contains(b, []byte(value)) {
			out = append(out, "capture")
			break
		}
	}
	c.mu.Unlock()
	if b, err := os.ReadFile(p.s.spill); err == nil && bytes.Contains(b, []byte(value)) {
		out = append(out, "spill")
	}
	return out
}

// Redacting is how many commands of the engine's are having their output
// redacted, and so hold the values of their references.
func Redacting(e *Engine) int {
	e.l.mu.Lock()
	defer e.l.mu.Unlock()
	return e.l.redacting
}

// RedactorHolds says the redactor a preparation answered (Prepared.Redactor)
// still holds value among the values it redacts. It never says what it holds.
func RedactorHolds(w io.Writer, value string) bool {
	o := w.(*outputRedactor)
	o.r.mu.Lock()
	defer o.r.mu.Unlock()
	for _, v := range o.r.values {
		if v.value == value {
			return true
		}
	}
	return false
}

// PreparedHolds says the preparation still holds value: among the values of
// its references, or in its environment.
func PreparedHolds(pr *Prepared, value string) bool {
	for _, v := range pr.secrets {
		if v == value {
			return true
		}
	}
	for _, kv := range pr.env {
		if strings.Contains(kv, value) {
			return true
		}
	}
	return false
}

// PreparedPorts is the directory the preparation's command publishes its
// bound ports into ("": it has none of its own).
func PreparedPorts(pr *Prepared) string { return pr.ports }

// HoldUnended makes the engine track a process that will not die: one
// that Close kills (it has no group to kill) and waits for, and that is
// reaped only when the func it answers is called. It stands for a process
// the kernel does not let go of, which a test cannot make.
func HoldUnended(e *Engine, command string) (ends func()) {
	return HoldUnendedWith(e, command, nil)
}

// HoldUnendedWith is HoldUnended for a command whose output is redacted of
// secrets (the text that stands for each, to its value), as a command of a
// workspace that exposes them is.
func HoldUnendedWith(e *Engine, command string, secrets map[string]string) (ends func()) {
	s := &started{cmd: exec.Command("/bin/bash", "-c", command), red: newRedactor(io.Discard, secrets)}
	e.track(s, nil)
	return func() { e.reaped(s) }
}

// OnDropKilledGroups sets what Close's drop calls once it has signalled
// the groups and let go of the engine's lock, before it kills each process
// by name: a test holds the drop there while a process's end is recorded.
func OnDropKilledGroups(e *Engine, fn func()) { e.l.afterGroupKills = fn }

// EndTheProcessBeforeItsRow puts an ended process in the stage between the
// monitor's recording its row as ended and its closing the process's ended
// channel, which no test can wait for. It waits (a hang guard of 10s) until the
// monitor has really finished, reopens the channel, and answers a restore that
// closes it again (so that the engine's close does not wait on it).
func EndTheProcessBeforeItsRow(e *Engine, id string) (restore func(), ok bool) {
	p := e.procOf(id)
	if p == nil {
		return nil, false
	}
	guard := time.After(10 * time.Second)
	for p.running() {
		select {
		case <-guard:
			return nil, false
		default:
			runtime.Gosched()
		}
	}
	reopened := make(chan struct{})
	p.ended = reopened
	return func() { close(reopened) }, true
}

// AProcessWhoseSpillIsGoneAndRowIsNotEnded makes the stage after the monitor
// has stored a process's output and removed its spill and before it records the
// row as ended (the snapshot after a command is taken in between, and can take
// seconds): a process the engine holds as running, whose row is running, whose
// spill is not there and whose whole output is in the state. The state refuses a
// row that has ended to run again, so the stage cannot be made from a real
// process. The restore ends the row and lets the engine forget it.
func AProcessWhoseSpillIsGoneAndRowIsNotEnded(e *Engine, output string) (id string, restore func(), err error) {
	ctx := e.svc
	id = "stageA"
	row := Process{ID: id, Command: "echo", State: ProcessRunning, StartedAt: e.d.Clock.Now()}
	if _, _, err = e.d.State.CreateProcess(ctx, row); err != nil {
		return "", nil, err
	}
	if err = e.d.State.AppendOutput(ctx, id, []byte(output)); err != nil {
		return "", nil, err
	}
	p := &process{id: id, command: "echo", ended: make(chan struct{}), changed: make(chan struct{}), lined: make(chan struct{}),
		s: &started{spill: e.root + "/no-spill-here", cap: &capture{}}}
	e.l.mu.Lock()
	e.l.procs[id] = p
	e.l.mu.Unlock()
	return id, func() {
		e.l.mu.Lock()
		delete(e.l.procs, id)
		e.l.mu.Unlock()
		row.State, row.EndedAt = ProcessExited, e.d.Clock.Now()
		_ = e.d.State.SaveProcess(ctx, row)
	}, nil
}

// SpillOf is the path of the file a process's output goes to while it runs.
func SpillOf(e *Engine, id string) string {
	p := e.procOf(id)
	if p == nil {
		return ""
	}
	return p.s.spill
}

// FirstLine is firstLine, for the allocation test.
func FirstLine(text []byte, pattern string) (string, int64, bool) {
	return firstLine(text, regexp.MustCompile(pattern))
}
