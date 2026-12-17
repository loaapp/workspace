package statetest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/engine/fault"
	"github.com/loaapp/workspace/engine/state"
)

// Version is the version of content, as the contract says one (§3.3).
func Version(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])[:12]
}

// File is a path that held content before a change, with mode 0644.
func File(path, content string) state.Before {
	return state.Before{Path: path, Version: Version(content), Mode: 0o644, Size: int64(len(content)), Content: strings.NewReader(content)}
}

// New is a path that did not exist before a change.
func New(path string) state.Before { return state.Before{Path: path, Version: state.Absent} }

// Change is a change of those paths, begun at T0.
func Change(id, call string, files ...state.Before) state.Change {
	return state.Change{ID: id, Call: call, At: T0, Files: files}
}

// Written is an outcome that leaves each of c's paths written, at a
// version of its own.
func Written(c state.Change) []state.After {
	out := make([]state.After, len(c.Files))
	for i, f := range c.Files {
		out[i] = state.After{Path: f.Path, Version: Version("after " + f.Path)}
	}
	return out
}

// Made begins and commits c, and answers the receipt.
func Made(t *testing.T, s state.State, c state.Change) state.Receipt {
	t.Helper()
	after := Written(c)
	kept, err := s.BeginReceipt(context.Background(), c)
	require.NoError(t, err)
	require.True(t, kept)
	r, err := s.CommitReceipt(context.Background(), c.ID, after)
	require.NoError(t, err)
	return r
}

// Before reads the content the path held before receipt id.
func Before(t *testing.T, s state.State, id, path string) string {
	t.Helper()
	rc, err := s.ReadBefore(context.Background(), id, path)
	require.NoError(t, err)
	defer rc.Close()
	b, err := io.ReadAll(rc)
	require.NoError(t, err)
	return string(b)
}

func ids(rs []state.Receipt) []string {
	out := []string{}
	for _, r := range rs {
		out = append(out, r.ID)
	}
	return out
}

