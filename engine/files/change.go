package files

import (
	"context"
	"encoding/json"
	"io"

	"github.com/loaapp/workspace/engine/fault"
	"github.com/loaapp/workspace/engine/state"
)

// The change set as a Tree meets it (docs/design.md §5): every change a
// Tree makes (Write, SetExecutable, Edit, MultiEdit, Patch, Delete, Move) is
// made under the Journal its opener handed it, in one order:
//
//  1. the change lock is taken, without waiting: a change while another is
//     being made is refused at once (CodeBusy);
//  2. a call whose id made a change already is answered with that change's
//     receipt (Repeated), and nothing is done again;
//  3. the change is verified: each path resolved, read and held to its
//     version, the edit located, the check run;
//  4. its receipt is begun, durably, with what each path was before and
//     what the change means to leave it at;
//  5. it is applied (applyAll), and its receipt committed with each path's
//     version after; a failure puts back what it did and resolves the
//     receipt put back, or abandoned where the put-back failed too.
//
// A change may carry a check (Check, docs/workspace-1.md §6.3): a command
// the engine runs against the tree between the apply and the commit, with
// the lock held throughout. Its Ready is called once the change is
// verified and before the receipt is begun; its Run once every operation
// is applied. A check that fails puts the change back whole, whatever the
// check did to the change's own files (putBackAll), and the receipt is
// resolved put back; one that passes lets the receipt be committed.
//
// Verification is made under the lock, so that no two changes of the
// engine's can come between a change's verification and its apply. A shell
// command is not held by the lock: what is left between them is said on
// holdAll and renameNoReplace.
//
// A Tree opened without a Journal takes no lock and keeps no receipt: its
// changes are made as they always were, and their results carry no
// receipt.

// CodeBusy is a change refused because another holds the change lock: the
// same call, sent again, may be made.
const CodeBusy = "unavailable.busy"

// Busy is the refusal of a change while another is being made.
func Busy() error {
	return fault.New(CodeBusy, "another change to the workspace's files is being made, and one change is made at a time; nothing was changed").
		WithRetryable(true)
}

// Journal is what a Tree's changes are made under: the engine's change lock
// and its receipts. The engine is the one that has it; a Tree is handed it
// in Options.
type Journal interface {
	// Hold takes the change lock without waiting and answers the function
	// that gives it back. When another change holds it, it answers Busy.
	Hold() (release func(), err error)
	// Made is the committed receipt the call of that id made, if it made
	// one that is still kept.
	Made(ctx context.Context, call string) (state.Receipt, bool, error)
	// Begin records a change's intent, durably, before a file is written:
	// the call's id ("" for none), what it asked ("" for none) and each
	// path as it is before. It answers the receipt's id and whether what
	// was there before is kept once the receipt is committed.
	Begin(ctx context.Context, call, asked string, files []state.Before) (id string, kept bool, err error)
	// Commit records the change's outcome: each path's version after, and
	// where a moved file went.
	Commit(ctx context.Context, id string, after []state.After) error
	// Resolve says what became of a change that was not made: put back, or
	// abandoned (state.PutBack, state.Abandoned).
	Resolve(ctx context.Context, id, how string) error
}

// Check is a command run against the tree once a change is applied and
// before it is committed, under the change lock (the engine's Check is
// one). A Tree is handed it with a change's arguments.
type Check interface {
	// Ready is called under the change lock once the change is verified and
	// before its receipt is begun or a file is written: what must be done
	// before the change (the engine takes its snapshot of the tree as it is
	// here). An error refuses the change, and nothing is written.
	Ready(ctx context.Context) error
	// Run runs the check against the tree as the change left it, and
	// answers nil when it passed. Any error is the check's failure (it
	// exited non-zero, ran past its time, or could not start): the change
	// is put back whole and the error answered.
	Run(ctx context.Context) error
}

