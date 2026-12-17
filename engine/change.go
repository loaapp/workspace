package engine

import (
	"context"
	"io"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/loaapp/workspace/engine/fault"
	"github.com/loaapp/workspace/engine/files"
	"github.com/loaapp/workspace/engine/state"
)

// The change set's side in the engine (docs/design.md §5; engine/files,
// change.go): the change lock, one for the engine, which every change to
// the workspace's files takes without waiting, and the receipts, kept in
// the engine's state. A shell command does not take the lock: a command may
// write a file while a change is being made.

// holdChange takes the change lock without waiting and answers the function
// that gives it back, once however often it is called. When another change
// holds it, it answers files.Busy.
func (e *Engine) holdChange() (func(), error) {
	if !e.change.TryLock() {
		busy := files.Busy()
		if process, until, ok := e.CheckHolding(); ok {
			// what holds the lock, for a refusal that says how long it may
			busy = fault.As(busy).WithDetails(fault.Detail{Code: DetailCheckUntil, Message: process, Value: until.UTC().Format(time.RFC3339)})
		}
		return nil, busy
	}
	var once sync.Once
	return func() { once.Do(e.change.Unlock) }, nil
}

// withChange takes the change lock, runs fn with a work tree whose changes
// are made under the lock already held, and gives the lock back: for a step
// that holds the lock across more than one change, or across a command
// that runs between a change and its end. When another change holds the
// lock, fn does not run and the answer is files.Busy.
func (e *Engine) withChange(fn func(t *files.Tree) error) error {
	release, err := e.holdChange()
	if err != nil {
		return err
	}
	defer release()
	t, err := e.treeWith(journal{e: e, held: true})
	if err != nil {
		return err
	}
	return fn(t)
}

// Receipts is what the engine keeps of its changes' receipts: its state's
// retention. Every engine keeps a receipt of each change it makes.
func (e *Engine) Receipts() state.Retention { return e.d.State.Retention() }

// MadeBy is the committed receipt of the change the call of that id made,
// while it is kept, and whether there is one: for a caller that answers a
// call sent again before it looks at the files (docs/workspace-1.md §3.7).
// It is read without the change lock; a change made under the same id
// since is answered files.Repeated by the change itself.
func (e *Engine) MadeBy(ctx context.Context, call string) (state.Receipt, bool, error) {
	if call == "" {
		return state.Receipt{}, false, nil
	}
	return e.d.State.ReceiptByCall(ctx, call)
}

// journal is the engine's files.Journal: its change lock and its state's
// receipts. held says the lock is taken already, by withChange.
type journal struct {
	e    *Engine
	held bool
}

func (j journal) Hold() (func(), error) {
	if j.held {
		return func() {}, nil
	}
	return j.e.holdChange()
}

func (j journal) Made(ctx context.Context, call string) (state.Receipt, bool, error) {
	return j.e.d.State.ReceiptByCall(ctx, call)
}

func (j journal) Begin(ctx context.Context, call, asked string, fs []state.Before) (string, bool, error) {
	id := "r" + strconv.FormatInt(j.e.receipts.Add(1), 10)
	kept, err := j.e.d.State.BeginReceipt(ctx, state.Change{ID: id, Call: call, Asked: asked, At: j.e.d.Clock.Now(), Files: fs})
	return id, kept, err
}

func (j journal) Commit(ctx context.Context, id string, after []state.After) error {
	_, err := j.e.d.State.CommitReceipt(ctx, id, after)
	return err
}

func (j journal) Resolve(ctx context.Context, id, how string) error {
	return j.e.d.State.ResolveReceipt(ctx, id, how)
}

// recoverChanges is the engine's start for its changes: the receipts' ids
// go on from the highest the state keeps, and each change a stop cut short
// (an unfinished receipt), oldest first, is put back or let go
// (files.Recover). It runs after the processes a stopped engine left are
// ended, so that none of them writes a file while the changes are put
// back. A path's content is never logged.
func (e *Engine) recoverChanges(ctx context.Context) error {
	all, err := e.d.State.ListReceipts(ctx)
	if err != nil {
		return err
	}
	var n int64
	for _, r := range all {
		if k, err := strconv.ParseInt(strings.TrimPrefix(r.ID, "r"), 10, 64); err == nil && k > n {
			n = k
		}
	}
	e.receipts.Store(n)
	cut, err := e.d.State.UnfinishedReceipts(ctx)
	if err != nil {
		return err
	}
	for _, r := range cut {
		got, err := files.Recover(ctx, e.root, r, func(path string) (io.ReadCloser, error) {
			return e.d.State.ReadBefore(ctx, r.ID, path)
		})
		if err != nil {
			e.d.Logger.WarnContext(ctx, "engine: a change a stop cut short could not be looked at; it is left for the next start", "receipt", r.ID, "error", err)
			continue
		}
		switch got.How {
		case state.PutBack:
			e.d.Logger.InfoContext(ctx, "engine: a change a stop cut short was put back", "receipt", r.ID, "put_back", got.PutBack)
		case state.Abandoned:
			e.d.Logger.WarnContext(ctx, "engine: a change a stop cut short was let go, and none of its files touched: something else wrote these paths since",
				"receipt", r.ID, "paths", got.Elsewhere)
		default:
			e.d.Logger.WarnContext(ctx, "engine: a change a stop cut short could not be put back whole; it is left for the next start",
				"receipt", r.ID, "not_put_back", got.Elsewhere, "put_back", got.PutBack)
			continue
		}
		if err := e.d.State.ResolveReceipt(ctx, r.ID, got.How); err != nil {
			return err
		}
	}
	return nil
}