func testReceiptRoundTrips(t *testing.T, s state.State) {
	ctx := context.Background()
	c := Change("r1", "call-1",
		File("src/app.go", "package app\n"),
		New("src/new.go"),
		File("old/name.txt", "moved\n"),
		New("new/name.txt"),
	)
	c.Files[0].Mode = 0o755
	c.Files[0].Intended = Version("package app // edited\n")
	c.At = T0.In(time.FixedZone("x", 3600))
	kept, err := s.BeginReceipt(ctx, c)
	require.NoError(t, err)
	assert.True(t, kept)

	begun, err := s.GetReceipt(ctx, "r1")
	require.NoError(t, err)
	want := state.Receipt{ID: "r1", Call: "call-1", At: T0, State: state.Unfinished, Kept: true, Files: []state.ReceiptFile{
		{Path: "src/app.go", Before: Version("package app\n"), Mode: 0o755, Size: 12, Intended: Version("package app // edited\n")},
		{Path: "src/new.go", Before: state.Absent},
		{Path: "old/name.txt", Before: Version("moved\n"), Mode: 0o644, Size: 6},
		{Path: "new/name.txt", Before: state.Absent},
	}}
	assert.Equal(t, want, begun)
	assert.Equal(t, time.UTC, begun.At.Location(), "its time in UTC")
	assert.Equal(t, int64(18), begun.Bytes(), "the content before is what is counted")

	unfinished, err := s.UnfinishedReceipts(ctx)
	require.NoError(t, err)
	assert.Equal(t, []state.Receipt{want}, unfinished, "begun and not committed")
	_, found, err := s.ReceiptByCall(ctx, "call-1")
	require.NoError(t, err)
	assert.False(t, found, "an unfinished receipt answers no call")

	assert.Equal(t, "package app\n", Before(t, s, "r1", "src/app.go"))
	assert.Equal(t, "moved\n", Before(t, s, "r1", "old/name.txt"))
	_, err = s.ReadBefore(ctx, "r1", "src/new.go")
	assert.True(t, fault.HasCode(err, state.CodeBeforeNotFound), "it was absent: %v", err)
	assert.Contains(t, err.Error(), "did not exist")
	_, err = s.ReadBefore(ctx, "r1", "elsewhere.go")
	assert.True(t, fault.HasCode(err, state.CodeBeforeNotFound), "%v", err)
	_, err = s.ReadBefore(ctx, "r9", "src/app.go")
	assert.True(t, fault.HasCode(err, state.CodeReceiptNotFound), "%v", err)

	after := []state.After{
		{Path: "new/name.txt", Version: Version("moved\n")},
		{Path: "src/app.go", Version: Version("package app // edited\n")},
		{Path: "src/new.go", Version: Version("package app\n")},
		{Path: "old/name.txt", Version: state.Absent, MovedTo: "new/name.txt"},
	}
	committed, err := s.CommitReceipt(ctx, "r1", after)
	require.NoError(t, err)
	want.State = state.Committed
	want.Files[0].After = Version("package app // edited\n")
	want.Files[1].After = Version("package app\n")
	want.Files[2].After, want.Files[2].MovedTo = state.Absent, "new/name.txt"
	want.Files[3].After = Version("moved\n")
	assert.Equal(t, want, committed, "in the order begun, whatever the order of the outcome")
	back, err := s.GetReceipt(ctx, "r1")
	require.NoError(t, err)
	assert.Equal(t, want, back)
	byCall, found, err := s.ReceiptByCall(ctx, "call-1")
	require.NoError(t, err)
	assert.True(t, found)
	assert.Equal(t, want, byCall, "the call sent again finds the receipt it made")
	unfinished, err = s.UnfinishedReceipts(ctx)
	require.NoError(t, err)
	assert.Empty(t, unfinished)
	assert.NotNil(t, unfinished, "an empty list, not a missing one")
	assert.Equal(t, "package app\n", Before(t, s, "r1", "src/app.go"), "the content before stays after the commit")

	// what a caller holds is its own
	back.Files[0].Path = "changed"
	again, _ := s.GetReceipt(ctx, "r1")
	assert.Equal(t, "src/app.go", again.Files[0].Path)

	// an empty file is content too
	Made(t, s, Change("r2", "", File("empty", "")))
	assert.Equal(t, "", Before(t, s, "r2", "empty"))
	_, found, err = s.ReceiptByCall(ctx, "")
	require.NoError(t, err)
	assert.False(t, found, "no call id is no call")
}

func testReceiptCommit(t *testing.T, s state.State) {
	ctx := context.Background()
	c := Change("r1", "", File("a", "1"), File("b", "2"))
	_, err := s.BeginReceipt(ctx, c)
	require.NoError(t, err)

	_, err = s.CommitReceipt(ctx, "r9", Written(c))
	assert.True(t, fault.HasCode(err, state.CodeReceiptNotFound), "%v", err)
	for name, after := range map[string][]state.After{
		"a path left out":      {{Path: "a", Version: "x"}},
		"a path not its own":   {{Path: "a", Version: "x"}, {Path: "b", Version: "y"}, {Path: "c", Version: "z"}},
		"a path twice":         {{Path: "a", Version: "x"}, {Path: "a", Version: "x"}, {Path: "b", Version: "y"}},
		"no version":           {{Path: "a"}, {Path: "b", Version: "y"}},
		"a move out of it":     {{Path: "a", Version: state.Absent, MovedTo: "c"}, {Path: "b", Version: "y"}},
		"a move onto the path": {{Path: "a", Version: state.Absent, MovedTo: "a"}, {Path: "b", Version: "y"}},
	} {
		_, err := s.CommitReceipt(ctx, "r1", after)
		assert.True(t, fault.HasCode(err, "internal"), "%s: %v", name, err)
	}
	r, err := s.GetReceipt(ctx, "r1")
	require.NoError(t, err)
	assert.Equal(t, state.Unfinished, r.State, "an outcome refused records nothing")

	_, err = s.CommitReceipt(ctx, "r1", Written(c))
	require.NoError(t, err)
	_, err = s.CommitReceipt(ctx, "r1", Written(c))
	assert.True(t, fault.HasCode(err, state.CodeReceiptState), "committed once: %v", err)
	assert.True(t, fault.HasCode(s.ResolveReceipt(ctx, "r1", state.PutBack), state.CodeReceiptState), "a committed receipt is not put back here")
}

