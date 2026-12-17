// Package files is the State as ordinary files in a directory the embedder
// places: outside the workspace's root, under a path confinement always
// covers (docs/engine-design.md §3).
//
//	version                    the format's number, one line
//	lock                       held, by the operating system's lock, while a State has the directory open
//	processes/<id>/meta.json   one process, replaced whole
//	processes/<id>/output      what it printed, appended as it prints
//	blobs/<ref>                what an operation kept, named by its digest
//	receipts/journal           the receipts' records, appended and synced (receipts.go)
//	receipts/<id>/meta.json    one receipt as the journal holds it, replaced whole
//	receipts/<id>/before/<n>   what its n-th file held before the change
//	damaged/                   records that could not be read, set aside at open
//	tmp/                       files on their way to a rename; emptied at open
//
// The durability rule, stated once: a record is written to a file in tmp/,
// synced, renamed over the record, and the record's directory synced. A
// record is therefore whole, as it was before a write or as it is after,
// whatever stops the machine and whenever. A process's output is appended
// and is not synced write by write. The receipts' journal is appended and
// synced record by record, and a record cut short by a stop is found by its
// length and checksum and dropped at open.
package files

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/loaapp/workspace/engine/fault"
	"github.com/loaapp/workspace/engine/state"
)

// State is one workspace's state in a directory.
type State struct {
	dir string
	sys filesystem

	// mu makes each process's read, change and write one at a time.
	mu     sync.Mutex
	lock   *os.File
	closed bool
	// damaged are the records Open could not read and set aside.
	damaged []string

	// the receipts (receipts.go)
	keep     state.Retention
	receipts []*held
	// reserved are the receipts being begun, by id, with their call ids:
	// their content is written without the lock held
	reserved map[string]string
	// records is how many records the journal holds; spoiled says an append
	// failed part way, and the journal is written anew before the next
	records int
	spoiled bool
}

// Open opens the state in dir, making the directory when it is not there.
//
// It takes the directory's lock or fails with state.CodeLocked, saying that
// another engine has it: the lock is the operating system's, on the file
// lock, held until Close or until this process ends however it ends, so
// there is never a lock left behind to take over. A filesystem that has no
// such lock is refused, state.CodeNoLock: the state is never run unlocked.
//
// It reads the directory's version. An older one is migrated forward, step
// by step, before anything else is read. A newer one is refused,
// state.CodeNewer: an engine never guesses at a format written after it.
//
// It then empties tmp/ (files a stop left on their way to a rename) and
// sets aside, under damaged/, any record it cannot read.
//
// Last it reads the receipts' journal: a record cut short at its end is set
// aside and said (Damaged), what a stop left of a receipt that was never
// recorded is removed, and receipts past the default retention are removed
// oldest first. A receipt begun and never committed is answered by
// UnfinishedReceipts.
func Open(dir string) (*State, error) {
	return OpenKeeping(dir, state.Retention{})
}

// OpenKeeping is Open with what is kept of receipts handed in.
func OpenKeeping(dir string, keep state.Retention) (*State, error) {
	return openKeeping(dir, osFS{}, state.Version, nil, keep)
}

// migration is one step of the format, from the version it is keyed by to
// the next. It is given the directory with the lock held.
type migration func(dir string) error

// open is Open with the filesystem, the current version and the migrations
// handed in, so that a test can stop a write half way and can open a
// directory of an older or a newer version than there has ever been.
func open(dir string, sys filesystem, current int, steps map[int]migration) (*State, error) {
	return openKeeping(dir, sys, current, steps, state.Retention{})
}

func openKeeping(dir string, sys filesystem, current int, steps map[int]migration, keep state.Retention) (*State, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, fault.Internal("state: the directory", err)
	}
	for _, d := range []string{abs, filepath.Join(abs, "processes"), filepath.Join(abs, "blobs"), filepath.Join(abs, "receipts"), filepath.Join(abs, "tmp"), filepath.Join(abs, "damaged")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return nil, fault.Unavailable("state: making "+d, err)
		}
	}
	lock, err := takeLock(abs)
	if err != nil {
		return nil, err
	}
	s := &State{dir: abs, sys: sys, lock: lock, keep: keep.Normal(), reserved: map[string]string{}}
	if err := s.migrate(current, steps); err != nil {
		s.release()
		return nil, err
	}
	if err := s.sweep(); err != nil {
		s.release()
		return nil, err
	}
	if err := s.recoverReceipts(); err != nil {
		s.release()
		return nil, err
	}
	return s, nil
}

