package state

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"regexp"
	"time"

	"github.com/loaapp/workspace/engine/fault"
)

// A receipt is the record of one change to the workspace's files (docs/
// design.md §5, docs/workspace-1.md §6.3): what each path was before, so
// that the change can be put back, and the id of the call that made it, so
// that the same call sent again is answered from it and nothing is done
// twice (§3.7).
//
// It is kept in two steps, so that a stop between them is found again.
// BeginReceipt records the intent, durably, before the caller writes a file:
// the paths, their versions, modes and content before. CommitReceipt records
// the outcome, durably, after: each path's version after, and where a moved
// file went. A receipt begun and never committed is unfinished; the state
// answers it with UnfinishedReceipts, with everything needed to put its
// files back, and the caller decides what to do and says what it did with
// ResolveReceipt. This package never touches the workspace's files.

// The states of a receipt.
const (
	// Unfinished: begun and not committed. Its files may be as they were,
	// as the change left them, or part way.
	Unfinished = "unfinished"
	// Committed: the change was made and its outcome recorded.
	Committed = "committed"
	// PutBack: it was unfinished, and the caller put its files back.
	PutBack = "put_back"
	// Abandoned: it was unfinished, and the caller could not put its files
	// back (they had moved on, or the content was not kept) and let it go.
	Abandoned = "abandoned"
)

// Absent is the version of a path that does not exist (docs/workspace-1.md
// §3.3): before a change that creates it, after one that deletes or moves
// it away.
const Absent = "absent"

// What is kept of receipts by default: the last 100, or 64 MiB of what was
// there before, whichever comes first (docs/workspace-1.md §6.3).
const (
	DefaultReceipts     = 100
	DefaultReceiptBytes = 64 << 20
)

// The codes of receipts.
const (
	// CodeReceiptNotFound: the workspace has no receipt of that id.
	CodeReceiptNotFound = "not_found.receipt"
	// CodeBeforeNotFound: the receipt keeps no content for that path: the
	// path is not one of the receipt's, it did not exist before the change,
	// or the content was not kept.
	CodeBeforeNotFound = "not_found.receipt_before"
	// CodeReceiptState: a receipt is committed or resolved when it is not
	// unfinished.
	CodeReceiptState = "conflict.receipt_state"
	// CodeReceiptCall: a receipt is begun with a call id another receipt
	// holds.
	CodeReceiptCall = "conflict.receipt_call"
)

// Retention is how much of receipts a state keeps. What is counted for
// Bytes is the content kept of what was there before, the sum of each kept
// file's size, in the receipts that are not unfinished; a receipt's
// metadata (its paths, versions, call id, times) is not counted. Receipts
// past either bound are removed oldest first, when a receipt is committed
// and when a state is opened.
//
// An unfinished receipt keeps all its content, whatever its size, for that
// content is what puts a change a stop cut short back. It is never removed,
// it counts toward Receipts, and its bytes are not counted toward Bytes. The
// bound for content is applied to a receipt's own content when it is
// committed or resolved: past the bound, its content is dropped then, and
// the receipt stays without it. Zero is the default.
type Retention struct {
	Receipts int
	Bytes    int64
}

// Normal is r with each zero replaced by its default.
func (r Retention) Normal() Retention {
	if r.Receipts <= 0 {
		r.Receipts = DefaultReceipts
	}
	if r.Bytes <= 0 {
		r.Bytes = DefaultReceiptBytes
	}
	return r
}

// Change is the intent of a change, as BeginReceipt records it.
type Change struct {
	// ID is the receipt's, the engine's own: r1, r2, and so on.
	ID string
	// Call is the id the caller gave the call, "" for none.
	Call string
	// Asked is a hash of what the call asked (its tool and its arguments),
	// "" where the caller keeps none: what tells the same call sent again
	// from another call sent with the same id (docs/workspace-1.md §3.7).
	// It is the caller's, opaque here; only the hash is kept, never the
	// arguments.
	Asked string
	At    time.Time
	// Files is each path the change will touch, once each: for a move,
	// both the path it leaves and the one it goes to.
	Files []Before
}

