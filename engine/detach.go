package engine

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/loaapp/workspace/engine/sandbox"
)

// What a command starts that leaves its process group (docs/embedders.md,
// "Closing an engine"). The engine ends a command by signalling the
// command's group, and a program that detaches itself (it calls setsid, as
// a daemon does) is in a group and a session of its own. The principle the
// engine holds to: a process a command started lives exactly as long as
// that command, on every confinement, as far as the engine can see. Under
// bubblewrap the command's PID namespace already does this, and the engine
// does not look. Elsewhere every command carries a marker in its
// environment, MarkVar, whose value is the workspace's part and the
// command's own number; at the command's end (a kill and a timeout are
// ends), and at Close, the engine looks for processes that carry the marker
// and are in no group it tracks, and ends them; while a background process
// runs, what it detached is listed with it.
//
// The look is a best effort, and how good it is depends on the system:
//   - on Linux it reads /proc/<pid>/environ of each process the engine's
//     user may read: exact, unless a process executed a program again with
//     an environment that leaves the marker out;
//   - on macOS it reads kern.procargs2 of each process of the engine's user:
//     the kernel leaves out the environment of a program that is one of the
//     system's own (a platform binary: /bin/bash, /bin/sleep, /usr/bin/perl,
//     the system's python3), so by the marker alone the engine finds a
//     detached process only when its program is not one of the system's own
//     (node, a Homebrew python, a project's own build). A build with cgo
//     (detach_darwin_cgo.go) finds the rest under Seatbelt, by asking each
//     process's sandbox instead of its environment: every Seatbelt profile
//     of the engine allows one operation (file-write-flags) on two empty
//     files of the workspace's runtime directory, one that is the
//     workspace's and one that is the command's, which no other profile
//     allows, and a process inherits its sandbox across fork, exec and
//     setsid. The engine asks Apple's sandbox_check (libsystem_sandbox, a
//     private interface that has not changed in years) of each process of
//     its user that is sandboxed whether it may do the operation on that
//     file; a process that may on the command's file is the command's, and
//     one that may on a path no profile of ours allows is not asked (it runs
//     under a profile that allows everything). Both looks are made and their
//     findings joined. A build without cgo has the marker alone: under
//     Seatbelt, a detached program of the system's own outlives its
//     command, and under none (no profile) it does so in every build;
//   - elsewhere it finds nothing.

// MarkVar is the variable every command of a workspace carries: its value
// is the workspace's part (sixteen hexadecimal digits, a hash of the id the
// engine's ids gave it at its start and its runtime directory, unique to the
// workspace on its machine),
// a dot, and the command's number in the workspace (1, 2, ...).
const MarkVar = "LOA_WORKSPACE_MARK"

// MaxDetachedNames is the most detached programs a result names.
const MaxDetachedNames = 8

// lookRounds is how many times an end looks again after it ended what it
// found: a program forking as it is ended leaves another, which carries the
// marker too.
const lookRounds = 4

// Detached is a process a command started that had left the command's
// process group: its pid and its program's name.
type Detached struct {
	PID  int    `json:"pid"`
	Name string `json:"name"`
}

// selector says which processes a look wants: by the marker in the
// environment (match), and by the sandbox's answer about each of probes (the
// files a profile of the engine allows an operation on, each with the marker
// value it stands for).
type selector struct {
	match  func(string) bool
	probes []probe
}

// probe is a file of the workspace's runtime directory that the profile of
// a command allows an operation on, and the marker value of the command (or
// the workspace's part, for the workspace's own file) it stands for.
type probe struct {
	path, mark string
}

// probeDir is the directory of the workspace's probe files ("" before the
// first command that needs it); probeOf is the file of a marker value in it.
func (e *Engine) probeDir() string {
	l := e.l
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.probes
}

func probeOf(dir, mark string) probe {
	return probe{path: filepath.Join(dir, mark), mark: mark}
}

// marked is a process the look found: its pid, group, program's name and
// the marker's value it carries.
type marked struct {
	pid, pgid int
	name      string
	mark      string
}

// workspaceMark is the workspace's part of the marker, made once.
func (e *Engine) workspaceMark() string {
	l := e.l
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.mark == "" {
		// the epoch is the id the engine's ids gave it at its start: no id
		// is taken for the marker
		sum := sha256.Sum256([]byte(e.d.Runtime + "\x00" + l.epoch))
		l.mark = hex.EncodeToString(sum[:8])
	}
	return l.mark
}

