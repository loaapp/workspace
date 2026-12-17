// Package memory is the State in memory. It is held to the same contract as
// the files one (statetest), and it models the failures a test of the engine
// needs: an operation that fails, as a full disk or a store that cannot be
// reached does, leaving what was stored as it was.
package memory

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"sync"

	"github.com/loaapp/workspace/engine/fault"
	"github.com/loaapp/workspace/engine/state"
)

// The operations a test may make fail (Fail).
const (
	OpCreate = "create_process"
	OpGet    = "get_process"
	OpList   = "list_processes"
	OpSave   = "save_process"
	OpAppend = "append_output"
	OpRead   = "read_output"
	OpPut    = "put_blob"
	OpBlob   = "get_blob"

	OpBegin      = "begin_receipt"
	OpCommit     = "commit_receipt"
	OpResolve    = "resolve_receipt"
	OpReceipt    = "get_receipt"
	OpByCall     = "receipt_by_call"
	OpReceipts   = "list_receipts"
	OpUnfinished = "unfinished_receipts"
	OpBefore     = "read_before"
)

// State is one workspace's state in memory.
type State struct {
	mu     sync.Mutex
	procs  map[string]state.Process
	output map[string][]byte
	blobs  map[string][]byte
	fail   map[string]error
	closed bool

	keep state.Retention
	// receipts are oldest first; before holds each one's content before,
	// by the index of its file
	receipts []state.Receipt
	before   map[string][][]byte
}

// New returns an empty state that keeps receipts by the default retention.
func New() *State { return NewKeeping(state.Retention{}) }

// NewKeeping returns an empty state that keeps receipts by keep.
func NewKeeping(keep state.Retention) *State {
	return &State{procs: map[string]state.Process{}, output: map[string][]byte{}, blobs: map[string][]byte{}, fail: map[string]error{},
		keep: keep.Normal(), before: map[string][][]byte{}}
}

// Fail makes every call of op fail with err, as unavailable, until it is
// called again with nil. What was stored stays as it was: a write that
// failed wrote nothing.
func (s *State) Fail(op string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err == nil {
		delete(s.fail, op)
		return
	}
	s.fail[op] = err
}

// check is called with the lock held.
func (s *State) check(ctx context.Context, op string) error {
	if err := state.Done(ctx, op); err != nil {
		return err
	}
	if s.closed {
		return fault.Unavailable("state: "+op, errClosed)
	}
	if err := s.fail[op]; err != nil {
		return fault.Unavailable("state: "+op, err)
	}
	return nil
}

type closedError struct{}

func (closedError) Error() string { return "the state is closed" }

var errClosed = closedError{}

// CreateProcess implements state.State.
func (s *State) CreateProcess(ctx context.Context, p state.Process) (state.Process, bool, error) {
	if err := state.CheckID(p.ID); err != nil {
		return state.Process{}, false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.check(ctx, OpCreate); err != nil {
		return state.Process{}, false, err
	}
	if have, ok := s.procs[p.ID]; ok {
		return state.Normal(have), false, nil
	}
	p = state.Normal(p)
	s.procs[p.ID] = p
	return state.Normal(p), true, nil
}

// GetProcess implements state.State.
func (s *State) GetProcess(ctx context.Context, id string) (state.Process, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.check(ctx, OpGet); err != nil {
		return state.Process{}, err
	}
	p, ok := s.procs[id]
	if !ok {
		return state.Process{}, state.NotFound(id)
	}
	return state.Normal(p), nil
}

// ListProcesses implements state.State.
func (s *State) ListProcesses(ctx context.Context) ([]state.Process, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.check(ctx, OpList); err != nil {
		return nil, err
	}
	out := make([]state.Process, 0, len(s.procs))
	for _, p := range s.procs {
		out = append(out, state.Normal(p))
	}
	state.Sort(out)
	return out, nil
}

// SaveProcess implements state.State.
func (s *State) SaveProcess(ctx context.Context, p state.Process) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.check(ctx, OpSave); err != nil {
		return err
	}
	have, ok := s.procs[p.ID]
	if !ok {
		return state.NotFound(p.ID)
	}
	if have.Ended() && !p.Ended() {
		return state.RunsAgain(p.ID, have.State)
	}
	s.procs[p.ID] = state.Normal(p)
	return nil
}

// AppendOutput implements state.State.
func (s *State) AppendOutput(ctx context.Context, id string, b []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.check(ctx, OpAppend); err != nil {
		return err
	}
	if _, ok := s.procs[id]; !ok {
		return state.NotFound(id)
	}
	s.output[id] = append(s.output[id], b...)
	return nil
}

// ReadOutput implements state.State.
func (s *State) ReadOutput(ctx context.Context, id string, offset int64, limit int) ([]byte, int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.check(ctx, OpRead); err != nil {
		return nil, 0, err
	}
	if _, ok := s.procs[id]; !ok {
		return nil, 0, state.NotFound(id)
	}
	out := s.output[id]
	size := int64(len(out))
	if offset < 0 {
		offset = 0
	}
	if offset >= size || limit <= 0 {
		return []byte{}, size, nil
	}
	end := min(offset+int64(limit), size)
	return append([]byte{}, out[offset:end]...), size, nil
}

// PutBlob implements state.State.
func (s *State) PutBlob(ctx context.Context, data []byte) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.check(ctx, OpPut); err != nil {
		return "", err
	}
	ref := state.BlobRef(data)
	s.blobs[ref] = append([]byte{}, data...)
	return ref, nil
}

// GetBlob implements state.State.
func (s *State) GetBlob(ctx context.Context, ref string) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.check(ctx, OpBlob); err != nil {
		return nil, err
	}
	data, ok := s.blobs[ref]
	if !ok {
		return nil, state.BlobNotFound(ref)
	}
	return append([]byte{}, data...), nil
}

