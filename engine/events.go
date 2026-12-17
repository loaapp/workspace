package engine

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/loaapp/workspace/engine/fault"
)

// The engine says what happened to a workspace's processes, in order, and
// holds nobody's call (docs/engine-design.md §7). An embedder that holds a
// call for an agent learns from these events when to answer it.
//
// There are two halves. Config.Events is the wake: "this workspace has events
// up to N". EventsAfter is the read, and the read is the copy: a wake that
// was lost, a wake whose handling failed and a step that ran twice are all
// harmless, because the reader asks for what came after the number it last
// committed.

// The kinds of event.
const (
	// EventStarted: a command became a process of the workspace.
	EventStarted = "process.started"
	// EventExited: a process ended, by itself (State exited, with Exit) or
	// killed (State killed, with Reason: by request, at a timeout, for its
	// output or the workspace's quota, or with the workspace).
	EventExited = "process.exited"
	// EventListening: the loopback ports a process listens on changed.
	EventListening = "process.listening"
	// EventMatched: the first line of a process's output matched a watch.
	EventMatched = "process.matched"
	// EventLost: a process was found gone that the engine did not end.
	EventLost = "process.lost"
)

// The bounds of events and watches.
const (
	// MaxEventsKept is how many of a workspace's newest events the engine
	// holds for EventsAfter. A reader further behind is answered a gap.
	MaxEventsKept = 1024
	// MaxEventsRead is the most events one EventsAfter returns.
	MaxEventsRead = 256
	// MaxWatches is the watches one process may have; MaxDeclaredWatches of
	// them may be declared when it starts.
	MaxWatches         = 16
	MaxDeclaredWatches = 4
	// MaxWatchPattern and MaxWatchName are the lengths of a watch's parts.
	MaxWatchPattern = 256
	MaxWatchName    = 64
)

// Event is one thing that happened to a workspace's processes. Seq counts
// from 1 for each workspace with no gaps, within one numbering (Cursor). The
// fields after At are set as the kind needs them.
type Event struct {
	Seq     uint64    `json:"seq"`
	Kind    string    `json:"kind"`
	Process string    `json:"process"`
	At      time.Time `json:"at"`
	// State is exited, killed or lost (EventExited, EventLost); Exit the
	// exit code of one that exited; Reason why one was killed or lost.
	State  string `json:"state,omitempty"`
	Exit   int    `json:"exit,omitempty"`
	Reason string `json:"reason,omitempty"`
	// Ports are every loopback port the process listens on now
	// (EventListening).
	Ports []int `json:"ports,omitempty"`
	// Watch is the watch's name, Line the first line that matched with
	// secrets replaced, Offset where that line begins in the process's
	// output (EventMatched).
	Watch  string `json:"watch,omitempty"`
	Line   string `json:"line,omitempty"`
	Offset int64  `json:"offset,omitempty"`
}

// emit numbers an event of a workspace, keeps it, and wakes the embedder.
// It is called outside the engine's locks.
func (e *Engine) emit(ev Event) uint64 {
	l := e.l
	l.mu.Lock()
	l.seq++
	ev.Seq, ev.At = l.seq, e.d.Clock.Now()
	l.events = append(l.events, ev)
	if len(l.events) > MaxEventsKept {
		l.events = append([]Event(nil), l.events[len(l.events)-MaxEventsKept:]...)
	}
	seq := l.seq
	l.mu.Unlock()
	e.wake()
	return seq
}

// wake tells the embedder a workspace has events it has not read. Wakes are
// made one at a time and in order. After one was taken (the embedder
// returned nil), the workspace is not woken again until EventsAfter has
// been called for it: a process that prints matches or changes ports
// quickly costs the embedder one wake, not one for each event. A wake the
// embedder could not take is made again at the watcher's next tick.
func (e *Engine) wake() {
	if e.d.Events == nil {
		return
	}
	e.wakeMu.Lock()
	defer e.wakeMu.Unlock()
	l := e.l
	l.mu.Lock()
	if l.woken || l.seq == l.read {
		l.mu.Unlock()
		return
	}
	upTo := l.seq
	l.woken, l.due = true, false
	l.mu.Unlock()
	ctx := e.svc
	if err := e.d.Events(ctx, upTo); err != nil {
		l.mu.Lock()
		l.woken, l.due = false, true
		l.mu.Unlock()
		e.d.Logger.WarnContext(ctx, "engine: a wake was not taken; it is made again at the next Watch", slog.Any("error", err))
	}
}

// wakeDue makes again the wakes that were not taken, and the ones a partial
// read left owing (the watcher's tick).
func (e *Engine) wakeDue() {
	l := e.l
	l.mu.Lock()
	due := l.due
	l.mu.Unlock()
	if due {
		e.wake()
	}
}