// takeLock takes the operating system's lock on the directory's lock file,
// without waiting.
func takeLock(dir string) (*os.File, error) {
	path := filepath.Join(dir, "lock")
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, fault.Unavailable("state: opening the lock", err)
	}
	err = unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB)
	switch {
	case err == nil:
	case errors.Is(err, unix.EWOULDBLOCK):
		// who holds it is said for the reason only; it decides nothing
		held, _ := io.ReadAll(io.LimitReader(f, 256))
		f.Close()
		who := strings.TrimSpace(string(held))
		if who == "" {
			who = "another engine"
		}
		return nil, fault.Conflict(state.CodeLocked, fmt.Sprintf("this workspace's state is open already (%s): %s; one engine has a workspace at a time", who, dir)).WithRetryable(false)
	case errors.Is(err, unix.ENOTSUP), errors.Is(err, unix.ENOLCK), errors.Is(err, unix.ENOSYS), errors.Is(err, unix.EINVAL):
		f.Close()
		return nil, fault.New(state.CodeNoLock, fmt.Sprintf("the filesystem under %s has no lock to take (%v), and the state is never run unlocked: place the state directory on a local filesystem", dir, err)).WithRetryable(false)
	default:
		f.Close()
		return nil, fault.Unavailable("state: taking the lock", err)
	}
	// for a reader of a refusal: which process holds it. Never read to decide.
	_ = f.Truncate(0)
	_, _ = f.WriteAt([]byte("held by process "+strconv.Itoa(os.Getpid())+"\n"), 0)
	return f, nil
}

func (s *State) release() {
	if s.lock != nil {
		_ = unix.Flock(int(s.lock.Fd()), unix.LOCK_UN)
		_ = s.lock.Close()
		s.lock = nil
	}
}

// migrate brings the directory to the current version. A directory with no
// version file and nothing in it is new and is written as current.
func (s *State) migrate(current int, steps map[int]migration) error {
	path := filepath.Join(s.dir, "version")
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		entries, _ := os.ReadDir(filepath.Join(s.dir, "processes"))
		if len(entries) > 0 {
			return fault.Internal(fmt.Sprintf("state: %s holds processes and says no version; it is not a state this engine wrote", s.dir), nil)
		}
		return s.writeVersion(current)
	}
	if err != nil {
		return fault.Unavailable("state: reading the version", err)
	}
	have, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || have < 1 {
		return fault.Internal(fmt.Sprintf("state: the version file of %s holds %q, not a version", s.dir, strings.TrimSpace(string(raw))), nil)
	}
	if have > current {
		return fault.Conflict(state.CodeNewer, fmt.Sprintf("this workspace's state is version %d and this engine reads version %d: it was written by a newer engine, and an older one does not guess at it (%s)", have, current, s.dir)).WithRetryable(false)
	}
	for v := have; v < current; v++ {
		step, ok := steps[v]
		if !ok {
			return fault.Internal(fmt.Sprintf("state: no step from version %d to %d", v, v+1), nil)
		}
		if err := step(s.dir); err != nil {
			// the version says where the directory stands: the steps before
			// this one are recorded, this one is not
			return fault.Internal(fmt.Sprintf("state: the step from version %d to %d failed; the state stands at version %d", v, v+1, v), err)
		}
		if err := s.writeVersion(v + 1); err != nil {
			return err
		}
	}
	return nil
}

func (s *State) writeVersion(v int) error {
	return s.record(filepath.Join(s.dir, "version"), []byte(strconv.Itoa(v)+"\n"))
}

