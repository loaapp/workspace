package files

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/engine/fault"
	"github.com/loaapp/workspace/engine/state"
	"github.com/loaapp/workspace/engine/state/statetest"
)

func journalOf(t *testing.T, dir string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, "receipts", "journal"))
	require.NoError(t, err)
	return raw
}

// records is the journal's records, each line whole.
func records(t *testing.T, dir string) [][]byte {
	t.Helper()
	raw := journalOf(t, dir)
	var out [][]byte
	for len(raw) > 0 {
		_, n, ok := decodeRecord(raw)
		require.True(t, ok, "every record of the journal reads: %q", raw)
		out = append(out, raw[:n])
		raw = raw[n:]
	}
	return out
}

func entries(t *testing.T, dir string) []string {
	t.Helper()
	es, err := os.ReadDir(dir)
	require.NoError(t, err)
	out := []string{}
	for _, e := range es {
		out = append(out, e.Name())
	}
	return out
}

// A stop after a begin and before its commit: opened again, the receipt is
// answered as unfinished, with everything needed to put its files back,
// content of megabytes among it. Said what was done with it, it is not
// answered again.
func TestAReceiptBegunAndNeverCommittedIsFoundUnfinished(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	s := mustOpen(t, dir)
	statetest.Made(t, s, statetest.Change("r1", "call-1", statetest.File("done.txt", "done")))
	large := strings.Repeat("0123456789abcdef", 3<<16) // 3 MiB
	c := statetest.Change("r2", "call-2", statetest.File("big.bin", large), statetest.New("added.txt"))
	c.Files[0].Mode = 0o755
	c.Files[1].Intended = statetest.Version("new")
	kept, err := s.BeginReceipt(bg, c)
	require.NoError(t, err)
	require.True(t, kept)
	begun, err := s.GetReceipt(bg, "r2")
	require.NoError(t, err)
	require.NoError(t, s.Close()) // the machine stops: nothing more is written

	again := mustOpen(t, dir)
	unfinished, err := again.UnfinishedReceipts(bg)
	require.NoError(t, err)
	require.Equal(t, []state.Receipt{begun}, unfinished, "the change a stop cut short, whole")
	assert.Equal(t, os.FileMode(0o755), unfinished[0].Files[0].Mode)
	assert.Equal(t, statetest.Version("new"), unfinished[0].Files[1].Intended)
	assert.Equal(t, large, statetest.Before(t, again, "r2", "big.bin"))
	assert.Empty(t, again.Damaged())
	_, found, err := again.ReceiptByCall(bg, "call-2")
	require.NoError(t, err)
	assert.False(t, found)
	_, found, _ = again.ReceiptByCall(bg, "call-1")
	assert.True(t, found)

	require.NoError(t, again.ResolveReceipt(bg, "r2", state.PutBack))
	require.NoError(t, again.Close())
	third := mustOpen(t, dir)
	unfinished, err = third.UnfinishedReceipts(bg)
	require.NoError(t, err)
	assert.Empty(t, unfinished, "not reported twice")
	r, err := third.GetReceipt(bg, "r2")
	require.NoError(t, err)
	assert.Equal(t, state.PutBack, r.State)
}

// A call that made a change is found again by its id after the state is
// opened again, so that the call sent twice across a restart is answered
// once.
func TestACallIsFoundAgainAfterTheStateIsOpenedAgain(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	s := mustOpen(t, dir)
	made := statetest.Made(t, s, statetest.Change("r1", "call-7", statetest.File("a.go", "package a\n")))
	require.NoError(t, s.Close())

	again := mustOpen(t, dir)
	got, found, err := again.ReceiptByCall(bg, "call-7")
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, made, got)
	_, err = again.BeginReceipt(bg, statetest.Change("r2", "call-7", statetest.File("a.go", "package a\n")))
	assert.True(t, fault.HasCode(err, state.CodeReceiptCall), "%v", err)
	assert.Equal(t, "package a\n", statetest.Before(t, again, "r1", "a.go"))
}

