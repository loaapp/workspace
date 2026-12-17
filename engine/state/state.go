// Package state is what one engine must find again after it stops: the state
// of one workspace (docs/engine-design.md §3, §8 step 1): the workspace's
// processes and what each printed, and the receipts of its changes
// (receipt.go).
//
// It has two implementations held to one contract (statetest): memory, which
// also models the failures a test needs, and files, which keeps the state as
// ordinary files in a directory the embedder places. It knows nothing of
// workspaces' rows, sessions or nodes: one State is one workspace's.
//
// The engine keeps its processes in it, and the receipts of its changes to
// the workspace's files (engine/change.go).
package state

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"time"

	"github.com/loaapp/workspace/engine/fault"
)

// Version is the format of the state this code reads and writes. A
// directory says the version it was written in; an older one is migrated
// forward when it is opened, and a newer one is refused.
const Version = 1

// The states of a process.
const (
	Running = "running"
	Exited  = "exited"
	Killed  = "killed"
	Lost    = "lost"
)

// The codes a State answers with.
const (
	// CodeProcessNotFound: the workspace has no process of that id.
	CodeProcessNotFound = "not_found.process"
	// CodeProcessState: an ended process is saved as running again.
	CodeProcessState = "conflict.process_state"
	// CodeBlobNotFound: nothing is kept under that reference.
	CodeBlobNotFound = "not_found.blob"
	// CodeLocked: another engine has this workspace's state open.
	CodeLocked = "conflict.state_locked"
	// CodeNewer: the state was written by a newer engine than this one.
	CodeNewer = "conflict.state_newer"
	// CodeNoLock: the filesystem the state is on has no lock to take.
	CodeNoLock = "unavailable.state_lock"
)

// Process is one process of the workspace: what it runs and where, its
// state and exit, the loopback ports it listens on, the patterns watched in
// its output, and the id of the caller's call that started it.
type Process struct {
	// ID is the workspace's own: p1, p2, and so on.
	ID      string `json:"id"`
	Command string `json:"command"`
	Cwd     string `json:"cwd,omitempty"`
	// PID is the process group's id (its leader's pid).
	PID   int    `json:"pid,omitempty"`
	State string `json:"state"`
	Exit  int    `json:"exit,omitempty"`
	Ports []int  `json:"ports,omitempty"`
	// Reason says why a killed or lost process ended.
	Reason string `json:"reason,omitempty"`
	// OutputLost is set when the state refused the process's output at its
	// end for good, so that the output is not stored: a reader says so, and
	// not that the process printed nothing. It is the engine's own words.
	OutputLost string `json:"output_lost,omitempty"`
	// Call is the id the caller gave the call that started the process, so
	// that the same call sent again finds the process it made and does not
	// make another (docs/workspace-1.md §3.7). Empty: the caller gave none.
	Call string `json:"call,omitempty"`
	// Snapshot is the snapshot of the tree taken before the process
	// started and SnapshotAfter the one taken when it ended, "" where none
	// was; NoSnapshot says why none was taken before it. SnapshotSeconds is
	// how long the one before took, taken or stopped.
	Snapshot        string    `json:"snapshot,omitempty"`
	SnapshotAfter   string    `json:"snapshot_after,omitempty"`
	NoSnapshot      string    `json:"no_snapshot,omitempty"`
	SnapshotSeconds float64   `json:"snapshot_seconds,omitempty"`
	Watches         []Watch   `json:"watches,omitempty"`
	StartedAt       time.Time `json:"started_at"`
	EndedAt         time.Time `json:"ended_at,omitzero"`
}

// Ended says the process is no longer running.
func (p Process) Ended() bool { return p.State != Running }

// Watch is a pattern watched in a process's output: its name, the pattern,
// and, once a line has matched, that line and where it begins.
type Watch struct {
	Name    string `json:"name"`
	Pattern string `json:"pattern"`
	Matched bool   `json:"matched,omitempty"`
	Line    string `json:"line,omitempty"`
	Offset  int64  `json:"offset,omitempty"`
}

