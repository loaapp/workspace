package files

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"hash/crc32"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"

	"github.com/loaapp/workspace/engine/fault"
	"github.com/loaapp/workspace/engine/state"
)

// The receipts on disk.
//
// The journal is what is true of receipts: which there are, in the order
// they were begun, and what each holds. It is read whole at open, and the
// state answers from what it read. Each receipt's meta.json is a copy of it
// as the journal holds it, for a person reading the directory. It is
// renamed into place whole and is not synced: open writes it again where it
// is missing or differs, so a stop costs it nothing.
//
// A record of the journal is one line: its length and its CRC-32C, each as
// eight hexadecimal digits, then the record as JSON.
//
//	0000001f 1c2d3e4f {"kind":"prune","ids":["r1"]}
//
// The records are begin (a receipt as begun, with the digest of each file's
// content kept), commit (the receipt as committed), resolve (the receipt
// as put back or abandoned) and prune (receipts removed by the
// retention). When the journal holds many records of receipts no longer
// kept, it is written anew, by the durability rule, as one begin record per
// receipt kept.
//
// The order of a begin, so that a stop anywhere in it leaves either no
// receipt or a whole one: each file's content before is written to tmp/,
// synced and renamed into receipts/<id>/before/<n>; the receipt's
// directories are synced; its meta.json is written; and then the begin
// record is appended to the journal and synced. A stop before the record
// leaves files of a receipt the journal does not have, which open removes. A
// commit or a resolve appends its record, writes meta.json, and then, where
// the receipt's own content is past the bound and is no longer kept,
// removes receipts/<id>/before (open removes it where a stop came first); a
// prune appends its
// record and then removes the receipts' directories.

// held is one receipt as the state holds it: the receipt, and the digest of
// each file's content kept ("" where none is).
type held struct {
	r    state.Receipt
	sums []string
}

// Kinds of a journal record.
const (
	recBegin   = "begin"
	recCommit  = "commit"
	recResolve = "resolve"
	recPrune   = "prune"
)

type journalRecord struct {
	Kind    string         `json:"kind"`
	Receipt *state.Receipt `json:"receipt,omitempty"`
	Sums    []string       `json:"sums,omitempty"`
	ID      string         `json:"id,omitempty"`
	State   string         `json:"state,omitempty"`
	IDs     []string       `json:"ids,omitempty"`
}

var castagnoli = crc32.MakeTable(crc32.Castagnoli)

func encodeRecord(rec journalRecord) ([]byte, error) {
	raw, err := json.Marshal(rec)
	if err != nil {
		return nil, fault.Internal("state: encoding a journal record", err)
	}
	return fmt.Appendf(nil, "%08x %08x %s\n", len(raw), crc32.Checksum(raw, castagnoli), raw), nil
}

// header is the length of a record's line before its JSON.
const header = 18

// decodeRecord reads the record at the start of b and its length in b; ok
// is false where b does not start with a whole record whose checksum holds.
func decodeRecord(b []byte) (rec journalRecord, n int, ok bool) {
	if len(b) < header || b[8] != ' ' || b[17] != ' ' {
		return rec, 0, false
	}
	size, err1 := strconv.ParseUint(string(b[:8]), 16, 32)
	sum, err2 := strconv.ParseUint(string(b[9:17]), 16, 32)
	if err1 != nil || err2 != nil || uint64(len(b)-header) < size+1 {
		return rec, 0, false
	}
	raw := b[header : header+int(size)]
	if b[header+int(size)] != '\n' || crc32.Checksum(raw, castagnoli) != uint32(sum) {
		return rec, 0, false
	}
	if json.Unmarshal(raw, &rec) != nil {
		return rec, 0, false
	}
	return rec, header + int(size) + 1, true
}

func (s *State) receiptsDir() string         { return filepath.Join(s.dir, "receipts") }
func (s *State) journalPath() string         { return filepath.Join(s.receiptsDir(), "journal") }
func (s *State) receiptDir(id string) string { return filepath.Join(s.receiptsDir(), id) }