// sweep empties tmp/ and sets aside the records that cannot be read.
func (s *State) sweep() error {
	tmp := filepath.Join(s.dir, "tmp")
	entries, err := os.ReadDir(tmp)
	if err != nil {
		return fault.Unavailable("state: reading tmp", err)
	}
	for _, e := range entries {
		_ = os.RemoveAll(filepath.Join(tmp, e.Name()))
	}
	procs, err := os.ReadDir(filepath.Join(s.dir, "processes"))
	if err != nil {
		return fault.Unavailable("state: reading the processes", err)
	}
	for _, e := range procs {
		id := e.Name()
		if _, err := s.read(id); err == nil {
			continue
		}
		// never guessed at: what cannot be read is set aside whole, and said
		to := filepath.Join(s.dir, "damaged", id)
		for n := 1; ; n++ {
			if _, err := os.Lstat(to); errors.Is(err, fs.ErrNotExist) {
				break
			}
			to = filepath.Join(s.dir, "damaged", id+"."+strconv.Itoa(n))
		}
		if err := os.Rename(filepath.Join(s.dir, "processes", id), to); err != nil {
			return fault.Unavailable("state: setting a damaged record aside", err)
		}
		s.damaged = append(s.damaged, id)
	}
	return nil
}

// Damaged are the records Open could not read and set aside under
// damaged/: a process's id, or receipts/journal for the end of the
// receipts' journal, cut short by a stop. An embedder says so to whoever
// owns the workspace.
func (s *State) Damaged() []string { return append([]string(nil), s.damaged...) }

// record writes data as the file at path by the durability rule: a file in
// tmp/, synced, renamed over path, and path's directory synced.
func (s *State) record(path string, data []byte) error {
	tmp, err := s.sys.CreateTemp(filepath.Join(s.dir, "tmp"))
	if err != nil {
		return fault.Unavailable("state: a temporary file", err)
	}
	name := tmp.Name()
	fail := func(what string, err error) error {
		_ = tmp.Close()
		_ = s.sys.Remove(name)
		return fault.Unavailable("state: "+what, err)
	}
	if _, err := tmp.Write(data); err != nil {
		return fail("writing a record", err)
	}
	if err := tmp.Sync(); err != nil {
		return fail("syncing a record", err)
	}
	if err := tmp.Close(); err != nil {
		_ = s.sys.Remove(name)
		return fault.Unavailable("state: closing a record", err)
	}
	if err := s.sys.Rename(name, path); err != nil {
		_ = s.sys.Remove(name)
		return fault.Unavailable("state: putting a record in place", err)
	}
	if err := s.sys.SyncDir(filepath.Dir(path)); err != nil {
		return fault.Unavailable("state: syncing a record's directory", err)
	}
	return nil
}

func (s *State) metaPath(id string) string {
	return filepath.Join(s.dir, "processes", id, "meta.json")
}

func (s *State) outputPath(id string) string {
	return filepath.Join(s.dir, "processes", id, "output")
}

// read is the process of that id as its record holds it.
func (s *State) read(id string) (state.Process, error) {
	raw, err := os.ReadFile(s.metaPath(id))
	if err != nil {
		return state.Process{}, err
	}
	var p state.Process
	if err := json.Unmarshal(raw, &p); err != nil {
		return state.Process{}, err
	}
	if p.ID != id {
		return state.Process{}, fmt.Errorf("the record under %s is of process %q", id, p.ID)
	}
	return state.Normal(p), nil
}

func (s *State) write(p state.Process) error {
	raw, err := json.Marshal(p)
	if err != nil {
		return fault.Internal("state: encoding a process", err)
	}
	return s.record(s.metaPath(p.ID), raw)
}

// check is called with the lock held.
func (s *State) check(ctx context.Context, op string) error {
	if err := state.Done(ctx, op); err != nil {
		return err
	}
	if s.closed {
		return fault.Unavailable("state: "+op, errors.New("the state is closed"))
	}
	return nil
}

