// Package statetest is the contract every State is held to: the memory one
// and the files one run the same cases, and a difference between them is a
// defect in one of them. The process cases are those of the suite of the
// stores the engine had when it served many workspaces, carried here before
// those stores went.
package statetest

import (
	"bytes"
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/engine/fault"
	"github.com/loaapp/workspace/engine/state"
)

// Run's cases of receipts are in receipts.go, with RunRetention's.

// T0 is the suite's time.
var T0 = time.Date(2026, 11, 12, 9, 0, 0, 0, time.UTC)

// Sample is a running process with the id.
func Sample(id string) state.Process {
	return state.Process{ID: id, Command: "npm run dev", Cwd: "web", PID: 4242, State: state.Running, StartedAt: T0}
}

// Run runs the contract against a State. open returns a new, empty one for
// each case.
func Run(t *testing.T, open func(t *testing.T) state.State) {
	for name, fn := range map[string]func(*testing.T, state.State){
		"ProcessRoundTrips":       testRoundTrips,
		"ProcessCreateIdempotent": testCreateIdempotent,
		"ProcessList":             testList,
		"ProcessSave":             testSave,
		"ProcessNotFound":         testNotFound,
		"ProcessConcurrent":       testConcurrent,
		"Output":                  testOutput,
		"Blobs":                   testBlobs,
		"Cancelled":               testCancelled,
		"Closed":                  testClosed,
		"ReceiptRoundTrips":       testReceiptRoundTrips,
		"ReceiptCommit":           testReceiptCommit,
		"ReceiptResolve":          testReceiptResolve,
		"ReceiptCall":             testReceiptCall,
		"ReceiptAsked":            testReceiptAsked,
		"ReceiptBegunBadly":       testReceiptBegunBadly,
		"ReceiptList":             testReceiptList,
		"ReceiptConcurrent":       testReceiptConcurrent,
		"ReceiptCancelled":        testReceiptCancelled,
		"ReceiptClosed":           testReceiptClosed,
	} {
		t.Run(name, func(t *testing.T) {
			s := open(t)
			t.Cleanup(func() { _ = s.Close() })
			fn(t, s)
		})
	}
}

func create(t *testing.T, s state.State, p state.Process) state.Process {
	t.Helper()
	got, created, err := s.CreateProcess(context.Background(), p)
	require.NoError(t, err)
	require.True(t, created)
	return got
}

func testRoundTrips(t *testing.T, s state.State) {
	ctx := context.Background()
	p := Sample("p1")
	p.Ports = []int{5173, 24678}
	p.Call = "call-7"
	p.Watches = []state.Watch{{Name: "ready", Pattern: "ready in"}, {Name: "port", Pattern: `on \d+`, Matched: true, Line: "listening on 5173", Offset: 42}}
	assert.Equal(t, p, create(t, s, p))
	back, err := s.GetProcess(ctx, "p1")
	require.NoError(t, err)
	assert.Equal(t, p, back, "every field round-trips")

	bare := state.Process{ID: "p2", Command: "true", State: state.Running, StartedAt: T0}
	create(t, s, bare)
	back, err = s.GetProcess(ctx, "p2")
	require.NoError(t, err)
	assert.Equal(t, bare, back, "empty ports and watches come back empty")
	assert.Nil(t, back.Ports)
	assert.Nil(t, back.Watches)
	assert.True(t, back.EndedAt.IsZero())

	// a time in another zone is stored as the same moment, in UTC
	local := Sample("p3")
	local.StartedAt = T0.In(time.FixedZone("x", 3600))
	got := create(t, s, local)
	assert.True(t, got.StartedAt.Equal(T0))
	assert.Equal(t, time.UTC, got.StartedAt.Location())
}

func testCreateIdempotent(t *testing.T, s state.State) {
	ctx := context.Background()
	first := create(t, s, Sample("p1"))
	other := Sample("p1")
	other.Command = "another command"
	got, created, err := s.CreateProcess(ctx, other)
	require.NoError(t, err)
	assert.False(t, created)
	assert.Equal(t, first, got, "the process as it was")

	_, _, err = s.CreateProcess(ctx, Sample("../escape"))
	assert.Error(t, err, "an id that could not be a name on disk")
	_, _, err = s.CreateProcess(ctx, Sample(""))
	assert.Error(t, err)
}