// Before is one path as it was before a change.
type Before struct {
	// Path is the path as the engine names it in the workspace.
	Path string
	// Version is the file's version, or Absent.
	Version string
	// Mode is the file's permission bits; nothing where it is absent.
	Mode fs.FileMode
	// Size is the length of Content.
	Size int64
	// Content is what the file held: Size bytes, read once, and only when
	// the receipt keeps content. Nil where the path is absent.
	Content io.Reader
	// Intended is the version the change means to leave the path at, or
	// Absent, where the caller knows it; "" where it does not. It lets an
	// unfinished receipt tell a file the change wrote from one something
	// else wrote.
	Intended string
}

// After is one path as a change left it, as CommitReceipt records it.
type After struct {
	Path string
	// Version is the file's version after, or Absent.
	Version string
	// MovedTo is where the file at Path went, when the change moved it.
	MovedTo string
}

// Receipt is a change as the state holds it.
type Receipt struct {
	ID   string `json:"id"`
	Call string `json:"call,omitempty"`
	// Asked is Change.Asked. A receipt written before receipts kept it has
	// none.
	Asked string    `json:"asked,omitempty"`
	At    time.Time `json:"at"`
	State string    `json:"state"`
	// Kept says the content before is kept. It is always true while the
	// receipt is unfinished. It is false once the receipt is committed or
	// resolved where the change's own content before was past the bound for
	// content (Retention.Bytes): the content was dropped then, and the change
	// cannot be put back from it.
	Kept  bool          `json:"kept"`
	Files []ReceiptFile `json:"files"`
}

// ReceiptFile is one path of a receipt.
type ReceiptFile struct {
	Path     string      `json:"path"`
	Before   string      `json:"before"`
	Mode     fs.FileMode `json:"mode,omitempty"`
	Size     int64       `json:"size,omitempty"`
	Intended string      `json:"intended,omitempty"`
	// After and MovedTo are empty until the receipt is committed.
	After   string `json:"after,omitempty"`
	MovedTo string `json:"moved_to,omitempty"`
}

// Bytes is the content before that r keeps: the sum of its files' sizes
// where it keeps content, nothing where it does not. It is what Retention
// counts of a receipt that is not unfinished.
func (r Receipt) Bytes() int64 {
	if !r.Kept {
		return 0
	}
	var n int64
	for _, f := range r.Files {
		if f.Before != Absent {
			n += f.Size
		}
	}
	return n
}

// Receipts is the part of a State that keeps receipts. Every method answers
// a fault as State's do, and the codes above.
type Receipts interface {
	// BeginReceipt records c, durably, before the caller writes a file,
	// with all of its content before, whatever its size: each file's
	// Content is read through once. It answers whether that content will
	// still be kept once the receipt is committed: false when c's own
	// content is past Retention.Bytes, and the change's result must say
	// that it cannot be put back afterwards. A call id another
	// receipt holds, unfinished or committed, is CodeReceiptCall. When it
	// fails nothing is recorded.
	BeginReceipt(ctx context.Context, c Change) (kept bool, err error)
	// CommitReceipt records the outcome of an unfinished receipt, durably,
	// and answers the receipt as committed. after names each of the
	// receipt's paths once. A receipt whose own content is past the bound
	// for content drops it now. Receipts past the bounds are then removed.
	// CodeReceiptNotFound; CodeReceiptState when it is not unfinished.
	CommitReceipt(ctx context.Context, id string, after []After) (Receipt, error)
	// ResolveReceipt says what the caller did with an unfinished receipt,
	// PutBack or Abandoned, so that it is not answered as unfinished again.
	// Its content stays until it is removed with the oldest, or is dropped
	// now where it is past the bound for content, as at a commit.
	// CodeReceiptNotFound; CodeReceiptState when it is not unfinished.
	ResolveReceipt(ctx context.Context, id, how string) error
	// GetReceipt is the receipt of that id; CodeReceiptNotFound.
	GetReceipt(ctx context.Context, id string) (Receipt, error)
	// ReceiptByCall is the committed receipt the call of that id made, and
	// whether there is one. An unfinished, put back or abandoned receipt
	// answers no call: its change was not made, or not known to be. A
	// receipt that was pruned (Retention) answers no call either: its id is
	// forgotten with it, and the same call sent after that is a new one
	// (docs/workspace-1.md §3.7, §6.3).
	ReceiptByCall(ctx context.Context, call string) (Receipt, bool, error)
	// ListReceipts is every receipt kept, newest first. It is bounded by
	// the retention, and is not paged. None is an empty list, never nil.
	ListReceipts(ctx context.Context) ([]Receipt, error)
	// UnfinishedReceipts is every unfinished receipt, oldest first. After a
	// state is opened these are the changes a stop cut short.
	UnfinishedReceipts(ctx context.Context) ([]Receipt, error)
	// Retention is what the state keeps of receipts, each bound as it was
	// handed in or its default (Retention.Normal): what a change's result
	// says of what is kept.
	Retention() Retention
	// ReadBefore is the content the path held before the receipt's change,
	// to be read through and closed. A read that does not match what was
	// kept ends in an error, never in a short or changed content.
	// CodeReceiptNotFound; CodeBeforeNotFound.
	ReadBefore(ctx context.Context, id, path string) (io.ReadCloser, error)
}