func testReceiptResolve(t *testing.T, s state.State) {
	ctx := context.Background()
	for _, how := range []string{state.PutBack, state.Abandoned} {
		id := "r-" + how
		_, err := s.BeginReceipt(ctx, Change(id, "call-"+how, File("a", "before")))
		require.NoError(t, err)
		require.NoError(t, s.ResolveReceipt(ctx, id, how))
		r, err := s.GetReceipt(ctx, id)
		require.NoError(t, err)
		assert.Equal(t, how, r.State)
		assert.Equal(t, "before", Before(t, s, id, "a"), "its content stays, for a person to look at")
		assert.True(t, fault.HasCode(s.ResolveReceipt(ctx, id, how), state.CodeReceiptState), "not reported twice")
		_, err = s.CommitReceipt(ctx, id, []state.After{{Path: "a", Version: "x"}})
		assert.True(t, fault.HasCode(err, state.CodeReceiptState), "%v", err)
		_, found, err := s.ReceiptByCall(ctx, "call-"+how)
		require.NoError(t, err)
		assert.False(t, found, "its change was not made, or not known to be: it answers no call")
		// and the call, sent again, is a change anew
		Made(t, s, Change(id+"-again", "call-"+how, File("a", "before")))
	}
	unfinished, err := s.UnfinishedReceipts(ctx)
	require.NoError(t, err)
	assert.Empty(t, unfinished)

	_, err = s.BeginReceipt(ctx, Change("r9", "", File("a", "x")))
	require.NoError(t, err)
	assert.True(t, fault.HasCode(s.ResolveReceipt(ctx, "r9", state.Committed), "internal"), "resolved only as put back or abandoned")
	assert.True(t, fault.HasCode(s.ResolveReceipt(ctx, "r404", state.PutBack), state.CodeReceiptNotFound))
}

func testReceiptCall(t *testing.T, s state.State) {
	ctx := context.Background()
	_, err := s.BeginReceipt(ctx, Change("r1", "call-1", File("a", "1")))
	require.NoError(t, err)
	_, err = s.BeginReceipt(ctx, Change("r2", "call-1", File("b", "2")))
	assert.True(t, fault.HasCode(err, state.CodeReceiptCall), "an unfinished receipt holds its call: %v", err)
	_, err = s.CommitReceipt(ctx, "r1", []state.After{{Path: "a", Version: "x"}})
	require.NoError(t, err)
	_, err = s.BeginReceipt(ctx, Change("r2", "call-1", File("b", "2")))
	assert.True(t, fault.HasCode(err, state.CodeReceiptCall), "a committed one too: %v", err)
	_, err = s.GetReceipt(ctx, "r2")
	assert.True(t, fault.HasCode(err, state.CodeReceiptNotFound), "the refused begin recorded nothing")
	Made(t, s, Change("r2", "", File("b", "2")))
	Made(t, s, Change("r3", "", File("b", "2")))
	_, found, err := s.ReceiptByCall(ctx, "call-404")
	require.NoError(t, err)
	assert.False(t, found)
}