// Receipt is what a change's result says of its receipt: its id, and
// whether what was there before is kept once the change is made (a change
// whose content before is past the bound for content keeps none, and
// cannot be put back from it). Zero where the Tree keeps no receipt.
type Receipt struct {
	ID   string
	Kept bool
}

// Repeated answers a change whose call made a change already: the receipt
// of that change. Nothing was done again. It is met only by a caller that
// gives a call's id, which answers the call from the receipt.
type Repeated struct {
	Receipt state.Receipt
}

func (r *Repeated) Error() string {
	return "the call " + r.Receipt.Call + " made the change of receipt " + r.Receipt.ID + " already"
}

// An id names one call with its arguments (docs/workspace-1.md §3.7). A
// caller that gives a call's id gives with it a hash of what the call
// asked (Asked), which is kept on the receipt the change makes. The same
// id sent with the same hash is the call sent again, answered Repeated; the
// same id with another hash is another call, refused OtherCall, and nothing
// is done. A caller that gives no hash ("") is answered by the id alone, as
// a call was before receipts kept what it asked. A receipt that keeps no
// hash (one written before receipts kept it) cannot be told to be the same
// call as one that gives a hash: it is refused, OtherCall, which changes
// nothing, rather than answered with what may be another call's answer.

// CodeOtherCall is an id sent with arguments other than those of the call
// it named (the contract's req.invalid.params).
const CodeOtherCall = "req.invalid.params"

// OtherCall refuses a call whose id made a change for a call that asked
// something else: the receipt of that change. Nothing was done. It is a
// fault, CodeOtherCall, to a caller that reads only faults.
type OtherCall struct {
	Receipt state.Receipt
}

func (o *OtherCall) Error() string { return o.fault().Error() }

// Unwrap is the fault OtherCall is to a caller that reads only faults.
func (o *OtherCall) Unwrap() error { return o.fault() }

func (o *OtherCall) fault() *fault.Error {
	why := "this call's id was used for another call, with other arguments, which made the change of receipt " + o.Receipt.ID +
		": an id names one call with its arguments"
	if o.Receipt.Asked == "" {
		why = "this call's id was used for an earlier call, which made the change of receipt " + o.Receipt.ID +
			" before receipts kept what a call asked, so this call cannot be told to be that one"
	}
	return fault.New(CodeOtherCall, why+"; nothing was changed: send this call with an id of its own, or with none").
		WithDetails(fault.FieldDetail("call", "other_call", "an id of its own, or none"))
}

// SameCall says the call that asked asked made the change of r: the same
// hash, or no hash given (the id alone answers).
func SameCall(r state.Receipt, asked string) bool {
	return asked == "" || r.Asked == asked
}

// Asked is the hash of what a call asked: the tool's name and its
// arguments, decoded and encoded again, so that two spellings of the same
// arguments (their keys in another order, other white space) are the same
// call. args is what the caller decoded; it is encoded as encoding/json
// encodes it (a struct's fields in order, a map's keys sorted). Only the
// hash is kept.
func Asked(name string, args any) (string, error) {
	raw, err := json.Marshal(args)
	if err != nil {
		return "", fault.Internal("a call's arguments could not be encoded", err)
	}
	return Hash(append([]byte(name+"\x00"), raw...)), nil
}

// hold takes the change lock, when the Tree has a Journal.
func (t *Tree) hold() (func(), error) {
	if t.o.Journal == nil {
		return func() {}, nil
	}
	return t.o.Journal.Hold()
}

// holdFor is hold, then a call that made a change already answered with
// its receipt (Repeated), or refused where it asked something else
// (OtherCall). It is called first by every change, before it reads a file.
func (t *Tree) holdFor(ctx context.Context, call, asked string) (func(), error) {
	release, err := t.hold()
	if err != nil {
		return nil, err
	}
	if call == "" || t.o.Journal == nil {
		return release, nil
	}
	r, ok, err := t.o.Journal.Made(ctx, call)
	if err != nil {
		release()
		return nil, err
	}
	if ok {
		release()
		if !SameCall(r, asked) {
			return nil, &OtherCall{Receipt: r}
		}
		return nil, &Repeated{Receipt: r}
	}
	return release, nil
}