func testList(t *testing.T, s state.State) {
	ctx := context.Background()
	none, err := s.ListProcesses(ctx)
	require.NoError(t, err)
	assert.Empty(t, none)
	assert.NotNil(t, none, "an empty list, not a missing one")

	later := Sample("p0")
	later.StartedAt = T0.Add(time.Second)
	create(t, s, later)
	create(t, s, Sample("p2"))
	create(t, s, Sample("p1"))
	got, err := s.ListProcesses(ctx)
	require.NoError(t, err)
	ids := []string{}
	for _, p := range got {
		ids = append(ids, p.ID)
	}
	assert.Equal(t, []string{"p1", "p2", "p0"}, ids, "by start, then id")
}

func testSave(t *testing.T, s state.State) {
	ctx := context.Background()
	p := create(t, s, Sample("p1"))
	p.Ports = []int{3000}
	p.Watches = []state.Watch{{Name: "ready", Pattern: "ready"}}
	require.NoError(t, s.SaveProcess(ctx, p))
	back, _ := s.GetProcess(ctx, "p1")
	assert.Equal(t, p, back)

	p.State, p.Exit, p.EndedAt = state.Exited, 2, T0.Add(time.Hour)
	p.Watches[0].Matched, p.Watches[0].Line, p.Watches[0].Offset = true, "ready in 300 ms", 17
	require.NoError(t, s.SaveProcess(ctx, p))
	back, _ = s.GetProcess(ctx, "p1")
	assert.Equal(t, p, back)

	p.Reason = "a later note"
	require.NoError(t, s.SaveProcess(ctx, p), "an ended process takes its notes")

	p.State = state.Running
	err := s.SaveProcess(ctx, p)
	assert.True(t, fault.HasCode(err, state.CodeProcessState), "%v", err)
	back, _ = s.GetProcess(ctx, "p1")
	assert.Equal(t, state.Exited, back.State, "an ended process does not run again")

	// what a caller holds is its own: changing it changes nothing stored
	back.Ports[0] = 9
	again, _ := s.GetProcess(ctx, "p1")
	assert.Equal(t, []int{3000}, again.Ports)
}

func testNotFound(t *testing.T, s state.State) {
	ctx := context.Background()
	_, err := s.GetProcess(ctx, "p9")
	assert.True(t, fault.HasCode(err, state.CodeProcessNotFound), "%v", err)
	assert.True(t, fault.HasCode(s.SaveProcess(ctx, Sample("p9")), state.CodeProcessNotFound))
	assert.True(t, fault.HasCode(s.AppendOutput(ctx, "p9", []byte("x")), state.CodeProcessNotFound))
	_, _, err = s.ReadOutput(ctx, "p9", 0, 10)
	assert.True(t, fault.HasCode(err, state.CodeProcessNotFound), "%v", err)
	_, err = s.GetProcess(ctx, "../../etc/passwd")
	assert.True(t, fault.HasCode(err, state.CodeProcessNotFound), "an id that is no id is a process there is not: %v", err)
}

func testConcurrent(t *testing.T, s state.State) {
	ctx := context.Background()
	var wg sync.WaitGroup
	created := make([]bool, 8)
	errs := make([]error, 8)
	for i := range created {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, created[i], errs[i] = s.CreateProcess(ctx, Sample("p1"))
		}()
	}
	wg.Wait()
	n := 0
	for i := range created {
		require.NoError(t, errs[i])
		if created[i] {
			n++
		}
	}
	assert.Equal(t, 1, n, "one of eight concurrent starts creates the process")

	// appends made at once are each whole, in some order
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = s.AppendOutput(ctx, "p1", []byte(strings.Repeat(string(rune('a'+i)), 100)+"\n"))
		}()
	}
	wg.Wait()
	out, size, err := s.ReadOutput(ctx, "p1", 0, 1<<20)
	require.NoError(t, err)
	assert.Equal(t, int64(8*101), size)
	for _, line := range strings.Split(strings.TrimSuffix(string(out), "\n"), "\n") {
		assert.Equal(t, strings.Repeat(line[:1], 100), line, "no append was cut into another")
	}
}

