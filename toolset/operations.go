package toolset

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/loaapp/workspace/contract"
	"github.com/loaapp/workspace/engine/fault"
	"github.com/loaapp/workspace/engine/files"
	"github.com/loaapp/workspace/tool"
)

// change (docs/workspace-1.md §6.3): the change set itself, for what write,
// edit and patch do not say well: a list of whole-file writes, deletes and
// moves, each held to a version, made as one change of the engine's
// (files.Tree.Change) with one receipt. A delete and a move always name a
// version; a write over a file that exists does, as write's does. It waits
// in the tools' queue as the other changing tools do, and its result is a
// patch's: each path with its kind and its versions, a move as two entries.
//
// The tools look first, for the refusals they can say well (a version that
// is not the file's, a version not named), each naming its operation; the
// engine holds every operation to what the tools were shown again, under
// its lock, before anything is written.

// changeOperation is one operation as a caller sends it. Content is nil
// where the caller sent none.
type changeOperation struct {
	Op         string  `json:"op"`
	Path       string  `json:"path"`
	To         string  `json:"to"`
	Content    *string `json:"content"`
	Version    string  `json:"version"`
	Executable *bool   `json:"executable"`
}

func (s *server) changeTool() tool.Tool {
	def := contract.Change()
	s.checkSaid(def)
	// no tool of the contract removes a directory (§6.3); a command can,
	// and the description names shell only where it is listed
	emptied := ""
	if s.lists(contract.ToolShell) {
		emptied = ": remove it with rmdir in shell"
	}
	def.Description = fmt.Sprintf("Changes files in one call that lands whole or not at all: whole-file writes, deletes and moves, each held to its version. "+
		"Use it where patch does not say a change well: a delete or a move by version, a set of whole files, a file's mode; for one place in one file use edit. "+
		"`operations` (at most %d, %d KiB of content in all): {op: write, path, content, version?, executable?}, {op: delete, path, version}, {op: move, path, to, version}; "+
		"a write over a file that exists gives `version` too. "+
		"Each path is named once, as a path or a `to`. Files only: a directory is refused; one a delete or a move empties stays%s. "+
		"Every operation is checked before anything is written: a refusal names the operation (`operations[i]`), and nothing is changed. "+
		"`files`, by path: `op` (A, M, D, R moved), versions `before` and `after` (`%s`: not there); a move is two entries, the path left with `moved_to`. ",
		contract.ChangeOperations, contract.ChangeBytes>>10, emptied, contract.Absent) + s.kept()
	return tool.Tool{Def: def, Handler: handle(s, def.Name, func(ctx context.Context, a struct {
		Operations []changeOperation `json:"operations"`
		Check      *checkArg         `json:"check"`
	}) (*patchResult, error) {
		if a.Check != nil && !s.checks {
			return nil, s.noCheck(def.Name)
		}
		if err := checkOperations(a.Operations); err != nil {
			return nil, err
		}
		asked, err := askedOf(ctx, def.Name, a)
		if err != nil {
			return nil, err
		}
		t, err := s.e.Files()
		if err != nil {
			return nil, err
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
		// a look before the change, for the refusals it can say well; the
		// engine holds each operation to what it was shown again, under its
		// lock
		chk, err := s.checkOf(ctx, def.Name, a.Check)
		if err != nil {
			return nil, err
		}
		defer chk.end()
		ops := make([]files.Operation, len(a.Operations))
		var paths []string
		for i, op := range a.Operations {
			for _, p := range []string{op.Path, op.To} {
				if _, rel, err := t.Resolve(p, true); p != "" && err == nil {
					paths = append(paths, rel)
				}
			}
			o := files.Operation{Op: op.Op, Path: op.Path, To: op.To, Executable: op.Executable}
			if op.Content != nil {
				o.Content = *op.Content
			}
			st, err := t.Stat(ctx, op.Path)
			if err != nil {
				// the engine's own words, named as the operation's
				return nil, files.OfOperation(i, o, err)
			}
			if ref := lookAt(i, op, st); ref != nil {
				return nil, ref
			}
			if st.Exists && !st.Dir {
				o.Shown = st.Hash
			}
			ops[i] = o
		}
		if s.looked != nil {
			s.looked(def.Name)
		}
		r, err := t.Change(ctx, files.ChangeArgs{Operations: ops, Call: changeCall(def.Name, tool.CallOf(ctx).ID), Asked: asked, Check: chk.files()})
		if rep := (*files.Repeated)(nil); errors.As(err, &rep) {
			// the same call, made by another way in since the look above
			return repeatedFiles(ctx, rep.Receipt), nil
		}
		if fault.HasCode(err, "conflict.stale_read") {
			// something outside the tools changed a file between the look and
			// the lock: said as the operation's version that is not the file's
			if i, ok := operationOf(err); ok {
				if now, serr := t.Stat(ctx, a.Operations[i].Path); serr == nil {
					current := contract.Absent
					if now.Exists {
						current = contract.VersionOfHash(now.Hash)
					}
					return nil, ofOperation(i, a.Operations[i], notAtVersion(def.Name, now.Path, a.Operations[i].Version, current))
				}
			}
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

// checkOperations refuses a list the schema lets through and the contract
// does not: past its bounds, an operation without what its kind needs, or
// with what its kind does not take. Nothing is looked at.
func checkOperations(ops []changeOperation) error {
	if len(ops) == 0 {
		return badArgument(contract.ToolChange, "operations", "operations is empty", "send at least one operation")
	}
	if len(ops) > contract.ChangeOperations {
		return badArgument(contract.ToolChange, "operations", fmt.Sprintf("operations holds %d, and one change holds at most %d", len(ops), contract.ChangeOperations),
			"send the operations as several changes, each of fewer")
	}
	size := 0
	for i, op := range ops {
		bad := func(field, reason, next string) error {
			ref := badArgument(contract.ToolChange, fmt.Sprintf("operations[%d].%s", i, field), fmt.Sprintf("operations[%d] (%s %s): %s", i, op.Op, op.Path, reason), next)
			ref.Now = "nothing was changed"
			return ref
		}
		switch op.Op {
		case contract.ChangeWrite:
			if op.Content == nil {
				return bad("content", "a write gives the file's whole content", "give `content`, the whole file")
			}
			if op.To != "" {
				return bad("to", "a write takes no `to`", "leave `to` out, or make the operation a move")
			}
			size += len(*op.Content)
		case contract.ChangeDelete, contract.ChangeMove:
			if op.Content != nil || op.Executable != nil {
				return bad("content", "a "+op.Op+" takes no `content` and no `executable`", "leave them out; to change the file's content too, delete it and write the new file under another path, or use write after the move")
			}
			if op.Op == contract.ChangeDelete && op.To != "" {
				return bad("to", "a delete takes no `to`", "leave `to` out, or make the operation a move")
			}
			if op.Op == contract.ChangeMove && op.To == "" {
				return bad("to", "a move gives `to`, the path the file moves to", "give `to`, a path where nothing is")
			}
		}
	}
	if size > contract.ChangeBytes {
		return tooLarge("operations", size, "send the writes as several changes, each with less content")
	}
	return nil
}

// lookAt holds one operation to what the look at its path found: a version
// that is not the file's, and a delete, a move or an overwrite that names
// none, are refused, naming the operation. nil lets it on to the engine,
// which says what else is wrong (a directory, nothing at the path).
func lookAt(i int, op changeOperation, st files.StatResult) *tool.Refusal {
	if !st.Exists || st.Dir {
		if st.Exists || op.Version == "" || op.Version == contract.Absent || op.Op != contract.ChangeWrite {
			return nil
		}
		return ofOperation(i, op, notAtVersion(contract.ToolChange, st.Path, op.Version, contract.Absent))
	}
	current := contract.VersionOfHash(st.Hash)
	switch {
	case op.Version == "":
		verb := map[string]string{contract.ChangeWrite: "overwritten", contract.ChangeDelete: "deleted", contract.ChangeMove: "moved"}[op.Op]
		return &tool.Refusal{Code: contract.CodeVersionRequired,
			Reason: fmt.Sprintf("operations[%d] (%s %s): %s exists, and a file is %s by change only when the operation gives the version it is at", i, op.Op, op.Path, st.Path, verb),
			Now:    "nothing was changed; " + st.Path + " is at version " + current,
			Next:   fmt.Sprintf("read %s to see what it holds, then send the change with version %s in operations[%d]", st.Path, current, i),
			Retry:  tool.RetryNo, Details: map[string]any{"field": fmt.Sprintf("operations[%d].version", i)}}
	case op.Version != current:
		return ofOperation(i, op, notAtVersion(contract.ToolChange, st.Path, op.Version, current))
	}
	return nil
}

// ofOperation is a refusal of one operation of a change: its reason begun
// with the operation, its field the operation's, and nothing changed said.
func ofOperation(i int, op changeOperation, ref *tool.Refusal) *tool.Refusal {
	ref.Reason = fmt.Sprintf("operations[%d] (%s %s): %s", i, op.Op, op.Path, ref.Reason)
	ref.Now = "nothing was changed; " + ref.Now
	if field, ok := ref.Details["field"].(string); ok {
		ref.Details["field"] = fmt.Sprintf("operations[%d].%s", i, field)
	}
	if ref.Code == contract.CodeVersion {
		ref.Next = fmt.Sprintf("read %s, then send the change with the version read returns in operations[%d]", op.Path, i)
		if strings.HasPrefix(ref.Now, "nothing was changed; nothing is at ") {
			ref.Next = fmt.Sprintf("send the change with no version in operations[%d] to create %s, or find the file you meant", i, op.Path)
		}
	}
	return ref
}

var operationField = regexp.MustCompile(`^operations\[(\d+)\]`)

// operationOf is the index of the operation an engine's refusal of a
// change names, from the field of its details.
func operationOf(err error) (int, bool) {
	e := fault.As(err)
	if e == nil {
		return 0, false
	}
	for _, d := range e.Details {
		if m := operationField.FindStringSubmatch(d.Field); m != nil {
			n, err := strconv.Atoi(m[1])
			return n, err == nil
		}
	}
	return 0, false
}