func (s *State) beforePath(id string, n int) string {
	return filepath.Join(s.receiptDir(id), "before", strconv.Itoa(n))
}

// find is the receipt of that id, or nil. It is called with the lock held.
func (s *State) find(id string) *held {
	for _, h := range s.receipts {
		if h.r.ID == id {
			return h
		}
	}
	return nil
}

// replay applies one record of the journal to what is held, and says
// whether it is one that could have been written. It is called at open.
func (s *State) replay(rec journalRecord) bool {
	switch rec.Kind {
	case recBegin:
		r := rec.Receipt
		if r == nil || state.CheckReceiptID(r.ID) != nil || s.find(r.ID) != nil || len(rec.Sums) != len(r.Files) {
			return false
		}
		switch r.State {
		case state.Unfinished, state.Committed, state.PutBack, state.Abandoned:
		default:
			return false
		}
		s.receipts = append(s.receipts, &held{r: r.Copy(), sums: rec.Sums})
	case recCommit:
		if rec.Receipt == nil {
			return false
		}
		h := s.find(rec.Receipt.ID)
		if h == nil || len(rec.Receipt.Files) != len(h.r.Files) {
			return false
		}
		h.r = rec.Receipt.Copy()
	case recResolve:
		if rec.Receipt == nil {
			return false
		}
		h := s.find(rec.Receipt.ID)
		if h == nil || len(rec.Receipt.Files) != len(h.r.Files) || state.CheckResolve(h.r, rec.Receipt.State) != nil {
			return false
		}
		h.r = rec.Receipt.Copy()
	case recPrune:
		s.drop(rec.IDs)
	default:
		return false
	}
	return true
}

// drop forgets the receipts of those ids. It is called with the lock held.
func (s *State) drop(ids []string) {
	gone := map[string]bool{}
	for _, id := range ids {
		gone[id] = true
	}
	kept := s.receipts[:0]
	for _, h := range s.receipts {
		if !gone[h.r.ID] {
			kept = append(kept, h)
		}
	}
	s.receipts = kept
}

// recoverReceipts reads the journal at open. A record that is cut short or
// does not hold its checksum ends the journal: it, and anything after it,
// is set aside under damaged/ and said, never guessed at. The files of a
// receipt the journal does not have are removed, each kept receipt's
// meta.json is written again where it is not what the journal holds, and
// receipts past the retention are removed oldest first.
func (s *State) recoverReceipts() error {
	raw, err := os.ReadFile(s.journalPath())
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fault.Unavailable("state: reading the receipts' journal", err)
	}
	off := 0
	for off < len(raw) {
		rec, n, ok := decodeRecord(raw[off:])
		if !ok || !s.replay(rec) {
			break
		}
		off += n
		s.records++
	}
	if off < len(raw) {
		to := filepath.Join(s.dir, "damaged", "receipts-journal")
		for n := 1; ; n++ {
			if _, err := os.Lstat(to); errors.Is(err, fs.ErrNotExist) {
				break
			}
			to = filepath.Join(s.dir, "damaged", "receipts-journal."+strconv.Itoa(n))
		}
		if err := os.WriteFile(to, raw[off:], 0o600); err != nil {
			return fault.Unavailable("state: setting the end of the receipts' journal aside", err)
		}
		s.damaged = append(s.damaged, "receipts/journal")
		s.spoiled = true // written anew below, without what was set aside
	}

	entries, err := os.ReadDir(s.receiptsDir())
	if err != nil {
		return fault.Unavailable("state: reading the receipts", err)
	}
	for _, e := range entries {
		if e.Name() == "journal" || s.find(e.Name()) != nil {
			continue
		}
		// begun and stopped before its record: never a receipt
		if err := os.RemoveAll(filepath.Join(s.receiptsDir(), e.Name())); err != nil {
			return fault.Unavailable("state: removing what a stop left of a receipt", err)
		}
	}
	for _, h := range s.receipts {
		if !h.r.Kept {
			// its content dropped at its commit or resolve, and a stop came
			// before it was removed
			if err := os.RemoveAll(filepath.Join(s.receiptDir(h.r.ID), "before")); err != nil {
				return fault.Unavailable("state: removing a receipt's content no longer kept", err)
			}
		}
		want, err := json.Marshal(h.r)
		if err != nil {
			return fault.Internal("state: encoding a receipt", err)
		}
		if have, err := os.ReadFile(s.metaOf(h.r.ID)); err == nil && bytes.Equal(have, want) {
			continue
		}
		if err := os.MkdirAll(s.receiptDir(h.r.ID), 0o700); err != nil {
			return fault.Unavailable("state: a receipt's directory", err)
		}
		if err := s.copyOf(s.metaOf(h.r.ID), want); err != nil {
			return err
		}
	}

	pruned := state.Prune(s.receiptList(), s.keep)
	s.drop(pruned)
	if s.spoiled || len(pruned) > 0 || s.records > len(s.receipts) {
		if err := s.compact(); err != nil {
			return err
		}
	}
	for _, id := range pruned {
		if err := os.RemoveAll(s.receiptDir(id)); err != nil {
			return fault.Unavailable("state: removing a receipt past the retention", err)
		}
	}
	return nil
}