// What a call asked is found again with its receipt after the state is
// opened again, committed or unfinished. A receipt that holds none is
// written as a receipt was before receipts held it (no field at all), and
// reads back with none.
func TestWhatACallAskedIsFoundAgainAfterTheStateIsOpenedAgain(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	s := mustOpen(t, dir)
	c := statetest.Change("r1", "call-1", statetest.File("a.go", "package a\n"))
	c.Asked = "sha256:one"
	statetest.Made(t, s, c)
	old := statetest.Made(t, s, statetest.Change("r2", "call-2", statetest.File("b.go", "package b\n")))
	cut := statetest.Change("r3", "call-3", statetest.File("c.go", "package c\n"))
	cut.Asked = "sha256:three"
	_, err := s.BeginReceipt(bg, cut)
	require.NoError(t, err)
	require.NoError(t, s.Close())
	assert.NotContains(t, string(journalOf(t, dir)), `"asked":""`, "none is no field")
	meta, err := os.ReadFile(filepath.Join(dir, "receipts", old.ID, "meta.json"))
	require.NoError(t, err)
	assert.NotContains(t, string(meta), "asked", "a receipt with none is written as one was before")

	again := mustOpen(t, dir)
	got, found, err := again.ReceiptByCall(bg, "call-1")
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, "sha256:one", got.Asked)
	got, found, err = again.ReceiptByCall(bg, "call-2")
	require.NoError(t, err)
	require.True(t, found)
	assert.Empty(t, got.Asked)
	unfinished, err := again.UnfinishedReceipts(bg)
	require.NoError(t, err)
	require.Len(t, unfinished, 1)
	assert.Equal(t, "sha256:three", unfinished[0].Asked, "an unfinished receipt keeps it across a stop")
}

// The end of the journal cut short by a stop, or not holding its checksum,
// is dropped at open, set aside under damaged/ and said; never a failure to
// open, and never guessed at. What came before it stands.
func TestATornEndOfTheJournalIsDroppedAndSaid(t *testing.T) {
	commit, err := encodeRecord(journalRecord{Kind: recCommit, Receipt: &state.Receipt{ID: "r2", State: state.Committed}})
	require.NoError(t, err)
	badSum := append([]byte{}, commit...)
	badSum[9] ^= 1
	for name, tail := range map[string][]byte{
		"half a record":         commit[:len(commit)/2],
		"a header alone":        commit[:12],
		"no newline":            commit[:len(commit)-1],
		"a checksum that fails": badSum,
		"what is not a record":  []byte("\x00\x00\x00garbage"),
		"a record of nothing":   mustEncode(t, journalRecord{Kind: "nothing"}),
	} {
		t.Run(name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "state")
			s := mustOpen(t, dir)
			made := statetest.Made(t, s, statetest.Change("r1", "call-1", statetest.File("a", "1")))
			_, err := s.BeginReceipt(bg, statetest.Change("r2", "call-2", statetest.File("b", "2")))
			require.NoError(t, err)
			require.NoError(t, s.Close())
			f, err := os.OpenFile(filepath.Join(dir, "receipts", "journal"), os.O_WRONLY|os.O_APPEND, 0o600)
			require.NoError(t, err)
			_, err = f.Write(tail)
			require.NoError(t, err)
			require.NoError(t, f.Close())

			again, err := Open(dir)
			require.NoError(t, err, "a torn journal is never a failure to open")
			defer again.Close()
			assert.Equal(t, []string{"receipts/journal"}, again.Damaged())
			set, err := os.ReadFile(filepath.Join(dir, "damaged", "receipts-journal"))
			require.NoError(t, err)
			assert.Equal(t, tail, set, "what was dropped is set aside whole, for a person to look at")
			back, err := again.GetReceipt(bg, "r1")
			require.NoError(t, err)
			assert.Equal(t, made, back, "what came before stands")
			unfinished, err := again.UnfinishedReceipts(bg)
			require.NoError(t, err)
			assert.Equal(t, []string{"r2"}, []string{unfinished[0].ID}, "the commit that was cut short was not made")
			assert.Len(t, records(t, dir), 2, "the journal holds whole records only, written anew")

			// and the journal goes on: a record appended after it reads
			_, err = again.CommitReceipt(bg, "r2", []state.After{{Path: "b", Version: "x"}})
			require.NoError(t, err)
			require.NoError(t, again.Close())
			third := mustOpen(t, dir)
			assert.Empty(t, third.Damaged(), "said once")
			r, err := third.GetReceipt(bg, "r2")
			require.NoError(t, err)
			assert.Equal(t, state.Committed, r.State)
		})
	}
}

func mustEncode(t *testing.T, rec journalRecord) []byte {
	t.Helper()
	b, err := encodeRecord(rec)
	require.NoError(t, err)
	return b
}

