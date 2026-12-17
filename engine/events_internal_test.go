package engine

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type standingClock struct{}

func (standingClock) Now() time.Time { return time.Date(2026, 11, 12, 0, 0, 0, 0, time.UTC) }

// countingIDs mints <prefix>1, <prefix>2, and so on.
type countingIDs struct {
	prefix string
	n      int
}

func (c *countingIDs) NewID() string { c.n++; return fmt.Sprintf("%s%d", c.prefix, c.n) }

// wakeLog is Config.Events in a test: the number each wake it was given
// carried, and an error to answer the next ones with.
type wakeLog struct {
	got  []uint64
	fail error
}

func (w *wakeLog) take(_ context.Context, upTo uint64) error {
	w.got = append(w.got, upTo)
	return w.fail
}

// eventsEngine is an engine with only what the events need; epoch is the
// prefix of the epochs it mints, so two engines' numberings differ as two
// starts of one engine's do.
func eventsEngine(w *wakeLog, epoch string) *Engine {
	ids := &countingIDs{prefix: epoch}
	d := Config{Clock: standingClock{}, IDs: ids, Logger: slog.New(slog.DiscardHandler)}
	if w != nil {
		d.Events = w.take
	}
	return &Engine{d: d, svc: context.Background(), l: &live{procs: map[string]*process{}, epoch: ids.NewID()}}
}

func raise(e *Engine, n int) {
	for range n {
		e.emit(Event{Kind: EventStarted, Process: "p1"})
	}
}

func read(t *testing.T, e *Engine, from Cursor, limit int) EventRead {
	t.Helper()
	r, err := e.EventsAfter(context.Background(), from, limit)
	require.NoError(t, err)
	return r
}

func seqs(r EventRead) []uint64 {
	out := []uint64{}
	for _, ev := range r.Events {
		out = append(out, ev.Seq)
	}
	return out
}

// A workspace's events are numbered from 1 with no gaps, each workspace's
// its own (an engine is one workspace's), and a reader reads on from the
// place its last read left it.
func TestEventsAreNumberedForEachWorkspaceAndReadInOrder(t *testing.T) {
	e, other := eventsEngine(nil, "e"), eventsEngine(nil, "other-")
	raise(e, 3)
	raise(other, 1)
	raise(e, 2)

	r := read(t, e, Cursor{}, 0)
	assert.False(t, r.Gap)
	assert.Equal(t, []uint64{1, 2, 3, 4, 5}, seqs(r), "no gaps")
	assert.Equal(t, uint64(5), r.Last)
	assert.Equal(t, uint64(5), r.At.Seq)
	assert.NotEmpty(t, r.At.Epoch, "the place names its numbering")
	assert.Equal(t, standingClock{}.Now(), r.Events[0].At, "the engine's clock")

	b := read(t, other, Cursor{}, 0)
	assert.Equal(t, []uint64{1}, seqs(b), "another workspace counts from 1 too")
	assert.NotEqual(t, r.At.Epoch, b.At.Epoch, "in a numbering of its own")

	next := read(t, e, Cursor{Epoch: r.At.Epoch, Seq: 3}, 0)
	assert.Equal(t, []uint64{4, 5}, seqs(next))
	assert.False(t, next.Gap)

	end := read(t, e, r.At, 0)
	assert.Empty(t, end.Events, "nothing after the newest")
	assert.False(t, end.Gap, "and that is not a gap")
	assert.Equal(t, r.At, end.At, "the reader stays where it was")

	none := read(t, eventsEngine(nil, "never-"), Cursor{}, 0)
	assert.Empty(t, none.Events)
	assert.Zero(t, none.Last)
	assert.False(t, none.Gap, "a workspace with no events, read from the start")
	assert.NotNil(t, none.Events, "an empty list, not a missing one")
}

// A read is bounded, says there is more, and a reader pages through with
// the place each read hands back.
func TestAReadIsBoundedAndPages(t *testing.T) {
	e := eventsEngine(nil, "e")
	raise(e, MaxEventsRead+10)
	r := read(t, e, Cursor{}, 0)
	assert.Len(t, r.Events, MaxEventsRead)
	assert.Equal(t, uint64(MaxEventsRead+10), r.Last)
	assert.Equal(t, uint64(MaxEventsRead), r.At.Seq, "the place is after the last event returned, short of the newest")
	rest := read(t, e, r.At, 0)
	assert.Len(t, rest.Events, 10)
	assert.Equal(t, rest.Last, rest.At.Seq)
	assert.Len(t, read(t, e, Cursor{}, 3).Events, 3, "a smaller limit is kept")
	assert.Len(t, read(t, e, Cursor{}, MaxEventsRead*4).Events, MaxEventsRead, "a larger one is held to the bound")
}