func testOutput(t *testing.T, s state.State) {
	ctx := context.Background()
	create(t, s, Sample("p1"))
	out, size, err := s.ReadOutput(ctx, "p1", 0, 100)
	require.NoError(t, err)
	assert.Empty(t, out, "it has printed nothing")
	assert.NotNil(t, out)
	assert.Zero(t, size)

	require.NoError(t, s.AppendOutput(ctx, "p1", []byte("booting\n")))
	require.NoError(t, s.AppendOutput(ctx, "p1", []byte("ready on 5173\n")))
	require.NoError(t, s.AppendOutput(ctx, "p1", nil))
	whole := "booting\nready on 5173\n"
	out, size, err = s.ReadOutput(ctx, "p1", 0, 1000)
	require.NoError(t, err)
	assert.Equal(t, whole, string(out))
	assert.Equal(t, int64(len(whole)), size)

	out, size, _ = s.ReadOutput(ctx, "p1", 8, 5)
	assert.Equal(t, "ready", string(out), "from an offset, bounded")
	assert.Equal(t, int64(len(whole)), size, "the size is the whole output's")
	out, _, _ = s.ReadOutput(ctx, "p1", int64(len(whole)), 10)
	assert.Empty(t, out, "at the end")
	out, _, _ = s.ReadOutput(ctx, "p1", 9999, 10)
	assert.Empty(t, out, "past the end")
	out, _, _ = s.ReadOutput(ctx, "p1", -5, 7)
	assert.Equal(t, "booting", string(out), "a negative offset reads from the start")
	out, _, _ = s.ReadOutput(ctx, "p1", 0, 0)
	assert.Empty(t, out, "a limit of nothing")

	// bytes that are not text are kept as they are
	create(t, s, Sample("p2"))
	raw := []byte{0, 1, 2, 0xff, '\n', 0xfe}
	require.NoError(t, s.AppendOutput(ctx, "p2", raw))
	out, _, _ = s.ReadOutput(ctx, "p2", 0, 100)
	assert.True(t, bytes.Equal(raw, out))
	// and one process's output is its own
	out, _, _ = s.ReadOutput(ctx, "p1", 0, 7)
	assert.Equal(t, "booting", string(out))
}

func testBlobs(t *testing.T, s state.State) {
	ctx := context.Background()
	diff := []byte("--- a/calc.go\n+++ b/calc.go\n")
	ref, err := s.PutBlob(ctx, diff)
	require.NoError(t, err)
	assert.Equal(t, state.BlobRef(diff), ref, "a blob is named by what it holds")
	assert.True(t, state.IsBlobRef(ref))
	again, err := s.PutBlob(ctx, diff)
	require.NoError(t, err)
	assert.Equal(t, ref, again, "the same data kept twice has one name")

	back, err := s.GetBlob(ctx, ref)
	require.NoError(t, err)
	assert.Equal(t, diff, back)
	back[0] = 'X'
	once, _ := s.GetBlob(ctx, ref)
	assert.Equal(t, diff, once, "what a caller holds is its own")

	empty, err := s.PutBlob(ctx, nil)
	require.NoError(t, err)
	got, err := s.GetBlob(ctx, empty)
	require.NoError(t, err)
	assert.Empty(t, got)

	for _, bad := range []string{strings.Repeat("0", 32), "", "../version", "not-a-ref"} {
		_, err = s.GetBlob(ctx, bad)
		assert.True(t, fault.HasCode(err, state.CodeBlobNotFound), "%q: %v", bad, err)
	}
}

func testCancelled(t *testing.T, s state.State) {
	create(t, s, Sample("p1"))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	unavailable := func(op string, err error) {
		t.Helper()
		assert.True(t, fault.HasCode(err, "unavailable"), "%s: %v", op, err)
		assert.True(t, fault.IsRetryable(err), "%s: a caller that has gone may come back", op)
	}
	_, _, err := s.CreateProcess(ctx, Sample("p2"))
	unavailable("CreateProcess", err)
	_, err = s.GetProcess(ctx, "p1")
	unavailable("GetProcess", err)
	_, err = s.ListProcesses(ctx)
	unavailable("ListProcesses", err)
	unavailable("SaveProcess", s.SaveProcess(ctx, Sample("p1")))
	unavailable("AppendOutput", s.AppendOutput(ctx, "p1", []byte("x")))
	_, _, err = s.ReadOutput(ctx, "p1", 0, 1)
	unavailable("ReadOutput", err)
	_, err = s.PutBlob(ctx, []byte("x"))
	unavailable("PutBlob", err)
	_, err = s.GetBlob(ctx, state.BlobRef([]byte("x")))
	unavailable("GetBlob", err)

	// nothing was done for the caller that had gone
	_, err = s.GetProcess(context.Background(), "p2")
	assert.True(t, fault.HasCode(err, state.CodeProcessNotFound))
}

func testClosed(t *testing.T, s state.State) {
	ctx := context.Background()
	create(t, s, Sample("p1"))
	require.NoError(t, s.Close())
	require.NoError(t, s.Close(), "closing twice is harmless")
	_, err := s.GetProcess(ctx, "p1")
	assert.True(t, fault.HasCode(err, "unavailable"), "a closed state answers nothing: %v", err)
	_, _, err = s.CreateProcess(ctx, Sample("p2"))
	assert.True(t, fault.HasCode(err, "unavailable"), "%v", err)
	assert.True(t, fault.HasCode(s.AppendOutput(ctx, "p1", []byte("x")), "unavailable"))
}