// change applies ops, verified, as one change under the lock the caller
// holds: its receipt begun, the operations applied, the check run where
// there is one, the receipt committed; on a failure, what was done put back
// and the receipt resolved.
func (t *Tree) change(ctx context.Context, call, asked string, ops []fileOp, check Check) (Receipt, error) {
	if check != nil {
		if err := check.Ready(ctx); err != nil {
			return Receipt{}, err
		}
	}
	if t.o.Verified != nil {
		paths := make([]string, 0, len(ops))
		for _, op := range ops {
			paths = append(paths, op.rel)
			if op.toRel != "" {
				paths = append(paths, op.toRel)
			}
		}
		t.o.Verified(paths)
	}
	c, err := holdAll(t.root, ops)
	if err != nil {
		return Receipt{}, err
	}
	j := t.o.Journal
	if j == nil {
		if err := c.apply(t.disk); err != nil {
			return Receipt{}, err
		}
		if check != nil {
			if err := check.Run(context.WithoutCancel(ctx)); err != nil {
				return Receipt{}, c.putBackAll(t.disk, err)
			}
		}
		return Receipt{}, nil
	}
	id, kept, err := j.Begin(ctx, call, asked, c.befores())
	if err != nil {
		return Receipt{}, err
	}
	// once begun, the change goes to its end whatever becomes of the call:
	// a caller that went away must not leave a change made and unrecorded,
	// nor a check cut short with the change still in the tree
	ctx = context.WithoutCancel(ctx)
	if err := c.apply(t.disk); err != nil {
		resolve(ctx, j, id, err)
		return Receipt{}, ofReceipt(err, id)
	}
	if check != nil {
		if err := check.Run(ctx); err != nil {
			err = c.putBackAll(t.disk, err)
			resolve(ctx, j, id, err)
			return Receipt{}, ofReceipt(err, id)
		}
	}
	if err := j.Commit(ctx, id, c.afters()); err != nil {
		// the change is made and could not be recorded: it is put back, so
		// that what the caller is told (it was not made) is true
		err = c.putBack(t.disk, err)
		resolve(ctx, j, id, err)
		return Receipt{}, ofReceipt(err, id)
	}
	return Receipt{ID: id, Kept: kept}, nil
}

// resolve says what became of a change that failed with err: put back, or
// abandoned where err names a path that could not be put back. Where the
// state cannot be told, the receipt stays unfinished, and the engine's next
// start finds it.
func resolve(ctx context.Context, j Journal, id string, err error) {
	how := state.PutBack
	if len(NotPutBack(err)) > 0 {
		how = state.Abandoned
	}
	_ = j.Resolve(ctx, id, how)
}

// ofReceipt is the failure of a change that could not be put back whole,
// named with its receipt, which keeps what each path was before: for a
// caller that offers a way to revert a receipt (a detail of code receipt).
// Any other
// failure is as it is.
func ofReceipt(err error, id string) error {
	if len(NotPutBack(err)) == 0 {
		return err
	}
	return fault.As(err).WithDetails(fault.Detail{Code: "receipt", Value: id})
}

// NotPutBack is the paths a failed change could not put back, as its error
// names them: each a path of the workspace, a directory's with a slash at
// its end. None when every path was put back.
func NotPutBack(err error) []string {
	e := fault.As(err)
	if e == nil {
		return nil
	}
	var out []string
	for _, d := range e.Details {
		if d.Code == "not_put_back" {
			out = append(out, d.Value)
		}
	}
	return out
}

// readAll reads r through and closes it.
func readAll(r io.ReadCloser) ([]byte, error) {
	defer r.Close()
	return io.ReadAll(r)
}