// Close implements state.State.
func (s *State) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	return nil
}

// receipt is the index of the receipt of that id, or -1. It is called with
// the lock held.
func (s *State) receipt(id string) int {
	for i, r := range s.receipts {
		if r.ID == id {
			return i
		}
	}
	return -1
}

// BeginReceipt implements state.State. The content kept is read into
// memory whole: this state is for tests, which keep little.
func (s *State) BeginReceipt(ctx context.Context, c state.Change) (bool, error) {
	r, err := state.Begun(c)
	if err != nil {
		return false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.check(ctx, OpBegin); err != nil {
		return false, err
	}
	if s.receipt(r.ID) >= 0 {
		return false, fault.Internal("state: a receipt "+r.ID+" is kept already", nil)
	}
	if r.Call != "" {
		for _, have := range s.receipts {
			if have.Call == r.Call && (have.State == state.Unfinished || have.State == state.Committed) {
				return false, state.CallTaken(r.Call, have.ID)
			}
		}
	}
	content := make([][]byte, len(c.Files))
	for i, f := range c.Files {
		if f.Version == state.Absent {
			continue
		}
		b, err := io.ReadAll(io.LimitReader(f.Content, f.Size+1))
		if err != nil {
			return false, fault.Unavailable("state: reading the content before of "+f.Path, err)
		}
		if int64(len(b)) != f.Size {
			return false, fault.Internal(fmt.Sprintf("state: receipt %s: %s was to be %d bytes and is %d", r.ID, f.Path, f.Size, len(b)), nil)
		}
		content[i] = b
	}
	s.receipts = append(s.receipts, r)
	s.before[r.ID] = content
	return state.Within(r, s.keep), nil
}

// CommitReceipt implements state.State.
func (s *State) CommitReceipt(ctx context.Context, id string, after []state.After) (state.Receipt, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.check(ctx, OpCommit); err != nil {
		return state.Receipt{}, err
	}
	i := s.receipt(id)
	if i < 0 {
		return state.Receipt{}, state.ReceiptNotFound(id)
	}
	r, err := state.Commit(s.receipts[i], after, s.keep)
	if err != nil {
		return state.Receipt{}, err
	}
	s.receipts[i] = r
	if !r.Kept {
		delete(s.before, id)
	}
	s.prune()
	return r.Copy(), nil
}

// prune removes the receipts past the retention. It is called with the
// lock held.
func (s *State) prune() {
	gone := map[string]bool{}
	for _, id := range state.Prune(s.receipts, s.keep) {
		gone[id] = true
		delete(s.before, id)
	}
	if len(gone) == 0 {
		return
	}
	kept := s.receipts[:0]
	for _, r := range s.receipts {
		if !gone[r.ID] {
			kept = append(kept, r)
		}
	}
	s.receipts = kept
}

// ResolveReceipt implements state.State.
func (s *State) ResolveReceipt(ctx context.Context, id, how string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.check(ctx, OpResolve); err != nil {
		return err
	}
	i := s.receipt(id)
	if i < 0 {
		return state.ReceiptNotFound(id)
	}
	r, err := state.Resolve(s.receipts[i], how, s.keep)
	if err != nil {
		return err
	}
	s.receipts[i] = r
	if !r.Kept {
		delete(s.before, id)
	}
	return nil
}

// GetReceipt implements state.State.
func (s *State) GetReceipt(ctx context.Context, id string) (state.Receipt, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.check(ctx, OpReceipt); err != nil {
		return state.Receipt{}, err
	}
	i := s.receipt(id)
	if i < 0 {
		return state.Receipt{}, state.ReceiptNotFound(id)
	}
	return s.receipts[i].Copy(), nil
}

// ReceiptByCall implements state.State.
func (s *State) ReceiptByCall(ctx context.Context, call string) (state.Receipt, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.check(ctx, OpByCall); err != nil {
		return state.Receipt{}, false, err
	}
	if call == "" {
		return state.Receipt{}, false, nil
	}
	for _, r := range s.receipts {
		if r.Call == call && r.State == state.Committed {
			return r.Copy(), true, nil
		}
	}
	return state.Receipt{}, false, nil
}

// ListReceipts implements state.State.
func (s *State) ListReceipts(ctx context.Context) ([]state.Receipt, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.check(ctx, OpReceipts); err != nil {
		return nil, err
	}
	out := make([]state.Receipt, 0, len(s.receipts))
	for i := len(s.receipts) - 1; i >= 0; i-- {
		out = append(out, s.receipts[i].Copy())
	}
	return out, nil
}

// UnfinishedReceipts implements state.State.
func (s *State) UnfinishedReceipts(ctx context.Context) ([]state.Receipt, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.check(ctx, OpUnfinished); err != nil {
		return nil, err
	}
	out := []state.Receipt{}
	for _, r := range s.receipts {
		if r.State == state.Unfinished {
			out = append(out, r.Copy())
		}
	}
	return out, nil
}

// ReadBefore implements state.State.
func (s *State) ReadBefore(ctx context.Context, id, path string) (io.ReadCloser, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.check(ctx, OpBefore); err != nil {
		return nil, err
	}
	i := s.receipt(id)
	if i < 0 {
		return nil, state.ReceiptNotFound(id)
	}
	r := s.receipts[i]
	n, ok := state.FileOf(r, path)
	if !ok {
		return nil, state.BeforeNotFound(r, path)
	}
	return io.NopCloser(bytes.NewReader(append([]byte{}, s.before[id][n]...))), nil
}

// Retention implements state.State.
func (s *State) Retention() state.Retention { return s.keep }