// What a call asked (a hash of its tool and arguments) is kept on its
// receipt from the begin, through the commit, and answered by every way a
// receipt is read; a receipt begun without it has none.
func testReceiptAsked(t *testing.T, s state.State) {
	ctx := context.Background()
	c := Change("r1", "call-1", File("a", "1"))
	c.Asked = "sha256:asked"
	_, err := s.BeginReceipt(ctx, c)
	require.NoError(t, err)
	unfinished, err := s.UnfinishedReceipts(ctx)
	require.NoError(t, err)
	require.Len(t, unfinished, 1)
	assert.Equal(t, "sha256:asked", unfinished[0].Asked, "kept from the begin")
	committed, err := s.CommitReceipt(ctx, "r1", Written(c))
	require.NoError(t, err)
	assert.Equal(t, "sha256:asked", committed.Asked, "through the commit")
	got, err := s.GetReceipt(ctx, "r1")
	require.NoError(t, err)
	assert.Equal(t, "sha256:asked", got.Asked)
	byCall, found, err := s.ReceiptByCall(ctx, "call-1")
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, "sha256:asked", byCall.Asked)
	all, err := s.ListReceipts(ctx)
	require.NoError(t, err)
	assert.Equal(t, "sha256:asked", all[0].Asked)
	none := Made(t, s, Change("r2", "call-2", File("b", "2")))
	assert.Empty(t, none.Asked, "a call that asked nothing recorded has none")
}

func testReceiptBegunBadly(t *testing.T, s state.State) {
	ctx := context.Background()
	Made(t, s, Change("r1", "", File("a", "1")))
	for name, c := range map[string]state.Change{
		"an id kept already":     Change("r1", "", File("a", "1")),
		"an id that is no name":  Change("../r2", "", File("a", "1")),
		"the journal's name":     Change("journal", "", File("a", "1")),
		"no id":                  Change("", "", File("a", "1")),
		"no path":                Change("r2", ""),
		"a path twice":           Change("r2", "", File("a", "1"), New("a")),
		"an empty path":          Change("r2", "", New("")),
		"no version":             Change("r2", "", state.Before{Path: "a"}),
		"content for no file":    Change("r2", "", state.Before{Path: "a", Version: state.Absent, Size: 1, Content: strings.NewReader("x")}),
		"a file with no content": Change("r2", "", state.Before{Path: "a", Version: Version("x"), Size: 1}),
	} {
		_, err := s.BeginReceipt(ctx, c)
		assert.True(t, fault.HasCode(err, "internal"), "%s: %v", name, err)
	}
	// content that is not the size it was said to be
	short := File("a", "1234")
	short.Size = 10
	_, err := s.BeginReceipt(ctx, Change("r2", "call-2", File("ok", "fine"), short))
	assert.True(t, fault.HasCode(err, "internal"), "%v", err)
	long := File("a", "1234")
	long.Size = 2
	_, err = s.BeginReceipt(ctx, Change("r2", "call-2", long))
	assert.True(t, fault.HasCode(err, "internal"), "%v", err)
	// content that cannot be read
	broken := File("a", "1234")
	broken.Content = io.MultiReader(strings.NewReader("12"), failing{})
	_, err = s.BeginReceipt(ctx, Change("r2", "call-2", broken))
	assert.Error(t, err)

	_, err = s.GetReceipt(ctx, "r2")
	assert.True(t, fault.HasCode(err, state.CodeReceiptNotFound), "a begin that failed recorded nothing: %v", err)
	list, err := s.ListReceipts(ctx)
	require.NoError(t, err)
	assert.Equal(t, []string{"r1"}, ids(list))
	Made(t, s, Change("r2", "call-2", File("a", "1234")))
}

type failing struct{}

func (failing) Read([]byte) (int, error) { return 0, errors.New("the disk went away") }

func testReceiptList(t *testing.T, s state.State) {
	ctx := context.Background()
	none, err := s.ListReceipts(ctx)
	require.NoError(t, err)
	assert.Empty(t, none)
	assert.NotNil(t, none, "an empty list, not a missing one")

	Made(t, s, Change("r1", "", File("a", "1")))
	_, err = s.BeginReceipt(ctx, Change("r2", "", File("a", "2")))
	require.NoError(t, err)
	// begun later at an earlier time: the order is the order begun
	early := Change("r0", "", File("a", "3"))
	early.At = T0.Add(-time.Hour)
	Made(t, s, early)
	list, err := s.ListReceipts(ctx)
	require.NoError(t, err)
	assert.Equal(t, []string{"r0", "r2", "r1"}, ids(list), "newest first")
	assert.Equal(t, state.Unfinished, list[1].State)
}