func (s *State) metaOf(id string) string { return filepath.Join(s.receiptDir(id), "meta.json") }

// receiptList is every receipt held, oldest first. It is called with the
// lock held.
func (s *State) receiptList() []state.Receipt {
	out := make([]state.Receipt, len(s.receipts))
	for i, h := range s.receipts {
		out[i] = h.r
	}
	return out
}

// compact writes the journal anew, by the durability rule, as one begin
// record of each receipt held. It is called with the lock held.
func (s *State) compact() error {
	var buf bytes.Buffer
	for _, h := range s.receipts {
		r := h.r.Copy()
		line, err := encodeRecord(journalRecord{Kind: recBegin, Receipt: &r, Sums: h.sums})
		if err != nil {
			return err
		}
		buf.Write(line)
	}
	if err := s.record(s.journalPath(), buf.Bytes()); err != nil {
		return err
	}
	s.records, s.spoiled = len(s.receipts), false
	return nil
}

// appendRecord appends rec to the journal and syncs it. An append that
// fails part way is cut off again; where even that fails, the journal is
// written anew before the next append, so that no record follows a torn
// one. It is called with the lock held.
func (s *State) appendRecord(rec journalRecord) error {
	if s.spoiled {
		if err := s.compact(); err != nil {
			return err
		}
	}
	line, err := encodeRecord(rec)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(s.journalPath(), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return fault.Unavailable("state: opening the receipts' journal", err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return fault.Unavailable("state: the receipts' journal", err)
	}
	fail := func(what string, err error) error {
		if f.Truncate(info.Size()) != nil || f.Sync() != nil {
			s.spoiled = true
		}
		return fault.Unavailable("state: "+what, err)
	}
	if _, err := f.Write(line); err != nil {
		return fail("appending to the receipts' journal", err)
	}
	if err := f.Sync(); err != nil {
		s.spoiled = true // what is on the disk is not known
		return fault.Unavailable("state: syncing the receipts' journal", err)
	}
	if info.Size() == 0 {
		if err := s.sys.SyncDir(s.receiptsDir()); err != nil {
			s.spoiled = true
			return fault.Unavailable("state: syncing the receipts' directory", err)
		}
	}
	s.records++
	return nil
}

// writeMeta writes a receipt's meta.json after its record. The journal
// holds the receipt already, and open writes the copy again where this
// fails, so a failure here is not the call's.
func (s *State) writeMeta(r state.Receipt) {
	raw, err := json.Marshal(r)
	if err != nil {
		return
	}
	_ = s.copyOf(s.metaOf(r.ID), raw)
}

// copyOf writes data as the file at path through a file in tmp/ renamed
// over it, whole but not synced: for a copy of what the journal holds.
func (s *State) copyOf(path string, data []byte) error {
	tmp, err := s.sys.CreateTemp(filepath.Join(s.dir, "tmp"))
	if err != nil {
		return fault.Unavailable("state: a temporary file", err)
	}
	name := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = s.sys.Remove(name)
		return fault.Unavailable("state: writing a receipt's copy", err)
	}
	if err := tmp.Close(); err != nil {
		_ = s.sys.Remove(name)
		return fault.Unavailable("state: closing a receipt's copy", err)
	}
	if err := s.sys.Rename(name, path); err != nil {
		_ = s.sys.Remove(name)
		return fault.Unavailable("state: putting a receipt's copy in place", err)
	}
	return nil
}