var receiptID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// CheckReceiptID refuses a receipt id that could not be a name on disk, or
// is the name of the receipts' journal. An id is the engine's own, so a bad
// one is the engine's defect.
func CheckReceiptID(id string) error {
	if !receiptID.MatchString(id) || id == "journal" {
		return fault.Internal(fmt.Sprintf("state: %q is not a receipt id", id), nil)
	}
	return nil
}

// Begun is c as BeginReceipt records it: unfinished, its time in UTC, its
// content kept. It refuses a change that is not
// whole: a bad id, no path, a path twice, a size that is not one, content
// for an absent path. A refusal is the engine's defect.
func Begun(c Change) (Receipt, error) {
	if err := CheckReceiptID(c.ID); err != nil {
		return Receipt{}, err
	}
	bad := func(format string, a ...any) (Receipt, error) {
		return Receipt{}, fault.Internal("state: receipt "+c.ID+": "+fmt.Sprintf(format, a...), nil)
	}
	if len(c.Files) == 0 {
		return bad("a change of no path")
	}
	r := Receipt{ID: c.ID, Call: c.Call, Asked: c.Asked, At: c.At.UTC(), State: Unfinished, Files: make([]ReceiptFile, 0, len(c.Files))}
	seen := map[string]bool{}
	for _, f := range c.Files {
		switch {
		case f.Path == "":
			return bad("a path that is empty")
		case seen[f.Path]:
			return bad("%s is named twice", f.Path)
		case f.Version == "":
			return bad("%s has no version before", f.Path)
		case f.Size < 0:
			return bad("%s has a size of %d", f.Path, f.Size)
		case f.Version == Absent && (f.Size != 0 || f.Content != nil):
			return bad("%s was absent and has content", f.Path)
		case f.Version != Absent && f.Content == nil:
			return bad("%s has no content before", f.Path)
		}
		seen[f.Path] = true
		rf := ReceiptFile{Path: f.Path, Before: f.Version, Size: f.Size, Intended: f.Intended}
		if f.Version != Absent {
			rf.Mode = f.Mode.Perm()
		}
		r.Files = append(r.Files, rf)
	}
	r.Kept = true
	return r, nil
}

// Within says r's own content before is within the bound for content of
// keep: whether it is kept once r is committed or resolved.
func Within(r Receipt, keep Retention) bool {
	var n int64
	for _, f := range r.Files {
		if f.Before != Absent {
			n += f.Size
		}
	}
	return n <= keep.Normal().Bytes
}