func testReceiptConcurrent(t *testing.T, s state.State) {
	ctx := context.Background()
	var wg sync.WaitGroup
	errs := make([]error, 8)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = s.BeginReceipt(ctx, Change("r"+string(rune('a'+i)), "call-1", File("a", strings.Repeat("x", 1000))))
		}()
	}
	wg.Wait()
	n := 0
	for _, err := range errs {
		if err == nil {
			n++
		} else {
			assert.True(t, fault.HasCode(err, state.CodeReceiptCall), "%v", err)
		}
	}
	assert.Equal(t, 1, n, "one of eight begins of one call records it")
	unfinished, err := s.UnfinishedReceipts(ctx)
	require.NoError(t, err)
	assert.Len(t, unfinished, 1)
}

func testReceiptCancelled(t *testing.T, s state.State) {
	Made(t, s, Change("r1", "call-1", File("a", "1")))
	_, err := s.BeginReceipt(context.Background(), Change("r2", "", File("a", "2")))
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	unavailable := func(op string, err error) {
		t.Helper()
		assert.True(t, fault.HasCode(err, "unavailable"), "%s: %v", op, err)
		assert.True(t, fault.IsRetryable(err), "%s", op)
	}
	_, err = s.BeginReceipt(ctx, Change("r3", "", File("a", "3")))
	unavailable("BeginReceipt", err)
	_, err = s.CommitReceipt(ctx, "r2", []state.After{{Path: "a", Version: "x"}})
	unavailable("CommitReceipt", err)
	unavailable("ResolveReceipt", s.ResolveReceipt(ctx, "r2", state.PutBack))
	_, err = s.GetReceipt(ctx, "r1")
	unavailable("GetReceipt", err)
	_, _, err = s.ReceiptByCall(ctx, "call-1")
	unavailable("ReceiptByCall", err)
	_, err = s.ListReceipts(ctx)
	unavailable("ListReceipts", err)
	_, err = s.UnfinishedReceipts(ctx)
	unavailable("UnfinishedReceipts", err)
	_, err = s.ReadBefore(ctx, "r1", "a")
	unavailable("ReadBefore", err)

	// nothing was done for the caller that had gone
	_, err = s.GetReceipt(context.Background(), "r3")
	assert.True(t, fault.HasCode(err, state.CodeReceiptNotFound))
	r, _ := s.GetReceipt(context.Background(), "r2")
	assert.Equal(t, state.Unfinished, r.State)
}

func testReceiptClosed(t *testing.T, s state.State) {
	ctx := context.Background()
	Made(t, s, Change("r1", "", File("a", "1")))
	require.NoError(t, s.Close())
	_, err := s.GetReceipt(ctx, "r1")
	assert.True(t, fault.HasCode(err, "unavailable"), "%v", err)
	_, err = s.BeginReceipt(ctx, Change("r2", "", File("a", "2")))
	assert.True(t, fault.HasCode(err, "unavailable"), "%v", err)
	_, err = s.ReadBefore(ctx, "r1", "a")
	assert.True(t, fault.HasCode(err, "unavailable"), "%v", err)
}

// RunRetention runs the cases of what is kept of receipts against a State.
// open returns a new, empty one keeping receipts by keep.
func RunRetention(t *testing.T, open func(t *testing.T, keep state.Retention) state.State) {
	for name, fn := range map[string]func(*testing.T, func(state.Retention) state.State){
		"ByCount":           testRetentionByCount,
		"ByBytes":           testRetentionByBytes,
		"NeverUnfinished":   testRetentionNeverUnfinished,
		"PastTheBoundAlone": testRetentionPastTheBoundAlone,
		"PastTheBound":      testRetentionPastTheBound,
		"Defaults":          testRetentionDefaults,
		"Said":              testRetentionSaid,
	} {
		t.Run(name, func(t *testing.T) {
			fn(t, func(keep state.Retention) state.State {
				s := open(t, keep)
				t.Cleanup(func() { _ = s.Close() })
				return s
			})
		})
	}
}