// A stop after a begin wrote what was there before and before its record
// reached the journal: no receipt, and nothing of it is left.
func TestABeginStoppedBeforeItsRecordLeavesNoReceipt(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	s := mustOpen(t, dir)
	statetest.Made(t, s, statetest.Change("r1", "", statetest.File("a", "1")))
	_, err := s.BeginReceipt(bg, statetest.Change("r2", "call-2", statetest.File("b", "2"), statetest.File("c", "3")))
	require.NoError(t, err)
	require.NoError(t, s.Close())
	// the disk as the stop left it: r2's files written, its record not
	recs := records(t, dir)
	require.Len(t, recs, 3, "begin r1, commit r1, begin r2")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "receipts", "journal"), bytes.Join(recs[:2], nil), 0o600))
	_, err = os.Stat(filepath.Join(dir, "receipts", "r2", "before", "1"))
	require.NoError(t, err)

	again := mustOpen(t, dir)
	_, err = again.GetReceipt(bg, "r2")
	assert.True(t, fault.HasCode(err, state.CodeReceiptNotFound), "never a receipt: %v", err)
	unfinished, err := again.UnfinishedReceipts(bg)
	require.NoError(t, err)
	assert.Empty(t, unfinished)
	assert.Equal(t, []string{"journal", "r1"}, entries(t, filepath.Join(dir, "receipts")), "nothing of it is left")
	assert.Empty(t, again.Damaged(), "nothing was damaged: the change had not begun")
	statetest.Made(t, again, statetest.Change("r2", "call-2", statetest.File("b", "2")))
}

// A stop between a file of content and its rename leaves a file in tmp/ and
// part of a receipt's directory: both are removed at open.
func TestContentStoppedOnItsWayToARenameIsRemoved(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	require.NoError(t, mustOpen(t, dir).Close())
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "receipts", "r7", "before"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "receipts", "r7", "before", "0"), []byte("the first file"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "tmp", "record-99"), []byte("the second fi"), 0o600))

	again := mustOpen(t, dir)
	assert.Empty(t, entries(t, filepath.Join(dir, "tmp")))
	assert.Empty(t, entries(t, filepath.Join(dir, "receipts")))
	_, err := again.GetReceipt(bg, "r7")
	assert.True(t, fault.HasCode(err, state.CodeReceiptNotFound))
	statetest.Made(t, again, statetest.Change("r7", "", statetest.File("a", "1")))
}

// A begin that fails at any step of writing what was there before records
// nothing and leaves nothing behind.
func TestABeginThatFailsPartWayLeavesNothing(t *testing.T) {
	for _, stop := range []string{"create a file in tmp", "write it", "sync it", "rename it to 1", "sync the directory before", "sync the directory r1", "sync the directory receipts", "rename it to meta.json"} {
		t.Run(stop, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "state")
			rec := &recordingFS{}
			s, err := open(dir, rec, state.Version, nil)
			require.NoError(t, err)
			defer s.Close()
			rec.failOn, rec.failErr = stop, syscall.ENOSPC
			_, err = s.BeginReceipt(bg, statetest.Change("r1", "call-1", statetest.File("a", "one"), statetest.File("b", "two")))
			require.Error(t, err)
			assert.True(t, fault.HasCode(err, "unavailable"), "%v", err)
			assert.ErrorIs(t, err, syscall.ENOSPC)
			_, err = s.GetReceipt(bg, "r1")
			assert.True(t, fault.HasCode(err, state.CodeReceiptNotFound))
			assert.Empty(t, entries(t, filepath.Join(dir, "receipts")), "no journal, no receipt's directory")
			assert.Empty(t, entries(t, filepath.Join(dir, "tmp")))

			rec.failOn = ""
			statetest.Made(t, s, statetest.Change("r1", "call-1", statetest.File("a", "one")))
		})
	}
}

// The order of a begin, held to: each file's content written to tmp/,
// synced and renamed into place; the receipt's directories synced; its
// meta.json renamed into place, a copy and not synced; then the journal.
func TestABeginWritesItsContentBeforeItsRecord(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	rec := &recordingFS{}
	s, err := open(dir, rec, state.Version, nil)
	require.NoError(t, err)
	defer s.Close()
	rec.did = nil
	_, err = s.BeginReceipt(bg, statetest.Change("r1", "", statetest.File("a", "one"), statetest.New("n"), statetest.File("b", "two")))
	require.NoError(t, err)
	file := func(name string) []string {
		return []string{"create a file in tmp", "write it", "sync it", "close it", "rename it to " + name}
	}
	want := append(append(file("0"), file("2")...), "sync the directory before", "sync the directory r1", "sync the directory receipts")
	want = append(append(want, "create a file in tmp", "write it", "close it", "rename it to meta.json"), "sync the directory receipts")
	assert.Equal(t, want, rec.did, "the last is the journal's directory, as the journal is made")
	assert.Len(t, records(t, dir), 1)
	assert.Equal(t, []string{"0", "2"}, entries(t, filepath.Join(dir, "receipts", "r1", "before")), "an absent file has no content")
}

