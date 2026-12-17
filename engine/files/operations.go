package files

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"

	"github.com/loaapp/workspace/engine/fault"
)

// Change is the change set itself (docs/workspace-1.md §6.3, `change`): a
// list of whole-file writes, deletes and moves, verified every one before
// anything is written and made as one change, with one receipt. Each
// operation is held to the version it names under the change lock; a
// delete and a move always name one, and a write over a file that exists
// does, as a write's does. A path is named by one operation of the list, as
// its path or as a move's destination, and by no other: what each operation
// finds is then what the call was shown, whatever order they are made in.
// Files only: an operation on a directory is refused, and a directory a
// delete or a move empties stays where it is.

// The kinds of an operation of Change.
const (
	OpWrite  = opWrite
	OpDelete = opDelete
	OpMove   = opMove
)

// Operation is one operation of a Change. Shown is the hash this workspace
// was shown of the file at Path ("" none): required for a delete and a
// move, and for a write over a file that exists; a write that creates names
// none, or Absent. To is a move's destination. Content and Executable are a
// write's, as WriteArgs's.
type Operation struct {
	Op         string
	Path, To   string
	Content    string
	Shown      string
	Executable *bool
}

// ChangeArgs are Change's arguments: the operations, in order, and the
// call's id, what it asked and the check it carries, as a write's
// (WriteArgs).
type ChangeArgs struct {
	Operations  []Operation
	Call, Asked string
	Check       Check
}

// ChangeResult is what a change did: each file as a patch says it (A, M, D,
// or R for a move, its path the destination and From its source; a write
// that changes only a file's mode is M with the same hash before and
// after), in the order of the operations, and the change's receipt.
type ChangeResult struct {
	Files   []PatchFile
	Receipt Receipt
}

// Absent is the version of a path where nothing is, as a receipt and an
// Operation's Shown name it.
const Absent = absent

// Change verifies every operation under the change lock, then makes them
// all as one change, or none. A refusal of an operation names it: its index
// in the list and its path, in the reason and in the field of its details
// (operations[i].path), and says that nothing was changed.
func (t *Tree) Change(ctx context.Context, a ChangeArgs) (ChangeResult, error) {
	if err := ctx.Err(); err != nil {
		return ChangeResult{}, fault.Unavailable("the change was cancelled", err)
	}
	if len(a.Operations) == 0 {
		return ChangeResult{}, fault.Invalid("operations is empty: give at least one write, delete or move",
			fault.FieldDetail("operations", "required", "at least one operation"))
	}
	release, err := t.holdFor(ctx, a.Call, a.Asked)
	if err != nil {
		return ChangeResult{}, err
	}
	defer release()
	var (
		ops   []fileOp
		out   []PatchFile
		delta int64
	)
	named := map[string]string{} // a resolved path, folded where the disk folds, to the operation that names it
	name := func(i int, field, abs, rel string) error {
		k := abs
		if t.fold {
			k = strings.ToLower(k)
		}
		if first, ok := named[k]; ok {
			return fault.Invalid(fmt.Sprintf("%s is named by %s already, and a change names each path once; send one of them in a change of its own", rel, first),
				fault.FieldDetail(field, "named_twice", "a path no other operation names"))
		}
		named[k] = fmt.Sprintf("operations[%d]", i)
		return nil
	}
	for i, op := range a.Operations {
		fail := func(err error) (ChangeResult, error) { return ChangeResult{}, OfOperation(i, op, err) }
		if op.Path == "" {
			return fail(fault.Invalid("path is required: the file, relative to the workspace's root", fault.FieldDetail("path", "required", "a file path")))
		}
		abs, rel, err := t.Resolve(op.Path, true)
		if err != nil {
			return fail(err)
		}
		if err := name(i, "path", abs, rel); err != nil {
			return fail(err)
		}
		switch op.Op {
		case OpWrite:
			fo, f, d, err := t.planWrite(ctx, abs, rel, op)
			if err != nil {
				return fail(err)
			}
			ops, out, delta = append(ops, fo), append(out, f), delta+d
		case OpDelete:
			_, _, before, _, err := t.shownFile(ctx, op.Path, op.Shown, "delete")
			if err != nil {
				return fail(err)
			}
			h := Hash(before)
			ops = append(ops, fileOp{kind: opDelete, abs: abs, rel: rel, expect: h})
			out = append(out, PatchFile{Op: "D", Path: rel, Before: h})
		case OpMove:
			if op.To == "" {
				return fail(fault.Invalid("to is required: the path the file moves to, relative to the workspace's root", fault.FieldDetail("to", "required", "a file path")))
			}
			_, _, before, fi, err := t.shownFile(ctx, op.Path, op.Shown, "move")
			if err != nil {
				return fail(err)
			}
			to, toRel, err := t.Resolve(op.To, true)
			if err != nil {
				return fail(err)
			}
			if err := name(i, "to", to, toRel); err != nil {
				return fail(err)
			}
			if ti, err := os.Lstat(to); err == nil {
				if os.SameFile(fi, ti) {
					return fail(fault.Invalid(fmt.Sprintf("%s and %s are the same file; give the path it moves to", rel, toRel),
						fault.FieldDetail("to", "different", "a path other than the file's own")))
				}
				return fail(fault.New(CodeExists, fmt.Sprintf(
					"something is at %s already, and a move does not replace it; move %s to another path, or delete %s first, naming its version, in a change of its own", toRel, rel, toRel)).
					WithDetails(fault.FieldDetail("to", "exists", toRel)))
			} else if !errors.Is(err, fs.ErrNotExist) {
				return fail(fault.Unavailable(fmt.Sprintf("%s could not be looked at", toRel), err))
			}
			h := Hash(before)
			ops = append(ops, fileOp{kind: opMove, abs: abs, rel: rel, to: to, toRel: toRel, expect: h})
			out = append(out, PatchFile{Op: "R", Path: toRel, From: rel, Before: h, After: h})
		default:
			return fail(fault.Invalid(fmt.Sprintf("op is %q, and an operation is write, delete or move", op.Op), fault.FieldDetail("op", "enum", "write, delete or move")))
		}
	}
	if err := t.quota(ctx, delta); err != nil {
		return ChangeResult{}, err
	}
	rc, err := t.change(ctx, a.Call, a.Asked, ops, a.Check)
	if err != nil {
		return ChangeResult{}, metBy(err, a.Operations, ops)
	}
	return ChangeResult{Files: out, Receipt: rc}, nil
}