// A state says what it keeps of receipts, each bound as it was handed in
// or its default where it was not: what a result tells a model of them.
func testRetentionSaid(t *testing.T, open func(state.Retention) state.State) {
	assert.Equal(t, state.Retention{Receipts: 3, Bytes: 10}, open(state.Retention{Receipts: 3, Bytes: 10}).Retention())
	assert.Equal(t, state.Retention{Receipts: state.DefaultReceipts, Bytes: 10}, open(state.Retention{Bytes: 10}).Retention())
	assert.Equal(t, state.Retention{Receipts: state.DefaultReceipts, Bytes: state.DefaultReceiptBytes}, open(state.Retention{}).Retention())
}

func list(t *testing.T, s state.State) []string {
	t.Helper()
	rs, err := s.ListReceipts(context.Background())
	require.NoError(t, err)
	return ids(rs)
}

func testRetentionByCount(t *testing.T, open func(state.Retention) state.State) {
	s := open(state.Retention{Receipts: 3})
	for _, id := range []string{"r1", "r2", "r3"} {
		Made(t, s, Change(id, "call-"+id, File("a", id)))
	}
	assert.Equal(t, []string{"r3", "r2", "r1"}, list(t, s), "at the bound, all kept")
	Made(t, s, Change("r4", "", File("a", "r4")))
	Made(t, s, Change("r5", "", File("a", "r5")))
	assert.Equal(t, []string{"r5", "r4", "r3"}, list(t, s), "the oldest go first")
	_, err := s.GetReceipt(context.Background(), "r1")
	assert.True(t, fault.HasCode(err, state.CodeReceiptNotFound))
	_, err = s.ReadBefore(context.Background(), "r2", "a")
	assert.True(t, fault.HasCode(err, state.CodeReceiptNotFound))
	_, found, _ := s.ReceiptByCall(context.Background(), "call-r1")
	assert.False(t, found, "a receipt removed answers its call no more")
	_, found, _ = s.ReceiptByCall(context.Background(), "call-r3")
	assert.True(t, found)
}

func testRetentionByBytes(t *testing.T, open func(state.Retention) state.State) {
	s := open(state.Retention{Bytes: 10})
	Made(t, s, Change("r1", "", File("a", "1111")))
	Made(t, s, Change("r2", "", File("a", "2222"), New("b")))
	assert.Equal(t, []string{"r2", "r1"}, list(t, s), "8 bytes of 10")
	Made(t, s, Change("r3", "", File("a", "3333")))
	assert.Equal(t, []string{"r3", "r2"}, list(t, s), "12 bytes is past 10: the oldest goes")
	Made(t, s, Change("r4", "", File("a", "0123456789")))
	assert.Equal(t, []string{"r4"}, list(t, s), "as many go as it takes")
	Made(t, s, Change("r5", "", New("c"), New("d")))
	assert.Equal(t, []string{"r5", "r4"}, list(t, s), "a receipt of new files keeps nothing and counts nothing")
	assert.Equal(t, "0123456789", Before(t, s, "r4", "a"))
}

func testRetentionNeverUnfinished(t *testing.T, open func(state.Retention) state.State) {
	ctx := context.Background()
	s := open(state.Retention{Receipts: 2, Bytes: 4})
	_, err := s.BeginReceipt(ctx, Change("r1", "", File("a", "1111")))
	require.NoError(t, err)
	Made(t, s, Change("r2", "", File("a", "22")))
	Made(t, s, Change("r3", "", File("a", "3")))
	Made(t, s, Change("r4", "", New("b")))
	assert.Equal(t, []string{"r4", "r1"}, list(t, s), "the unfinished one stays, its bytes not counted, and the others go round it")
	assert.Equal(t, "1111", Before(t, s, "r1", "a"))
	require.NoError(t, s.ResolveReceipt(ctx, "r1", state.PutBack))
	Made(t, s, Change("r5", "", New("c")))
	assert.Equal(t, []string{"r5", "r4"}, list(t, s), "resolved, it goes with the oldest")
}