// A reader that fell further behind than the engine keeps is answered a gap
// and no events: it lists the processes and goes on from the newest place.
func TestAReaderTooFarBehindMeetsAGap(t *testing.T) {
	e := eventsEngine(nil, "e")
	raise(e, MaxEventsKept+50)
	last := uint64(MaxEventsKept + 50)
	epoch := read(t, e, Cursor{}, 1).At.Epoch // a fresh reader this far behind meets a gap too, and learns the epoch
	at := func(seq uint64) Cursor { return Cursor{Epoch: epoch, Seq: seq} }

	r := read(t, e, at(10), 0)
	assert.True(t, r.Gap, "events 11 to 50 are no longer held")
	assert.Empty(t, r.Events)
	assert.Equal(t, at(last), r.At, "the reader goes on from the newest place")

	// the oldest event held is number 51: a reader at 50 misses nothing
	r = read(t, e, at(50), 1)
	assert.False(t, r.Gap)
	assert.Equal(t, []uint64{51}, seqs(r))
	assert.True(t, read(t, e, at(49), 1).Gap, "a reader at 49 has lost number 50")
	assert.True(t, read(t, e, Cursor{}, 1).Gap, "and one that has read nothing has lost 1 to 50")
	assert.True(t, read(t, e, at(last+7), 0).Gap, "a number past the newest is no place in this numbering")
}

// The numbers begin again when the engine starts, and a number alone cannot
// say which numbering it was read from: a reader at 3 from before a
// restart, reading when the new numbering has reached 5, would be handed 4
// and 5 and never see the new 1 to 3. The epoch says. (Found by cli.)
func TestAReaderFromAnotherNumberingMeetsAGapWhateverItsNumber(t *testing.T) {
	before := eventsEngine(nil, "first-start-")
	raise(before, 3)
	committed := read(t, before, Cursor{}, 0).At
	require.Equal(t, uint64(3), committed.Seq)

	after := eventsEngine(nil, "second-start-")
	raise(after, 5) // among them, say, the process the reader waits on found lost
	r := read(t, after, committed, 0)
	assert.True(t, r.Gap, "its number is below the newest, and it is still from another numbering")
	assert.Empty(t, r.Events, "it is not handed 4 and 5 as if it had seen 1 to 3")
	assert.Equal(t, uint64(5), r.At.Seq)
	assert.NotEqual(t, committed.Epoch, r.At.Epoch)

	// it lists the processes, commits the new place, and reads on without a gap
	raise(after, 1)
	next := read(t, after, r.At, 0)
	assert.False(t, next.Gap)
	assert.Equal(t, []uint64{6}, seqs(next))
}

// The wake is coalesced: after one was taken there is no other for that
// workspace until its events have been read, however many are raised.
func TestAWorkspaceIsWokenOnceUntilItsEventsAreRead(t *testing.T) {
	w := &wakeLog{}
	e := eventsEngine(w, "e")
	raise(e, 5)
	assert.Equal(t, []uint64{1}, w.got, "one wake for the burst, at its first event")
	ow := &wakeLog{}
	raise(eventsEngine(ow, "other-"), 1)
	assert.Equal(t, []uint64{1}, ow.got, "another workspace's engine wakes for itself")
	assert.Len(t, w.got, 1)

	r := read(t, e, Cursor{}, 0)
	require.Len(t, r.Events, 5, "the read has all five, whatever number the wake carried")
	e.wakeDue()
	assert.Len(t, w.got, 1, "everything was read: no wake is owed")

	raise(e, 1)
	assert.Equal(t, uint64(6), w.got[len(w.got)-1], "after a read, the next event wakes again")
}

// A read that did not reach the newest event leaves a wake owed, made at
// the watcher's next tick.
func TestAPartialReadIsOwedAnotherWake(t *testing.T) {
	w := &wakeLog{}
	e := eventsEngine(w, "e")
	raise(e, 5)
	require.Len(t, read(t, e, Cursor{}, 2).Events, 2)
	assert.Len(t, w.got, 1)
	e.wakeDue()
	assert.Equal(t, []uint64{1, 5}, w.got, "the tick wakes for what the read left")
	e.wakeDue()
	assert.Len(t, w.got, 2, "and once")
}

// A wake the embedder could not take is made again at the watcher's next
// tick, with the newest number, until it is taken.
func TestAWakeThatFailedIsMadeAgain(t *testing.T) {
	w := &wakeLog{fail: errors.New("the post failed")}
	e := eventsEngine(w, "e")
	raise(e, 2)
	assert.Equal(t, []uint64{1, 2}, w.got, "a wake that failed does not hold the next event's back")
	e.wakeDue()
	assert.Equal(t, uint64(2), w.got[len(w.got)-1])
	n := len(w.got)
	w.fail = nil
	e.wakeDue()
	assert.Len(t, w.got, n+1, "taken this time")
	e.wakeDue()
	assert.Len(t, w.got, n+1, "and not made again")
}

// With nobody to wake, the events are there to be read all the same.
func TestEventsAreKeptWithNobodyToWake(t *testing.T) {
	e := eventsEngine(nil, "e")
	raise(e, 2)
	e.wakeDue()
	r := read(t, e, Cursor{}, 0)
	assert.Len(t, r.Events, 2)
	assert.Equal(t, uint64(2), r.Last)
	assert.False(t, r.Gap)
}

func TestAWatchsNameAndPatternAreChecked(t *testing.T) {
	_, err := checkWatch("ready", `ready on \d+`)
	require.NoError(t, err)
	for name, c := range map[string][2]string{
		"no pattern":          {"ready", ""},
		"a pattern too long":  {"ready", string(make([]byte, MaxWatchPattern+1))},
		"a bad pattern":       {"ready", "("},
		"no name":             {"", "ready"},
		"a name with a space": {"ready now", "ready"},
		"a name too long":     {string(make([]byte, MaxWatchName+1)), "ready"},
	} {
		_, err := checkWatch(c[0], c[1])
		assert.Error(t, err, name)
	}
}