// State is one workspace's state. It is safe for concurrent use. Every
// method answers a fault: unavailable (retryable) when the state could not
// be reached or the context is done, and the codes above.
type State interface {
	// CreateProcess stores p when the workspace has no process of its id,
	// and returns it as stored with created true; when it has one, that one
	// is returned unchanged, created false.
	CreateProcess(ctx context.Context, p Process) (stored Process, created bool, err error)
	// GetProcess is the process of that id; CodeProcessNotFound.
	GetProcess(ctx context.Context, id string) (Process, error)
	// ListProcesses is every process, by StartedAt then id. None is an empty
	// list, never nil.
	ListProcesses(ctx context.Context) ([]Process, error)
	// SaveProcess writes p over the process of its id: CodeProcessNotFound
	// when there is none; CodeProcessState when the one stored has ended and
	// p runs again.
	SaveProcess(ctx context.Context, p Process) error

	// AppendOutput adds what a process printed to its output. The output is
	// kept whole, in the order it was appended. It is not made durable write
	// by write: what a process printed just before the machine stopped may
	// be lost, and the process is lost with it.
	AppendOutput(ctx context.Context, id string, b []byte) error
	// ReadOutput is up to limit bytes of a process's output from offset, and
	// the output's whole size. Past the end it is empty.
	ReadOutput(ctx context.Context, id string, offset int64, limit int) (b []byte, size int64, err error)

	// PutBlob keeps data and answers the reference to read it back by. The
	// reference is the data's own (its digest), so the same data kept twice
	// is kept once. It is for what an operation produced that is too long to
	// answer inline: a diff, a foreground command's whole output.
	PutBlob(ctx context.Context, data []byte) (ref string, err error)
	// GetBlob is the data kept under ref; CodeBlobNotFound.
	GetBlob(ctx context.Context, ref string) ([]byte, error)

	// Receipts are the records of the workspace's changes (receipt.go).
	Receipts

	// Close lets the state go: nothing more is read or written through it,
	// and another State may open the same workspace's. Closing twice is
	// harmless.
	Close() error
}

var processID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// CheckID refuses a process id that could not be a name on disk. An id is
// the engine's own (p1, p2), never a caller's, so a bad one is the engine's
// defect and not a refusal a caller reads.
func CheckID(id string) error {
	if !processID.MatchString(id) || id == "." || id == ".." {
		return fault.Internal(fmt.Sprintf("state: %q is not a process id", id), nil)
	}
	return nil
}

// Normal is p as a State stores it: its times in UTC, its empty lists nil,
// its lists its own.
func Normal(p Process) Process {
	if !p.StartedAt.IsZero() {
		p.StartedAt = p.StartedAt.UTC()
	}
	if !p.EndedAt.IsZero() {
		p.EndedAt = p.EndedAt.UTC()
	}
	if len(p.Ports) == 0 {
		p.Ports = nil
	} else {
		p.Ports = append([]int(nil), p.Ports...)
	}
	if len(p.Watches) == 0 {
		p.Watches = nil
	} else {
		p.Watches = append([]Watch(nil), p.Watches...)
	}
	return p
}

// Sort orders processes by StartedAt, then id.
func Sort(ps []Process) {
	for i := 1; i < len(ps); i++ {
		for j := i; j > 0 && less(ps[j], ps[j-1]); j-- {
			ps[j], ps[j-1] = ps[j-1], ps[j]
		}
	}
}

func less(a, b Process) bool {
	if !a.StartedAt.Equal(b.StartedAt) {
		return a.StartedAt.Before(b.StartedAt)
	}
	return a.ID < b.ID
}

// Done answers unavailable when ctx is done: no State does work for a
// caller that has gone.
func Done(ctx context.Context, op string) error {
	if err := ctx.Err(); err != nil {
		return fault.Unavailable("state: "+op, err)
	}
	return nil
}

// NotFound is the fault for a process the workspace does not have.
func NotFound(id string) error {
	return fault.New(CodeProcessNotFound, fmt.Sprintf("this workspace has no process %s", id))
}

// BlobRef is the reference of data kept with PutBlob: the first 32
// hexadecimal characters of its SHA-256.
func BlobRef(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:16])
}

var blobRef = regexp.MustCompile(`^[0-9a-f]{32}$`)

// IsBlobRef says ref has the form of a reference.
func IsBlobRef(ref string) bool { return blobRef.MatchString(ref) }

// BlobNotFound is the fault for a reference nothing is kept under.
func BlobNotFound(ref string) error {
	return fault.New(CodeBlobNotFound, fmt.Sprintf("nothing is kept under %q", ref))
}

// RunsAgain is the fault for saving an ended process as running.
func RunsAgain(id, was string) error {
	return fault.Conflict(CodeProcessState, fmt.Sprintf("process %s is %s and does not run again", id, was))
}