// keepContent writes what r's files held before, from c, into its
// directory, each by the durability rule, and answers each one's digest.
func (s *State) keepContent(ctx context.Context, r state.Receipt, c state.Change) ([]string, error) {
	sums := make([]string, len(c.Files))
	dir := filepath.Join(s.receiptDir(r.ID), "before")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fault.Unavailable("state: a receipt's directory", err)
	}
	for i, f := range c.Files {
		if f.Version == state.Absent {
			continue
		}
		if err := state.Done(ctx, "begin_receipt"); err != nil {
			return nil, err
		}
		sum, err := s.recordFrom(s.beforePath(r.ID, i), f.Content, f.Size, r.ID, f.Path)
		if err != nil {
			return nil, err
		}
		sums[i] = sum
	}
	return sums, s.syncReceiptDirs(r.ID)
}

func (s *State) syncReceiptDirs(id string) error {
	for _, d := range []string{filepath.Join(s.receiptDir(id), "before"), s.receiptDir(id), s.receiptsDir()} {
		if err := s.sys.SyncDir(d); err != nil {
			return fault.Unavailable("state: syncing a receipt's directory", err)
		}
	}
	return nil
}

// recordFrom writes size bytes from r as the file at path, streamed through
// a file in tmp/, synced and renamed; the caller syncs path's directory. It
// answers the content's digest.
func (s *State) recordFrom(path string, r io.Reader, size int64, id, of string) (string, error) {
	tmp, err := s.sys.CreateTemp(filepath.Join(s.dir, "tmp"))
	if err != nil {
		return "", fault.Unavailable("state: a temporary file", err)
	}
	name := tmp.Name()
	fail := func(err error) (string, error) {
		_ = tmp.Close()
		_ = s.sys.Remove(name)
		return "", err
	}
	sum := sha256.New()
	n, err := io.Copy(io.MultiWriter(tmp, sum), io.LimitReader(r, size+1))
	if err != nil {
		return fail(fault.Unavailable("state: keeping the content before of "+of, err))
	}
	if n != size {
		return fail(fault.Internal(fmt.Sprintf("state: receipt %s: %s was to be %d bytes and is %d", id, of, size, n), nil))
	}
	if err := tmp.Sync(); err != nil {
		return fail(fault.Unavailable("state: syncing a receipt's content", err))
	}
	if err := tmp.Close(); err != nil {
		_ = s.sys.Remove(name)
		return "", fault.Unavailable("state: closing a receipt's content", err)
	}
	if err := s.sys.Rename(name, path); err != nil {
		_ = s.sys.Remove(name)
		return "", fault.Unavailable("state: putting a receipt's content in place", err)
	}
	return hex.EncodeToString(sum.Sum(nil)), nil
}