// nextMark is the marker's value for the next command of the workspace.
func (e *Engine) nextMark() string {
	w := e.workspaceMark()
	l := e.l
	l.mu.Lock()
	defer l.mu.Unlock()
	l.marks++
	return fmt.Sprintf("%s.%d", w, l.marks)
}

// Looks says whether the engine looks for what a command detached under
// this workspace's confinement, and how good the look is, in a sentence for
// a log or a report. Under bubblewrap it does not look: the command's PID
// namespace ends everything the command started with it.
func (e *Engine) Looks() (looks bool, how string) {
	if st, err := e.Strategy(); err == nil && st.Name() == sandbox.Bubblewrap {
		return false, "under bubblewrap a program a command detaches ends with the command, in its PID namespace"
	}
	return lookingHow()
}

// looks says whether the engine looks for what a command whose confinement
// is strategy detached.
func looks(strategy string) bool {
	if strategy == sandbox.Bubblewrap {
		return false
	}
	ok, _ := lookingHow()
	return ok
}

// tracked are the groups of the processes the engine started that have not
// been reaped: a process in one of them ends with its group's kill.
func (e *Engine) tracked() map[int]bool {
	l := e.l
	l.mu.Lock()
	defer l.mu.Unlock()
	out := map[int]bool{}
	for s := range l.alive {
		if g := s.pgid(); g > 0 {
			out[g] = true
		}
	}
	return out
}

// detachedNow are the processes carrying a marker match accepts that are
// in no group the engine tracks.
func (e *Engine) detachedNow(sel selector) []marked {
	found, err := lookMarked(sel, e.probeDir())
	if err != nil {
		e.d.Logger.Warn("engine: the look for detached processes failed", slog.Any("error", err))
		return nil
	}
	groups := e.tracked()
	self := os.Getpid()
	var out []marked
	for _, m := range found {
		if m.pid <= 1 || m.pid == self || groups[m.pgid] {
			continue
		}
		out = append(out, m)
	}
	return out
}

// endDetached ends the processes carrying a marker match accepts that are
// in no group the engine tracks: each one's group where it leads it (what
// it started since is in it), then itself; and looks again, lookRounds
// times at most. It answers what it ended, and what it could not.
func (e *Engine) endDetached(sel selector) (ended, left []Detached) {
	seen := map[int]bool{}
	var last []marked
	for round := 0; round < lookRounds; round++ {
		last = e.detachedNow(sel)
		if len(last) == 0 {
			break
		}
		leads := map[int]bool{}
		for _, m := range last {
			leads[m.pid] = true
		}
		mine := syscall.Getpgrp()
		for _, m := range last {
			if leads[m.pgid] && m.pgid != mine && m.pgid > 1 {
				_ = syscall.Kill(-m.pgid, syscall.SIGKILL)
			}
			_ = syscall.Kill(m.pid, syscall.SIGKILL)
			if !seen[m.pid] {
				seen[m.pid] = true
				ended = append(ended, Detached{PID: m.pid, Name: m.name})
			}
		}
	}
	// what a last look finds is what would not end: a process killed and
	// not yet reaped by its parent is gone from the look once its parent
	// has reaped it, and init reaps an orphan at once
	if len(seen) == 0 {
		return nil, nil // the first look found nothing
	}
	for _, m := range e.detachedNow(sel) {
		if alive(m.pid) {
			left = append(left, Detached{PID: m.pid, Name: m.name})
		}
	}
	return ended, left
}

// alive says pid is a process that is not a zombie, as far as the system
// says.
func alive(pid int) bool {
	return syscall.Kill(pid, 0) == nil && !zombie(pid)
}

// ofCommand selects one command's own detached processes.
func (e *Engine) ofCommand(mark string) selector {
	sel := selector{match: func(v string) bool { return v == mark }}
	if dir := e.probeDir(); dir != "" {
		sel.probes = []probe{probeOf(dir, mark)}
	}
	return sel
}

// anyMarked says a command of the workspace has been given a marker.
func (e *Engine) anyMarked() bool {
	l := e.l
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.marks > 0
}

// ofWorkspace selects every command of the workspace.
func (e *Engine) ofWorkspace() selector {
	w := e.workspaceMark()
	prefix := w + "."
	sel := selector{match: func(v string) bool { return strings.HasPrefix(v, prefix) }}
	if dir := e.probeDir(); dir != "" {
		sel.probes = []probe{probeOf(dir, w)}
	}
	return sel
}

