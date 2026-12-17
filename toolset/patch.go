package toolset

import (
	"context"
	"errors"
	"fmt"
	"sort"

	"github.com/loaapp/workspace/contract"
	"github.com/loaapp/workspace/engine/fault"
	"github.com/loaapp/workspace/engine/files"
	"github.com/loaapp/workspace/engine/state"
	"github.com/loaapp/workspace/tool"
)

// patch (docs/workspace-1.md §6.3): a patch in the apply_patch format over
// several files, as one change of the engine's (files.Tree.Patch). It takes
// no version: a patch is located by its hunks, whose context lines are the
// evidence that the caller knows the file, as edit's old string is (§3.3).
// It waits in the tools' queue as write and edit do, and its result is the
// change's: each path with its versions before and after, and the receipt.
//
// A move is two paths of the receipt, the one it left and the one it went
// to, and the result says it the same way: two entries, the first with
// `moved_to`. So the first answer and the answer to the call sent again,
// which is said from the receipt, are the same.

type patchFile struct {
	Path    string `json:"path"`
	Op      string `json:"op"`
	Before  string `json:"before"`
	After   string `json:"after"`
	MovedTo string `json:"moved_to,omitempty"`
}

type patchResult struct {
	Files      []patchFile  `json:"files"`
	Receipt    string       `json:"receipt,omitempty"`
	BeforeKept *bool        `json:"before_kept,omitempty"`
	Check      *checkResult `json:"check,omitempty"`
}

func (s *server) patchTool() tool.Tool {
	def := contract.Patch()
	s.checkSaid(def)
	def.Description = fmt.Sprintf("Changes files in one call that lands whole or not at all: adds, updates, deletes, moves. "+
		"`*** Begin Patch`, then for each file `*** Add File: <path>` with every line `+`; `*** Delete File: <path>`; or `*** Update File: <path>`, optionally `*** Move to: <path>`, "+
		"then `@@` sections (`@@ <line>` names a line above the change) of ' ' context, '-' removed and '+' added lines, `*** End of File` after one that ends the file; then `*** End Patch`. "+
		"No line numbers and no version: a section is found by its context and removed lines, exactly, then ignoring trailing, then leading whitespace. "+
		"Name each file once; at most %d KiB. Nothing is written until every section is found: a section not found, an add of a file that exists, a delete of one that does not, "+
		"a move onto one, and a patch that looks applied already are refused. For one place in one file, edit is simpler. "+
		"`files`, by path: `op` (A, M, D, R moved), versions `before` and `after` (`%s`: not there); a move is two entries, the path left with `moved_to`. ",
		contract.TextBytes>>10, contract.Absent) + s.kept()
	return tool.Tool{Def: def, Handler: handle(s, def.Name, func(ctx context.Context, a struct {
		Patch string    `json:"patch"`
		Check *checkArg `json:"check"`
	}) (*patchResult, error) {
		if a.Check != nil && !s.checks {
			return nil, s.noCheck(def.Name)
		}
		asked, err := askedOf(ctx, def.Name, a)
		if err != nil {
			return nil, err
		}
		if len(a.Patch) > contract.TextBytes {
			return nil, tooLarge("patch", len(a.Patch), "send the change as several patches, each of fewer files")
		}
		// a patch that does not parse is refused before it waits, and before
		// a call sent again is looked up: it is not the same call
		hunks, err := files.ParsePatch(a.Patch)
		if err != nil {
			return nil, err
		}
		t, err := s.e.Files()
		if err != nil {
			return nil, err
		}
		var paths []string
		for _, h := range hunks {
			for _, p := range []string{h.Path, h.MoveTo} {
				if _, rel, err := t.Resolve(p, true); p != "" && err == nil {
					paths = append(paths, rel)
				}
			}
		}
		release, err := s.enqueue(ctx, def.Name)
		if err != nil {
			return nil, err
		}
		defer release()
		made, ok, err := s.repeatOf(ctx, def.Name, asked)
		if err != nil {
			return nil, err
		}
		if ok {
			return repeatedFiles(ctx, made), nil
		}
		chk, err := s.checkOf(ctx, def.Name, a.Check)
		if err != nil {
			return nil, err
		}
		defer chk.end()
		r, err := t.Patch(ctx, files.PatchArgs{Patch: a.Patch, Call: changeCall(def.Name, tool.CallOf(ctx).ID), Asked: asked, Check: chk.files()})
		if rep := (*files.Repeated)(nil); errors.As(err, &rep) {
			// the same call, made by another way in since the look above
			return repeatedFiles(ctx, rep.Receipt), nil
		}
		if fault.HasCode(err, "conflict.stale_read") {
			// something outside the tools wrote a file between the patch's
			// look at it and its write: the patch is not made against it
			return nil, &tool.Refusal{Code: contract.CodePatchVerification, Reason: oneLine(fault.As(err).Reason),
				Now: "nothing was changed", Next: "read the files the patch touches, then send a patch made against what they hold now", Retry: tool.RetryNo}
		}
		if err != nil {
			return nil, s.changeFailed(ctx, def.Name, chk, err, paths)
		}
		out := &patchResult{Files: patchFiles(r.Files), Receipt: r.Receipt.ID}
		if r.Receipt.ID != "" {
			out.BeforeKept = beforeKept(r.Receipt.Kept)
		}
		if out.Check, err = s.passed(ctx, chk); err != nil {
			return nil, err
		}
		for _, f := range out.Files {
			if f.After != contract.Absent {
				s.changes.leave(f.Path, f.After)
			}
		}
		return out, nil
	})}
}

// patchFiles are the files of a patch's result, said path by path and
// sorted by path: a move as the path it left and the path it went to.
func patchFiles(fs []files.PatchFile) []patchFile {
	out := []patchFile{}
	for _, f := range fs {
		before, after := contract.VersionOfHash(f.Before), contract.VersionOfHash(f.After)
		switch f.Op {
		case contract.PatchMoved:
			out = append(out, patchFile{Path: f.From, Op: f.Op, Before: before, After: contract.Absent, MovedTo: f.Path},
				patchFile{Path: f.Path, Op: f.Op, Before: contract.Absent, After: after})
		default:
			out = append(out, patchFile{Path: f.Path, Op: f.Op, Before: before, After: after})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

// receiptFiles are the files of a receipt said as a patch's result: each
// path's kind is what its versions and the receipt's moves say of it.
func receiptFiles(r state.Receipt) []patchFile {
	into := map[string]bool{}
	for _, f := range r.Files {
		if f.MovedTo != "" {
			into[f.MovedTo] = true
		}
	}
	out := []patchFile{}
	for _, f := range r.Files {
		pf := patchFile{Path: f.Path, Before: contract.VersionOfHash(f.Before), After: contract.VersionOfHash(f.After), MovedTo: f.MovedTo}
		switch {
		case f.MovedTo != "" || into[f.Path]:
			pf.Op = contract.PatchMoved
		case f.Before == state.Absent:
			pf.Op = contract.PatchAdded
		case f.After == state.Absent:
			pf.Op = contract.PatchDeleted
		default:
			pf.Op = contract.PatchModified
		}
		out = append(out, pf)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

// repeatedFiles answers a patch or a change sent again whose id made its
// change already (repeatOf): the first call's answer, from the change's
// receipt, marked a repeat. Nothing is done again, and no file is looked at.
func repeatedFiles(ctx context.Context, r state.Receipt) *patchResult {
	tool.CallOf(ctx).Repeat()
	return &patchResult{Files: receiptFiles(r), Receipt: r.ID, BeforeKept: beforeKept(r.Kept)}
}