// Receipts past the retention are removed when the state is opened, oldest
// first, with their files; the journal is written anew without them.
func TestReceiptsPastTheRetentionAreRemovedAtOpen(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	s := mustOpen(t, dir)
	for _, id := range []string{"r1", "r2", "r3", "r4", "r5"} {
		statetest.Made(t, s, statetest.Change(id, "call-"+id, statetest.File("a", id)))
	}
	_, err := s.BeginReceipt(bg, statetest.Change("r0", "", statetest.File("a", "x")))
	require.NoError(t, err)
	require.NoError(t, s.Close())

	again, err := OpenKeeping(dir, state.Retention{Receipts: 3})
	require.NoError(t, err)
	defer again.Close()
	list, err := again.ListReceipts(bg)
	require.NoError(t, err)
	got := []string{}
	for _, r := range list {
		got = append(got, r.ID)
	}
	assert.Equal(t, []string{"r0", "r5", "r4"}, got, "the unfinished one stays")
	assert.Equal(t, []string{"journal", "r0", "r4", "r5"}, entries(t, filepath.Join(dir, "receipts")))
	assert.Len(t, records(t, dir), 3)
	_, found, _ := again.ReceiptByCall(bg, "call-r3")
	assert.False(t, found)

	// and by bytes
	require.NoError(t, again.Close())
	third, err := OpenKeeping(dir, state.Retention{Bytes: 3})
	require.NoError(t, err)
	defer third.Close()
	list, err = third.ListReceipts(bg)
	require.NoError(t, err)
	require.Len(t, list, 2)
	assert.Equal(t, []string{"r0", "r5"}, []string{list[0].ID, list[1].ID}, "r4 and r5 hold 4 bytes, past 3, and the unfinished r0's are not counted: the oldest goes")
}

// A receipt's meta.json is the journal's receipt; one that is missing or
// differs, as a stop between the journal and the copy leaves it, is written
// again at open.
func TestAReceiptsMetaIsWrittenAgainFromTheJournal(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	s := mustOpen(t, dir)
	made := statetest.Made(t, s, statetest.Change("r1", "call-1", statetest.File("a", "1")))
	_, err := s.BeginReceipt(bg, statetest.Change("r2", "", statetest.File("a", "2")))
	require.NoError(t, err)
	require.NoError(t, s.Close())
	meta := func(id string) state.Receipt {
		raw, err := os.ReadFile(filepath.Join(dir, "receipts", id, "meta.json"))
		require.NoError(t, err)
		var r state.Receipt
		require.NoError(t, json.Unmarshal(raw, &r))
		return r
	}
	assert.Equal(t, made, meta("r1"), "written after the commit")
	require.NoError(t, os.Remove(filepath.Join(dir, "receipts", "r2", "meta.json")))
	begun := made
	begun.State = state.Unfinished
	raw, _ := json.Marshal(begun)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "receipts", "r1", "meta.json"), raw, 0o600))

	again := mustOpen(t, dir)
	assert.Equal(t, made, meta("r1"), "the journal said committed")
	assert.Equal(t, "r2", meta("r2").ID)
	assert.Empty(t, again.Damaged())
}

// Content kept that is not what it was kept as, on the disk, is not handed
// out: the read ends in an error.
func TestContentThatChangedOnTheDiskIsNotHandedOut(t *testing.T) {
	for name, changed := range map[string]string{"other bytes": "4321", "shorter": "12", "longer": "123456"} {
		t.Run(name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "state")
			s := mustOpen(t, dir)
			statetest.Made(t, s, statetest.Change("r1", "", statetest.File("a", "1234")))
			require.NoError(t, os.WriteFile(filepath.Join(dir, "receipts", "r1", "before", "0"), []byte(changed), 0o600))
			rc, err := s.ReadBefore(bg, "r1", "a")
			require.NoError(t, err)
			defer rc.Close()
			_, err = io.ReadAll(rc)
			require.Error(t, err)
			assert.True(t, fault.HasCode(err, "internal"), "%v", err)
		})
	}
	dir := filepath.Join(t.TempDir(), "state")
	s := mustOpen(t, dir)
	statetest.Made(t, s, statetest.Change("r1", "", statetest.File("a", "1234")))
	require.NoError(t, os.Remove(filepath.Join(dir, "receipts", "r1", "before", "0")))
	_, err := s.ReadBefore(bg, "r1", "a")
	assert.True(t, fault.HasCode(err, "internal"), "gone from the disk: %v", err)
}