// planWrite verifies one write of a Change, as Write verifies a write: the
// content, the file it replaces and the version it names, its mode, the
// configured check. It answers the operation, the file as the result says
// it, and how many bytes the tree grows by.
func (t *Tree) planWrite(ctx context.Context, abs, rel string, op Operation) (fileOp, PatchFile, int64, error) {
	if line, text, ok := placeholder(op.Content); ok {
		return fileOp{}, PatchFile{}, 0, fault.New("req.invalid.placeholder", fmt.Sprintf(
			"the content's line %d (%q) stands for code left out; write the whole file, every line of it", line, strings.TrimSpace(text))).
			WithDetails(fault.FieldDetail("content", "placeholder", fmt.Sprintf("line %d", line)))
	}
	if strings.HasPrefix(op.Content, "gitdir:") {
		return fileOp{}, PatchFile{}, 0, protectedError(rel, "its content would make it a gitdir: pointer file (a link to a repository)")
	}
	before, fi, err := t.load(abs, rel)
	exists := err == nil
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fileOp{}, PatchFile{}, 0, err
	}
	if exists && fi.IsDir() {
		return fileOp{}, PatchFile{}, 0, fault.Invalid(fmt.Sprintf("%s is a directory, and a change writes, deletes and moves files; give the path of a file", rel),
			fault.FieldDetail("path", "directory", rel))
	}
	mode, expect, f := fs.FileMode(0o644), absent, PatchFile{Op: "A", Path: rel}
	if exists {
		f.Op, f.Before, expect = "M", Hash(before), Hash(before)
		if err := readFirst(rel, op.Shown, f.Before); err != nil {
			return fileOp{}, PatchFile{}, 0, err
		}
		mode = fi.Mode().Perm()
	} else if op.Shown != "" && op.Shown != absent {
		return fileOp{}, PatchFile{}, 0, fault.Conflict("conflict.stale_read", fmt.Sprintf(
			"nothing is at %s, and the operation names a version of a file there; name none to create it", rel)).WithRetryable(false)
	}
	if op.Executable != nil {
		mode = withExecutable(mode, *op.Executable)
	}
	after := []byte(op.Content)
	f.After = Hash(after)
	if _, err := t.check(ctx, abs, rel, after, Diff(rel, before, after)); err != nil {
		return fileOp{}, PatchFile{}, 0, err
	}
	return fileOp{kind: opWrite, abs: abs, rel: rel, content: after, mode: mode, expect: expect}, f, int64(len(after)) - int64(len(before)), nil
}

// metBy is a change's failure named as the operation's that met it, where
// that is a path something outside the file tools wrote or made after the
// operations were verified: the hold before the first write (holdAll) or a
// create or a move that found something in its way. The operations come in
// the order of ops, one each. Any other failure is as it is, and so is one
// that could not be put back, which names its paths itself.
func metBy(err error, list []Operation, ops []fileOp) error {
	if !fault.HasCode(err, "conflict.stale_read") && !fault.HasCode(err, CodeExists) || len(NotPutBack(err)) > 0 {
		return err
	}
	for _, d := range fault.As(err).Details {
		if d.Field != "path" || d.Message == "" {
			continue
		}
		for i, op := range ops {
			switch d.Message {
			case op.rel:
				return OfOperation(i, list[i], err)
			case op.toRel:
				e := *fault.As(err)
				e.Details = []fault.Detail{fault.FieldDetail("to", d.Code, d.Message)}
				return OfOperation(i, list[i], &e)
			}
		}
	}
	return err
}

// OfOperation is err as the refusal of the operation at i of a change: its
// reason begun with the operation and its path, and saying that nothing was
// changed, and each field it names named as the operation's.
func OfOperation(i int, op Operation, err error) error {
	var fe *fault.Error
	if !errors.As(err, &fe) {
		return err
	}
	c := *fe
	c.Reason = fmt.Sprintf("operations[%d] (%s %s): %s", i, op.Op, op.Path, strings.TrimSuffix(fe.Reason, "; nothing was changed"))
	if !strings.HasSuffix(c.Reason, "nothing was changed") {
		c.Reason += "; nothing was changed"
	}
	c.Details = nil
	named := false
	for _, d := range fe.Details {
		if d.Field != "" {
			d.Field = fmt.Sprintf("operations[%d].%s", i, d.Field)
			named = true
		}
		c.Details = append(c.Details, d)
	}
	if !named {
		c.Details = append(c.Details, fault.FieldDetail(fmt.Sprintf("operations[%d]", i), "operation", op.Path))
	}
	return &c
}