// BeginReceipt implements state.State. The content before is streamed to
// disk one file at a time, without the lock held, so that a large change
// does not hold up the rest of the state.
func (s *State) BeginReceipt(ctx context.Context, c state.Change) (bool, error) {
	r, err := state.Begun(c)
	if err != nil {
		return false, err
	}
	s.mu.Lock()
	if err := s.check(ctx, "begin_receipt"); err != nil {
		s.mu.Unlock()
		return false, err
	}
	if _, busy := s.reserved[r.ID]; busy || s.find(r.ID) != nil {
		s.mu.Unlock()
		return false, fault.Internal("state: a receipt "+r.ID+" is kept already", nil)
	}
	if err := s.callTaken(r.Call); err != nil {
		s.mu.Unlock()
		return false, err
	}
	s.reserved[r.ID] = r.Call
	s.mu.Unlock()

	sums, err := s.keepContent(ctx, r, c)
	if err == nil {
		raw, merr := json.Marshal(r)
		if merr != nil {
			err = fault.Internal("state: encoding a receipt", merr)
		} else {
			err = s.copyOf(s.metaOf(r.ID), raw)
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.reserved, r.ID)
	if err == nil {
		err = s.check(ctx, "begin_receipt")
	}
	if err == nil {
		rr := r.Copy()
		err = s.appendRecord(journalRecord{Kind: recBegin, Receipt: &rr, Sums: sums})
	}
	if err != nil {
		// nothing is recorded: what was written of it goes
		_ = os.RemoveAll(s.receiptDir(r.ID))
		return false, err
	}
	s.receipts = append(s.receipts, &held{r: r, sums: sums})
	return state.Within(r, s.keep), nil
}

// callTaken refuses a call id a receipt kept or being begun holds. It is
// called with the lock held.
func (s *State) callTaken(call string) error {
	if call == "" {
		return nil
	}
	for _, h := range s.receipts {
		if h.r.Call == call && (h.r.State == state.Unfinished || h.r.State == state.Committed) {
			return state.CallTaken(call, h.r.ID)
		}
	}
	for id, c := range s.reserved {
		if c == call {
			return state.CallTaken(call, id)
		}
	}
	return nil
}

// CommitReceipt implements state.State.
func (s *State) CommitReceipt(ctx context.Context, id string, after []state.After) (state.Receipt, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.check(ctx, "commit_receipt"); err != nil {
		return state.Receipt{}, err
	}
	h := s.find(id)
	if h == nil {
		return state.Receipt{}, state.ReceiptNotFound(id)
	}
	r, err := state.Commit(h.r, after, s.keep)
	if err != nil {
		return state.Receipt{}, err
	}
	rr := r.Copy()
	if err := s.appendRecord(journalRecord{Kind: recCommit, Receipt: &rr}); err != nil {
		return state.Receipt{}, err
	}
	h.r = r
	s.writeMeta(r)
	s.dropContent(r)
	s.prune()
	return r.Copy(), nil
}

// prune removes the receipts past the retention after a commit. The commit
// is recorded already, so a prune that fails is not the call's: the next
// commit, or the next open, prunes again. It is called with the lock held.
func (s *State) prune() {
	ids := state.Prune(s.receiptList(), s.keep)
	if len(ids) > 0 {
		if s.appendRecord(journalRecord{Kind: recPrune, IDs: ids}) != nil {
			return
		}
		s.drop(ids)
		for _, id := range ids {
			_ = os.RemoveAll(s.receiptDir(id))
		}
	}
	if s.records-len(s.receipts) > s.keep.Receipts {
		_ = s.compact()
	}
}

// ResolveReceipt implements state.State.
func (s *State) ResolveReceipt(ctx context.Context, id, how string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.check(ctx, "resolve_receipt"); err != nil {
		return err
	}
	h := s.find(id)
	if h == nil {
		return state.ReceiptNotFound(id)
	}
	r, err := state.Resolve(h.r, how, s.keep)
	if err != nil {
		return err
	}
	rr := r.Copy()
	if err := s.appendRecord(journalRecord{Kind: recResolve, Receipt: &rr}); err != nil {
		return err
	}
	h.r = r
	s.writeMeta(r)
	s.dropContent(r)
	return nil
}

// dropContent removes the content of a receipt that no longer keeps it,
// after the record that says so. A removal that fails is not the call's:
// open removes it.
func (s *State) dropContent(r state.Receipt) {
	if !r.Kept {
		_ = os.RemoveAll(filepath.Join(s.receiptDir(r.ID), "before"))
	}
}

// GetReceipt implements state.State.
func (s *State) GetReceipt(ctx context.Context, id string) (state.Receipt, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.check(ctx, "get_receipt"); err != nil {
		return state.Receipt{}, err
	}
	h := s.find(id)
	if h == nil {
		return state.Receipt{}, state.ReceiptNotFound(id)
	}
	return h.r.Copy(), nil
}

// ReceiptByCall implements state.State.
func (s *State) ReceiptByCall(ctx context.Context, call string) (state.Receipt, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.check(ctx, "receipt_by_call"); err != nil {
		return state.Receipt{}, false, err
	}
	if call == "" {
		return state.Receipt{}, false, nil
	}
	for _, h := range s.receipts {
		if h.r.Call == call && h.r.State == state.Committed {
			return h.r.Copy(), true, nil
		}
	}
	return state.Receipt{}, false, nil
}

// ListReceipts implements state.State.
func (s *State) ListReceipts(ctx context.Context) ([]state.Receipt, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.check(ctx, "list_receipts"); err != nil {
		return nil, err
	}
	out := make([]state.Receipt, 0, len(s.receipts))
	for i := len(s.receipts) - 1; i >= 0; i-- {
		out = append(out, s.receipts[i].r.Copy())
	}
	return out, nil
}

// UnfinishedReceipts implements state.State.
func (s *State) UnfinishedReceipts(ctx context.Context) ([]state.Receipt, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.check(ctx, "unfinished_receipts"); err != nil {
		return nil, err
	}
	out := []state.Receipt{}
	for _, h := range s.receipts {
		if h.r.State == state.Unfinished {
			out = append(out, h.r.Copy())
		}
	}
	return out, nil
}

// ReadBefore implements state.State. The content is read from its file as
// the caller reads; one that is not the length and digest it was kept with
// ends in an internal fault.
func (s *State) ReadBefore(ctx context.Context, id, path string) (io.ReadCloser, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.check(ctx, "read_before"); err != nil {
		return nil, err
	}
	h := s.find(id)
	if h == nil {
		return nil, state.ReceiptNotFound(id)
	}
	n, ok := state.FileOf(h.r, path)
	if !ok {
		return nil, state.BeforeNotFound(h.r, path)
	}
	f, err := os.Open(s.beforePath(id, n))
	if err != nil {
		return nil, fault.Internal(fmt.Sprintf("state: the content before of %s in receipt %s is not where it was kept", path, id), err)
	}
	return &checked{f: f, sum: sha256.New(), size: h.r.Files[n].Size, want: h.sums[n], what: fmt.Sprintf("%s in receipt %s", path, id)}, nil
}

// checked reads a file of content kept and holds it to its length and
// digest: what does not match ends in an error, never in a short or changed
// content.
type checked struct {
	f    *os.File
	sum  hash.Hash
	n    int64
	size int64
	want string
	what string
}

func (c *checked) Read(p []byte) (int, error) {
	n, err := c.f.Read(p)
	c.sum.Write(p[:n])
	c.n += int64(n)
	if c.n > c.size {
		return 0, fault.Internal("state: the content before of "+c.what+" is longer than was kept", nil)
	}
	if errors.Is(err, io.EOF) && (c.n != c.size || hex.EncodeToString(c.sum.Sum(nil)) != c.want) {
		// never guessed at: content that is not what was kept is not handed out
		return n, fault.Internal("state: the content before of "+c.what+" is not what was kept", nil)
	}
	return n, err
}

func (c *checked) Close() error { return c.f.Close() }

// Retention implements state.State.
func (s *State) Retention() state.Retention { return s.keep }