// The journal does not grow without bound: when it holds more records of
// receipts no longer kept than the retention keeps, it is written anew.
func TestTheJournalIsWrittenAnewWhenItHoldsMuchThatIsGone(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	s, err := OpenKeeping(dir, state.Retention{Receipts: 2})
	require.NoError(t, err)
	for i := range 30 {
		statetest.Made(t, s, statetest.Change("r"+strings.Repeat("x", i+1), "", statetest.File("a", "1")))
	}
	assert.LessOrEqual(t, len(records(t, dir)), 2+2+1, "the receipts kept, and at most the retention of records more")
	require.NoError(t, s.Close())
	again, err := OpenKeeping(dir, state.Retention{Receipts: 2})
	require.NoError(t, err)
	defer again.Close()
	list, err := again.ListReceipts(bg)
	require.NoError(t, err)
	require.Len(t, list, 2)
	assert.Equal(t, "r"+strings.Repeat("x", 30), list[0].ID)
	assert.Len(t, records(t, dir), 2, "written anew at open")
}

// A change past the bound for content that a stop cut short is put back
// from its receipt like any other: opened again, it is unfinished and all
// of its content reads back whole. Committed or resolved after, the content
// goes from the disk, and stays gone.
func TestAnUnfinishedChangePastTheBoundKeepsItsContentAcrossAStop(t *testing.T) {
	keep := state.Retention{Bytes: 1 << 20}
	large := strings.Repeat("0123456789abcdef", 1<<16)  // 1 MiB
	larger := strings.Repeat("fedcba9876543210", 1<<15) // 512 KiB
	for _, end := range []string{state.Committed, state.PutBack, state.Abandoned} {
		t.Run(end, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "state")
			s, err := OpenKeeping(dir, keep)
			require.NoError(t, err)
			c := statetest.Change("r1", "call-1", statetest.File("a.bin", large), statetest.File("b.bin", larger), statetest.New("c"))
			kept, err := s.BeginReceipt(bg, c)
			require.NoError(t, err)
			assert.False(t, kept, "1.5 MiB is past 1 MiB")
			require.NoError(t, s.Close()) // the machine stops before the commit

			again, err := OpenKeeping(dir, keep)
			require.NoError(t, err)
			unfinished, err := again.UnfinishedReceipts(bg)
			require.NoError(t, err)
			require.Len(t, unfinished, 1)
			assert.True(t, unfinished[0].Kept)
			assert.Equal(t, large, statetest.Before(t, again, "r1", "a.bin"), "every file's content, whole")
			assert.Equal(t, larger, statetest.Before(t, again, "r1", "b.bin"))

			if end == state.Committed {
				_, err = again.CommitReceipt(bg, "r1", statetest.Written(c))
			} else {
				err = again.ResolveReceipt(bg, "r1", end)
			}
			require.NoError(t, err)
			assert.NoDirExists(t, filepath.Join(dir, "receipts", "r1", "before"), "the content goes from the disk")
			require.NoError(t, again.Close())

			third, err := OpenKeeping(dir, keep)
			require.NoError(t, err)
			defer third.Close()
			r, err := third.GetReceipt(bg, "r1")
			require.NoError(t, err)
			assert.Equal(t, end, r.State)
			assert.False(t, r.Kept, "and stays gone")
			_, err = third.ReadBefore(bg, "r1", "a.bin")
			assert.True(t, fault.HasCode(err, state.CodeBeforeNotFound), "%v", err)
		})
	}
}

// A stop between the record that drops a receipt's content and the content's
// removal: open removes what is left.
func TestContentNoLongerKeptIsRemovedAtOpen(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	keep := state.Retention{Bytes: 2}
	s, err := OpenKeeping(dir, keep)
	require.NoError(t, err)
	c := statetest.Change("r1", "", statetest.File("a", "1234"))
	kept, err := s.BeginReceipt(bg, c)
	require.NoError(t, err)
	require.False(t, kept)
	_, err = s.CommitReceipt(bg, "r1", statetest.Written(c))
	require.NoError(t, err)
	require.NoError(t, s.Close())
	// the disk as the stop left it: the commit recorded, the content not yet removed
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "receipts", "r1", "before"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "receipts", "r1", "before", "0"), []byte("1234"), 0o600))

	again, err := OpenKeeping(dir, keep)
	require.NoError(t, err)
	defer again.Close()
	assert.NoDirExists(t, filepath.Join(dir, "receipts", "r1", "before"))
	r, err := again.GetReceipt(bg, "r1")
	require.NoError(t, err)
	assert.False(t, r.Kept)
	assert.Empty(t, again.Damaged())
}
