package files

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"

	"github.com/loaapp/workspace/engine/fault"
)

// CodeExists is a create or a move onto a path where something is already
// (the contract's conflict.exists).
const CodeExists = "conflict.exists"

func existsError(rel, why string) error {
	return fault.New(CodeExists, why).WithDetails(fault.FieldDetail("path", "exists", rel))
}

// DeleteArgs are delete's arguments: the file, and Shown, the hash this
// workspace was shown of it, which is required. Call and Asked are the call's
// id and what it asked, as a write's (WriteArgs).
type DeleteArgs struct {
	Path, Shown string
	Call, Asked string
}

// MoveArgs are move's arguments: the file, the path it moves to, and Shown,
// the hash this workspace was shown of it, which is required. Call and
// Asked are the call's id and what it asked, as a write's (WriteArgs).
type MoveArgs struct {
	Path, To, Shown string
	Call, Asked     string
}

// Delete removes a file this workspace was shown in its current state,
// under the rules of a write. A directory is not deleted. The result is the
// file as a patch says a delete, D, its path, its hash before and the diff,
// and the change's receipt.
func (t *Tree) Delete(ctx context.Context, a DeleteArgs) (PatchResult, error) {
	if err := ctx.Err(); err != nil {
		return PatchResult{}, fault.Unavailable("the delete was cancelled", err)
	}
	release, err := t.holdFor(ctx, a.Call, a.Asked)
	if err != nil {
		return PatchResult{}, err
	}
	defer release()
	abs, rel, before, _, err := t.shownFile(ctx, a.Path, a.Shown, "delete")
	if err != nil {
		return PatchResult{}, err
	}
	rc, err := t.change(ctx, a.Call, a.Asked, []fileOp{{kind: opDelete, abs: abs, rel: rel, expect: Hash(before)}}, nil)
	if err != nil {
		return PatchResult{}, err
	}
	f := PatchFile{Op: "D", Path: rel, Before: Hash(before), Diff: Diff(rel, before, nil)}
	return PatchResult{Text: "D " + rel + "\n", Files: []PatchFile{f}, Receipt: rc}, nil
}

// Move moves a file this workspace was shown in its current state to a
// path where nothing is, under the rules of a write at both paths, making
// the destination's parents. The file keeps its content and its mode. A
// directory is not moved. The result is the file as a patch says a move:
// R, its new path, From its old one, and its hash before and after, which
// are the same; and the change's receipt.
func (t *Tree) Move(ctx context.Context, a MoveArgs) (PatchResult, error) {
	if err := ctx.Err(); err != nil {
		return PatchResult{}, fault.Unavailable("the move was cancelled", err)
	}
	if a.To == "" {
		return PatchResult{}, fault.Invalid("to is required: the path the file moves to, relative to the workspace's root",
			fault.FieldDetail("to", "required", "a file path"))
	}
	release, err := t.holdFor(ctx, a.Call, a.Asked)
	if err != nil {
		return PatchResult{}, err
	}
	defer release()
	abs, rel, before, fi, err := t.shownFile(ctx, a.Path, a.Shown, "move")
	if err != nil {
		return PatchResult{}, err
	}
	to, toRel, err := t.Resolve(a.To, true)
	if err != nil {
		return PatchResult{}, err
	}
	if ti, err := os.Lstat(to); err == nil {
		if os.SameFile(fi, ti) {
			return PatchResult{}, fault.Invalid(fmt.Sprintf("%s and %s are the same file; give the path it moves to", rel, toRel),
				fault.FieldDetail("to", "different", "a path other than the file's own"))
		}
		return PatchResult{}, existsError(toRel, fmt.Sprintf(
			"something is at %s already, and a move does not replace it; move %s to another path, or delete %s first, naming its version", toRel, rel, toRel))
	} else if !errors.Is(err, fs.ErrNotExist) {
		return PatchResult{}, fault.Unavailable(fmt.Sprintf("%s could not be looked at", toRel), err)
	}
	h := Hash(before)
	rc, err := t.change(ctx, a.Call, a.Asked, []fileOp{{kind: opMove, abs: abs, rel: rel, to: to, toRel: toRel, expect: h}}, nil)
	if err != nil {
		return PatchResult{}, err
	}
	f := PatchFile{Op: "R", Path: toRel, From: rel, Before: h, After: h}
	return PatchResult{Text: "R " + rel + " -> " + toRel + "\n", Files: []PatchFile{f}, Receipt: rc}, nil
}

// shownFile is the file a delete or a move names, resolved as a write
// resolves it, read, and held to the version the call names: its paths,
// its content and its stat.
func (t *Tree) shownFile(ctx context.Context, path, shown, does string) (abs, rel string, before []byte, fi os.FileInfo, err error) {
	if path == "" {
		return "", "", nil, nil, fault.Invalid(fmt.Sprintf("path is required: the file to %s, relative to the workspace's root", does),
			fault.FieldDetail("path", "required", "a file path"))
	}
	abs, rel, err = t.Resolve(path, true)
	if err != nil {
		return "", "", nil, nil, err
	}
	before, fi, err = t.load(abs, rel)
	if errors.Is(err, fs.ErrNotExist) {
		return "", "", nil, nil, t.missing(ctx, path, rel)
	}
	if err != nil {
		return "", "", nil, nil, err
	}
	if fi.IsDir() {
		return "", "", nil, nil, fault.Invalid(fmt.Sprintf("%s is a directory, and a directory is not deleted or moved by this operation; give the path of a file", rel),
			fault.FieldDetail("path", "directory", rel))
	}
	if err := versionFirst(rel, shown, Hash(before), does); err != nil {
		return "", "", nil, nil, err
	}
	return abs, rel, before, fi, nil
}