// endCommandsDetached ends what the command s detached, at its end, where
// its confinement is one the engine looks under.
func (e *Engine) endCommandsDetached(s *started) []Detached {
	if s == nil || s.mark == "" || !looks(s.strategy) {
		return nil
	}
	ended, left := e.endDetached(e.ofCommand(s.mark))
	if len(ended) > 0 {
		l := e.l
		l.mu.Lock()
		if l.detached == nil {
			l.detached = map[*started][]Detached{}
		}
		l.detached[s] = ended
		l.mu.Unlock()
	}
	if len(left) > 0 {
		e.d.Logger.Warn("engine: processes a command detached did not end when killed", slog.Any("pids", left))
	}
	return ended
}

// DetachedOf is what a background process detached: running, beside it now
// (looked for when this is asked), and ended, at its end, with the count of
// them all (Ended names MaxDetachedNames at most).
type DetachedOf struct {
	Running    []Detached
	Ended      []Detached
	EndedTotal int
}

// Detached is what the process id detached, where the engine looks under
// its confinement (Looks): while it runs, what runs beside it now, which
// its kill ends with it; once it has ended, what its end ended. Zero for a
// process this engine does not run.
func (e *Engine) Detached(id string) DetachedOf {
	out := e.EndedDetached(id)
	p := e.procOf(id)
	if p != nil && p.s != nil && p.running() && p.s.mark != "" && looks(p.s.strategy) {
		for _, m := range e.detachedNow(e.ofCommand(p.s.mark)) {
			out.Running = append(out.Running, Detached{PID: m.pid, Name: m.name})
		}
	}
	return out
}

// EndedDetached is what the process id's end ended of what it had
// detached, without a look: Running is empty.
func (e *Engine) EndedDetached(id string) DetachedOf {
	p := e.procOf(id)
	if p == nil || p.s == nil {
		return DetachedOf{}
	}
	l := e.l
	l.mu.Lock()
	ended := l.detached[p.s]
	l.mu.Unlock()
	return DetachedOf{Ended: ended[:min(len(ended), MaxDetachedNames)], EndedTotal: len(ended)}
}

// RunningDetached is what each running background process has detached
// that runs now, by the process's id, from one look: for a list of them.
// Empty where the engine does not look.
func (e *Engine) RunningDetached() map[string][]Detached {
	l := e.l
	l.mu.Lock()
	byMark := map[string]string{}
	for id, p := range l.procs {
		if p.s != nil && p.s.mark != "" && p.running() && looks(p.s.strategy) {
			byMark[p.s.mark] = id
		}
	}
	l.mu.Unlock()
	out := map[string][]Detached{}
	if len(byMark) == 0 {
		return out
	}
	sel := selector{match: func(v string) bool { return byMark[v] != "" }}
	if dir := e.probeDir(); dir != "" {
		for mark := range byMark {
			sel.probes = append(sel.probes, probeOf(dir, mark))
		}
	}
	for _, m := range e.detachedNow(sel) {
		id := byMark[m.mark]
		out[id] = append(out[id], Detached{PID: m.pid, Name: m.name})
	}
	return out
}

// DetachedSentence is what a result says of the detached programs a
// command's end ended: which (how many, their names), why (a program a
// command starts ends with the command), and the call that keeps one
// running; "" when its end ended none, so that it is said only when it
// happened.
func DetachedSentence(ended []Detached, total int) string {
	if total == 0 {
		return ""
	}
	names := make([]string, 0, len(ended))
	for _, d := range ended {
		names = append(names, d.Name)
	}
	more := ""
	if total > len(ended) {
		more = fmt.Sprintf(" and %d more", total-len(ended))
	}
	noun, were := "programs", "were"
	if total == 1 {
		noun, were = "program", "was"
	}
	return fmt.Sprintf("%d %s it detached from itself %s ended with it (%s%s): a program a command starts ends with the command. "+
		"To keep one running, start it with shell {\"command\": \"…\", \"background\": true}.", total, noun, were, strings.Join(names, ", "), more)
}

// removeProbe removes a probe file, or the directory of them, after
// clearing the file flags a confined command may have set on it, and says
// in the log what it could not remove. A path already gone is not a fault.
func removeProbe(log *slog.Logger, path string, all bool) {
	if path == "" {
		return
	}
	if all {
		// a flag set on a file inside keeps its directory from going
		if es, err := os.ReadDir(path); err == nil {
			for _, en := range es {
				clearFlags(filepath.Join(path, en.Name()))
			}
		}
	}
	clearFlags(path)
	var err error
	if all {
		err = os.RemoveAll(path)
	} else {
		err = os.Remove(path)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		log.Warn("engine: a probe file could not be removed, and the runtime directory is left behind", slog.String("path", path), slog.Any("error", err))
	}
}