// The bound for content is the receipt's own: one past it alone is kept
// without content, and the receipts before it stay.
func testRetentionPastTheBoundAlone(t *testing.T, open func(state.Retention) state.State) {
	ctx := context.Background()
	s := open(state.Retention{Bytes: 4})
	Made(t, s, Change("r1", "", File("a", "1234")))
	c := Change("r2", "", File("b", "12345"))
	kept, err := s.BeginReceipt(ctx, c)
	require.NoError(t, err)
	assert.False(t, kept)
	_, err = s.CommitReceipt(ctx, "r2", Written(c))
	require.NoError(t, err)
	assert.Equal(t, []string{"r2", "r1"}, list(t, s))
	assert.Equal(t, "1234", Before(t, s, "r1", "a"))
}

func testRetentionDefaults(t *testing.T, open func(state.Retention) state.State) {
	assert.Equal(t, state.Retention{Receipts: 100, Bytes: 64 << 20}, state.Retention{}.Normal())
	s := open(state.Retention{})
	for i := range 101 {
		Made(t, s, Change(fmt.Sprintf("r%03d", i), "", New("a")))
	}
	got := list(t, s)
	assert.Len(t, got, 100)
	assert.Equal(t, "r100", got[0])
	assert.Equal(t, "r001", got[99], "the first went")
}

// A change whose own content before is past the bound keeps all of it while
// it is unfinished, for that is what puts it back; the begin says it will
// not be kept after. Committed or resolved, its content is dropped and the
// receipt stays without it.
func testRetentionPastTheBound(t *testing.T, open func(state.Retention) state.State) {
	ctx := context.Background()
	s := open(state.Retention{Bytes: 4})
	for _, end := range []string{state.Committed, state.PutBack, state.Abandoned} {
		id := "r-" + end
		c := Change(id, "call-"+end, File("big.bin", "123456"), File("b", "78"), New("n"))
		kept, err := s.BeginReceipt(ctx, c)
		require.NoError(t, err)
		assert.False(t, kept, "the begin says the content will not be kept once committed")
		r, err := s.GetReceipt(ctx, id)
		require.NoError(t, err)
		assert.True(t, r.Kept, "while it is unfinished, all of it is kept")
		unfinished, err := s.UnfinishedReceipts(ctx)
		require.NoError(t, err)
		assert.Equal(t, []string{id}, ids(unfinished))
		assert.Equal(t, "123456", Before(t, s, id, "big.bin"))
		assert.Equal(t, "78", Before(t, s, id, "b"))

		if end == state.Committed {
			r, err = s.CommitReceipt(ctx, id, Written(c))
			require.NoError(t, err)
		} else {
			require.NoError(t, s.ResolveReceipt(ctx, id, end))
			r, err = s.GetReceipt(ctx, id)
			require.NoError(t, err)
		}
		assert.Equal(t, end, r.State)
		assert.False(t, r.Kept, "%s, the content past the bound is dropped", end)
		assert.Zero(t, r.Bytes())
		assert.Equal(t, int64(6), r.Files[0].Size, "and what was there is still said")
		back, err := s.GetReceipt(ctx, id)
		require.NoError(t, err)
		assert.Equal(t, r, back)
		_, err = s.ReadBefore(ctx, id, "big.bin")
		assert.True(t, fault.HasCode(err, state.CodeBeforeNotFound), "%v", err)
		assert.Contains(t, err.Error(), "past the bound")
	}
	_, found, err := s.ReceiptByCall(ctx, "call-"+state.Committed)
	require.NoError(t, err)
	assert.True(t, found, "a call sent twice is answered once all the same")
	assert.Equal(t, []string{"r-abandoned", "r-put_back", "r-committed"}, list(t, s))
}