// Commit is r with the outcome after: every path of r named once, a
// version for each, and a move only to another of r's paths; its content
// no longer kept where it is past keep's bound. A refusal is the engine's
// defect; CodeReceiptState when r is not unfinished.
func Commit(r Receipt, after []After, keep Retention) (Receipt, error) {
	if r.State != Unfinished {
		return Receipt{}, NotUnfinished(r)
	}
	bad := func(format string, a ...any) (Receipt, error) {
		return Receipt{}, fault.Internal("state: receipt "+r.ID+": "+fmt.Sprintf(format, a...), nil)
	}
	at := map[string]int{}
	for i, f := range r.Files {
		at[f.Path] = i
	}
	out := r
	out.Files = append([]ReceiptFile(nil), r.Files...)
	named := map[string]bool{}
	for _, a := range after {
		i, ok := at[a.Path]
		switch {
		case !ok:
			return bad("%s is not one of its paths", a.Path)
		case named[a.Path]:
			return bad("%s is named twice", a.Path)
		case a.Version == "":
			return bad("%s has no version after", a.Path)
		case a.MovedTo != "":
			if _, ok := at[a.MovedTo]; !ok || a.MovedTo == a.Path {
				return bad("%s moved to %s, which is not another of its paths", a.Path, a.MovedTo)
			}
		}
		named[a.Path] = true
		out.Files[i].After, out.Files[i].MovedTo = a.Version, a.MovedTo
	}
	if len(named) != len(r.Files) {
		for _, f := range r.Files {
			if !named[f.Path] {
				return bad("%s has no outcome", f.Path)
			}
		}
	}
	out.State = Committed
	out.Kept = r.Kept && Within(r, keep)
	return out, nil
}

// Resolve is r put back or abandoned, as how says; its content no longer
// kept where it is past keep's bound.
func Resolve(r Receipt, how string, keep Retention) (Receipt, error) {
	if err := CheckResolve(r, how); err != nil {
		return Receipt{}, err
	}
	r = r.Copy()
	r.State = how
	r.Kept = r.Kept && Within(r, keep)
	return r, nil
}

// CheckResolve refuses how when it is not PutBack or Abandoned (the
// engine's defect), and r when it is not unfinished.
func CheckResolve(r Receipt, how string) error {
	if how != PutBack && how != Abandoned {
		return fault.Internal(fmt.Sprintf("state: %q is not how a receipt is resolved", how), nil)
	}
	if r.State != Unfinished {
		return NotUnfinished(r)
	}
	return nil
}

// Prune is the ids of the receipts to remove so that what is kept is
// within keep: the oldest first, never an unfinished one, whose bytes are
// not counted. held is every receipt, oldest first.
func Prune(held []Receipt, keep Retention) []string {
	keep = keep.Normal()
	n := len(held)
	var bytes int64
	for _, r := range held {
		if r.State != Unfinished {
			bytes += r.Bytes()
		}
	}
	var out []string
	for _, r := range held {
		if n <= keep.Receipts && bytes <= keep.Bytes {
			break
		}
		if r.State == Unfinished {
			continue
		}
		out = append(out, r.ID)
		n--
		bytes -= r.Bytes()
	}
	return out
}

// Copy is r with lists of its own.
func (r Receipt) Copy() Receipt {
	r.Files = append([]ReceiptFile(nil), r.Files...)
	return r
}

// ReceiptNotFound is the fault for a receipt the workspace does not have.
func ReceiptNotFound(id string) error {
	return fault.New(CodeReceiptNotFound, fmt.Sprintf("this workspace has no receipt %s", id))
}

// NotUnfinished is the fault for committing or resolving a receipt that is
// not unfinished.
func NotUnfinished(r Receipt) error {
	return fault.Conflict(CodeReceiptState, fmt.Sprintf("receipt %s is %s, not unfinished", r.ID, r.State))
}

// CallTaken is the fault for a receipt begun with a call id another holds.
func CallTaken(call, by string) error {
	return fault.Conflict(CodeReceiptCall, fmt.Sprintf("the call %s made receipt %s already", call, by))
}

// BeforeNotFound is the fault for content a receipt does not keep for a
// path, and why.
func BeforeNotFound(r Receipt, path string) error {
	why := "it is not one of its paths"
	for _, f := range r.Files {
		if f.Path != path {
			continue
		}
		switch {
		case f.Before == Absent:
			why = "it did not exist before the change"
		case !r.Kept:
			why = "the change's content before was past the bound for content, and was not kept once the receipt was " + r.State
		default:
			why = "it is not kept"
		}
	}
	return fault.New(CodeBeforeNotFound, fmt.Sprintf("receipt %s keeps no content before for %s: %s", r.ID, path, why))
}

// FileOf is the index of path among r's files, and whether r has content
// before for it.
func FileOf(r Receipt, path string) (int, bool) {
	for i, f := range r.Files {
		if f.Path == path {
			return i, r.Kept && f.Before != Absent
		}
	}
	return -1, false
}