// CreateProcess implements state.State.
func (s *State) CreateProcess(ctx context.Context, p state.Process) (state.Process, bool, error) {
	if err := state.CheckID(p.ID); err != nil {
		return state.Process{}, false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.check(ctx, "create_process"); err != nil {
		return state.Process{}, false, err
	}
	have, err := s.read(p.ID)
	if err == nil {
		return have, false, nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return state.Process{}, false, fault.Unavailable("state: reading a process", err)
	}
	if err := os.MkdirAll(filepath.Dir(s.metaPath(p.ID)), 0o700); err != nil {
		return state.Process{}, false, fault.Unavailable("state: a process's directory", err)
	}
	p = state.Normal(p)
	if err := s.write(p); err != nil {
		return state.Process{}, false, err
	}
	return p, true, nil
}

// GetProcess implements state.State.
func (s *State) GetProcess(ctx context.Context, id string) (state.Process, error) {
	if state.CheckID(id) != nil {
		return state.Process{}, state.NotFound(id)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.check(ctx, "get_process"); err != nil {
		return state.Process{}, err
	}
	return s.get(id)
}

// get is called with the lock held.
func (s *State) get(id string) (state.Process, error) {
	p, err := s.read(id)
	if errors.Is(err, fs.ErrNotExist) {
		return state.Process{}, state.NotFound(id)
	}
	if err != nil {
		return state.Process{}, fault.Unavailable("state: reading a process", err)
	}
	return p, nil
}

// ListProcesses implements state.State.
func (s *State) ListProcesses(ctx context.Context) ([]state.Process, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.check(ctx, "list_processes"); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(filepath.Join(s.dir, "processes"))
	if err != nil {
		return nil, fault.Unavailable("state: reading the processes", err)
	}
	out := make([]state.Process, 0, len(entries))
	for _, e := range entries {
		p, err := s.read(e.Name())
		if errors.Is(err, fs.ErrNotExist) {
			continue // a directory made for a record that was never put in place
		}
		if err != nil {
			return nil, fault.Unavailable("state: reading a process", err)
		}
		out = append(out, p)
	}
	state.Sort(out)
	return out, nil
}

// SaveProcess implements state.State.
func (s *State) SaveProcess(ctx context.Context, p state.Process) error {
	if state.CheckID(p.ID) != nil {
		return state.NotFound(p.ID)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.check(ctx, "save_process"); err != nil {
		return err
	}
	have, err := s.get(p.ID)
	if err != nil {
		return err
	}
	if have.Ended() && !p.Ended() {
		return state.RunsAgain(p.ID, have.State)
	}
	return s.write(state.Normal(p))
}

// AppendOutput implements state.State.
func (s *State) AppendOutput(ctx context.Context, id string, b []byte) error {
	if state.CheckID(id) != nil {
		return state.NotFound(id)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.check(ctx, "append_output"); err != nil {
		return err
	}
	if _, err := s.get(id); err != nil {
		return err
	}
	f, err := os.OpenFile(s.outputPath(id), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return fault.Unavailable("state: opening a process's output", err)
	}
	defer f.Close()
	if _, err := f.Write(b); err != nil {
		return fault.Unavailable("state: appending to a process's output", err)
	}
	return nil
}

// ReadOutput implements state.State.
func (s *State) ReadOutput(ctx context.Context, id string, offset int64, limit int) ([]byte, int64, error) {
	if state.CheckID(id) != nil {
		return nil, 0, state.NotFound(id)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.check(ctx, "read_output"); err != nil {
		return nil, 0, err
	}
	if _, err := s.get(id); err != nil {
		return nil, 0, err
	}
	f, err := os.Open(s.outputPath(id))
	if errors.Is(err, fs.ErrNotExist) {
		return []byte{}, 0, nil // it has printed nothing
	}
	if err != nil {
		return nil, 0, fault.Unavailable("state: opening a process's output", err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, 0, fault.Unavailable("state: a process's output", err)
	}
	size := info.Size()
	if offset < 0 {
		offset = 0
	}
	if offset >= size || limit <= 0 {
		return []byte{}, size, nil
	}
	buf := make([]byte, min(int64(limit), size-offset))
	n, err := f.ReadAt(buf, offset)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, 0, fault.Unavailable("state: reading a process's output", err)
	}
	return buf[:n], size, nil
}

// PutBlob implements state.State.
func (s *State) PutBlob(ctx context.Context, data []byte) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.check(ctx, "put_blob"); err != nil {
		return "", err
	}
	ref := state.BlobRef(data)
	path := filepath.Join(s.dir, "blobs", ref)
	if _, err := os.Lstat(path); err == nil {
		return ref, nil // kept already: a blob is named by what it holds
	}
	if err := s.record(path, data); err != nil {
		return "", err
	}
	return ref, nil
}

// GetBlob implements state.State.
func (s *State) GetBlob(ctx context.Context, ref string) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.check(ctx, "get_blob"); err != nil {
		return nil, err
	}
	if !state.IsBlobRef(ref) {
		return nil, state.BlobNotFound(ref)
	}
	data, err := os.ReadFile(filepath.Join(s.dir, "blobs", ref))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, state.BlobNotFound(ref)
	}
	if err != nil {
		return nil, fault.Unavailable("state: reading a blob", err)
	}
	if state.BlobRef(data) != ref {
		// never guessed at: a blob that is not what its name says is not handed out
		return nil, fault.Internal(fmt.Sprintf("state: the blob under %s does not hold what its name says", ref), nil)
	}
	return data, nil
}

// Close implements state.State: the lock is given back, and another State
// may open the directory.
func (s *State) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	s.release()
	return nil
}

// filesystem is the part of the operating system a record's write goes
// through, so that a test can stop a write half way and see what is left.
type filesystem interface {
	CreateTemp(dir string) (tempFile, error)
	Rename(from, to string) error
	Remove(path string) error
	SyncDir(dir string) error
}

type tempFile interface {
	Name() string
	Write([]byte) (int, error)
	Sync() error
	Close() error
}

type osFS struct{}

func (osFS) CreateTemp(dir string) (tempFile, error) { return os.CreateTemp(dir, "record-*") }
func (osFS) Rename(from, to string) error            { return os.Rename(from, to) }
func (osFS) Remove(path string) error                { return os.Remove(path) }

func (osFS) SyncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	if err := d.Sync(); err != nil && !errors.Is(err, syscall.EINVAL) {
		// a filesystem that cannot sync a directory says EINVAL; the rename
		// stands as that filesystem keeps it
		return err
	}
	return nil
}