// Cursor is a reader's place in a workspace's events: the numbering it read
// from and the number of the last event it was handed. The zero Cursor is a
// reader that has read nothing.
//
// A workspace's events are numbered anew whenever the engine begins to hold
// the workspace again: when the engine starts, and when a workspace it had
// let go of (a close) is used once more. Each numbering has an epoch of its
// own. Without it a number could not say which numbering it was read from: a
// reader at 3 from before a restart, reading when the new numbering has
// reached 5, would be handed 4 and 5 and never see the new 1 to 3.
type Cursor struct {
	Epoch string `json:"epoch"`
	Seq   uint64 `json:"seq"`
}

// EventRead is what EventsAfter answers.
type EventRead struct {
	// Events are the events after the reader's cursor, oldest first; none
	// when Gap is true.
	Events []Event `json:"events"`
	// At is the reader's new place: after the last event returned, or, on a
	// gap, at the newest event there is. A reader commits it and reads from
	// it next.
	At Cursor `json:"at"`
	// Last is the number of the newest event there is in At's numbering.
	// More than At.Seq means the read was bounded and there is more.
	Last uint64 `json:"last"`
	// Gap says the reader missed events: its cursor is from another
	// numbering, or the events after it are no longer all held. It lists
	// the workspace's processes, which carry everything the events carried
	// (state, exit, reason, ports and each watch's match), and goes on from
	// At.
	Gap bool `json:"gap"`
}

// EventsAfter reads a workspace's events after the reader's cursor, at most
// limit (0, or more than MaxEventsRead: MaxEventsRead). Reading is what
// lets the workspace be woken again.
func (e *Engine) EventsAfter(_ context.Context, from Cursor, limit int) (EventRead, error) {
	if limit <= 0 || limit > MaxEventsRead {
		limit = MaxEventsRead
	}
	l := e.l
	l.mu.Lock()
	defer l.mu.Unlock()
	last := l.seq
	first := last + 1 // the number of the oldest event held
	if len(l.events) > 0 {
		first = l.events[0].Seq
	}
	l.woken = false
	fresh := from == Cursor{} // a reader that has read nothing reads from the start of whatever numbering there is
	if (!fresh && from.Epoch != l.epoch) || from.Seq > last || from.Seq+1 < first {
		l.read, l.due = last, false
		return EventRead{Events: []Event{}, At: Cursor{Epoch: l.epoch, Seq: last}, Last: last, Gap: true}, nil
	}
	read := EventRead{Events: []Event{}, At: Cursor{Epoch: l.epoch, Seq: from.Seq}, Last: last}
	for _, ev := range l.events {
		if ev.Seq <= from.Seq {
			continue
		}
		if len(read.Events) == limit {
			break
		}
		read.Events = append(read.Events, ev)
		read.At.Seq = ev.Seq
	}
	if read.At.Seq > l.read {
		l.read = read.At.Seq
	}
	// more than this read returned: the reader is owed another wake
	l.due = l.seq > read.At.Seq
	return read, nil
}

// cursorNow is the newest place in a workspace's events: what a reply hands
// a caller that will go on from the events.
func (e *Engine) cursorNow() Cursor {
	l := e.l
	l.mu.Lock()
	defer l.mu.Unlock()
	return Cursor{Epoch: l.epoch, Seq: l.seq}
}

// liveWatch is a watch of a running process with its compiled pattern.
type liveWatch struct {
	Watch
	re *regexp.Regexp
}

var watchName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]*$`)

// checkWatch validates a watch's name and pattern and compiles the pattern.
func checkWatch(name, pattern string) (*regexp.Regexp, error) {
	if pattern == "" {
		return nil, fault.Invalid("a watch needs the pattern a line must match", fault.FieldDetail("pattern", "required", "a regular expression (RE2)"))
	}
	if len(pattern) > MaxWatchPattern {
		return nil, fault.Invalid(fmt.Sprintf("a watch's pattern is at most %d characters; this one is %d", MaxWatchPattern, len(pattern)),
			fault.FieldDetail("pattern", "max_length", fmt.Sprint(MaxWatchPattern)))
	}
	if len(name) > MaxWatchName || !watchName.MatchString(name) {
		return nil, fault.Invalid(fmt.Sprintf("a watch's name is 1 to %d letters, digits, dots, colons, underscores or hyphens", MaxWatchName),
			fault.FieldDetail("name", "format", "a short name the event carries"))
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		return nil, fault.Invalid("the pattern does not compile (RE2 syntax): "+err.Error(), fault.FieldDetail("pattern", "format.regexp", err.Error()))
	}
	return re, nil
}

// addWatch gives a running process a watch, or answers the watch it already
// has on that pattern: a process's watches are keyed by their pattern, so
// several waits on one pattern, or a wait tried again, are one watch and
// leave nothing to remove. The lines the process has printed already count:
// when one matches, the watch is answered matched, the event is raised, and
// its number returned (0 when nothing new was raised).
func (e *Engine) addWatch(ctx context.Context, p *process, name, pattern string) (Watch, uint64, error) {
	re, err := checkWatch(name, pattern)
	if err != nil {
		return Watch{}, 0, err
	}
	p.mu.Lock()
	for _, w := range p.watches {
		if w.Pattern == pattern {
			got := w.Watch
			p.mu.Unlock()
			return got, 0, nil
		}
	}
	for _, w := range p.watches {
		if w.Name == name {
			other := w.Pattern
			p.mu.Unlock()
			return Watch{}, 0, fault.Conflict(CodeWatchName, fmt.Sprintf("process %s already has a watch named %q, on the pattern %q; give this one another name", p.id, name, other)).WithRetryable(false)
		}
	}
	if len(p.watches) >= MaxWatches {
		p.mu.Unlock()
		return Watch{}, 0, fault.Conflict(CodeTooMany, fmt.Sprintf("process %s has %d watches, its limit; a watch on a pattern it already watches adds none", p.id, MaxWatches)).WithRetryable(false)
	}
	w := &liveWatch{Watch: Watch{Name: name, Pattern: pattern}, re: re}
	p.watches = append(p.watches, w)
	// The lines already printed, read while the line hook waits on p.mu, so
	// no line is missed between this read and the hook and none is matched
	// twice.
	line, offset, ok := p.printed(re)
	if ok {
		w.Matched, w.Line, w.Offset = true, line, offset
	}
	got := w.Watch
	p.mu.Unlock()
	if err := e.saveWatches(ctx, p); err != nil {
		return Watch{}, 0, err
	}
	var seq uint64
	if ok {
		seq = e.emit(Event{Kind: EventMatched, Process: p.id, Watch: got.Name, Line: got.Line, Offset: got.Offset})
	}
	return got, seq, nil
}

// CodeWatchName is a watch whose name another watch of the process has.
const CodeWatchName = "conflict.watch_name"

// firstMatch is the first line of f that re matches, and the
// byte at which that line begins.
func firstMatch(f io.Reader, re *regexp.Regexp) (string, int64, bool) {
	r := bufio.NewReaderSize(f, 64<<10)
	var offset int64
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			// the end: a last line with no newline yet is not a whole line,
			// and the line hook has it when it is
			return "", 0, false
		}
		if text := strings.TrimSuffix(line, "\n"); re.MatchString(text) {
			return text, offset, true
		}
		offset += int64(len(line))
	}
}

// printed is the first whole line the process has printed that re matches,
// and where it begins: read from its whole output while it runs, and from
// what the capture still holds once it has ended and its output file is
// gone (the start and the end of a long output, where an offset is not
// known and is given as 0).
func (p *process) printed(re *regexp.Regexp) (string, int64, bool) {
	// the spill while it is there, opened once (never looked for and then opened:
	// the monitor may remove it between), else the capture
	if f, err := os.Open(p.s.spill); err == nil {
		defer f.Close()
		return firstMatch(f, re)
	}
	out, elided := p.s.cap.render()
	var offset int64
	for _, line := range strings.SplitAfter(out, "\n") {
		if text, whole := strings.CutSuffix(line, "\n"); whole && re.MatchString(text) {
			if elided > 0 {
				return text, 0, true
			}
			return text, offset, true
		}
		offset += int64(len(line))
	}
	return "", 0, false
}

// onLine is the capture's line hook: the first line that matches each of
// the process's watches is kept, and an event raised for it. The hook runs
// under the capture's lock, so what follows a match (the row, the event,
// the wake) is done from a goroutine of its own.
func (e *Engine) onLine(p *process) func(string, int64) {
	return func(line string, offset int64) {
		var hits []Watch
		now := e.d.Clock.Now()
		p.mu.Lock()
		p.lastOut = now
		if p.lined != nil {
			close(p.lined)
			p.lined = nil
		}
		for _, w := range p.watches {
			if !w.Matched && w.re.MatchString(line) {
				w.Matched, w.Line, w.Offset = true, line, offset
				hits = append(hits, w.Watch)
			}
		}
		p.mu.Unlock()
		if len(hits) == 0 {
			return
		}
		go func() {
			ctx := e.svc
			if err := e.saveWatches(ctx, p); err != nil {
				e.d.Logger.WarnContext(ctx, "coding: a watch's match was not recorded", slog.String("process", p.id), slog.Any("error", err))
			}
			for _, h := range hits {
				e.emit(Event{Kind: EventMatched, Process: p.id, Watch: h.Name, Line: h.Line, Offset: h.Offset})
			}
			p.signal() // the match is on the row now
		}()
	}
}

// saveWatches writes a process's watches to its row.
func (e *Engine) saveWatches(ctx context.Context, p *process) error {
	p.mu.Lock()
	ws := make([]Watch, len(p.watches))
	for i, w := range p.watches {
		ws[i] = w.Watch
	}
	p.mu.Unlock()
	return e.updateRow(ctx, p, func(row *Process) { row.Watches = ws })
}

// updateRow reads a live process's row, changes it and writes it back, one
// change at a time for that process: the monitor's end, the watcher's ports
// and a watch's match each change a different part of the row and must not
// write over one another.
func (e *Engine) updateRow(ctx context.Context, p *process, change func(*Process)) error {
	p.rowMu.Lock()
	defer p.rowMu.Unlock()
	row, err := e.d.State.GetProcess(ctx, p.id)
	if err != nil {
		return err
	}
	change(&row)
	return e.d.State.SaveProcess(ctx, row)
}