// PeekRunning says whether the state in dir records a process as running,
// without opening it: no lock is taken, nothing is written, and the
// directory may be one another process holds. Each record is whole or
// absent by the durability rule, so what is read was true at some moment.
// A directory that is not there, or holds no version yet, records nothing.
// An error says it cannot say, and why: the directory is of another version
// than this engine reads (it is migrated, or refused, by opening it), or a
// record cannot be read.
func PeekRunning(dir string) (bool, error) {
	raw, err := os.ReadFile(filepath.Join(dir, "version"))
	if errors.Is(err, fs.ErrNotExist) {
		entries, _ := os.ReadDir(filepath.Join(dir, "processes"))
		if len(entries) > 0 {
			return false, fmt.Errorf("%s holds processes and says no version", dir)
		}
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("reading the version of %s: %w", dir, err)
	}
	have, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || have != state.Version {
		return false, fmt.Errorf("the state in %s is version %s and this engine reads version %d", dir, strings.TrimSpace(string(raw)), state.Version)
	}
	entries, err := os.ReadDir(filepath.Join(dir, "processes"))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("reading the processes of %s: %w", dir, err)
	}
	for _, e := range entries {
		raw, err := os.ReadFile(filepath.Join(dir, "processes", e.Name(), "meta.json"))
		if errors.Is(err, fs.ErrNotExist) {
			continue // a directory made for a record that was never put in place
		}
		if err != nil {
			return false, fmt.Errorf("reading the process %s of %s: %w", e.Name(), dir, err)
		}
		var p state.Process
		if err := json.Unmarshal(raw, &p); err != nil {
			return false, fmt.Errorf("the record of process %s in %s does not read: %w", e.Name(), dir, err)
		}
		if !p.Ended() {
			return true, nil
		}
	}
	return false, nil
}
