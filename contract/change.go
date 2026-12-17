package contract

import (
	"fmt"

	"github.com/loaapp/workspace/tool"
)

// The bounds of the changing tools (§6.3).
const (
	RegionContext = 4
	RegionLines   = 200
	// QueueCalls is how many calls of the changing tools may wait for the
	// change before them, and QueueSeconds the longest one waits: past
	// either the call is refused, unavailable.busy, and changes nothing.
	QueueCalls   = 64
	QueueSeconds = 30
	// ChangeOperations is the most operations one `change` carries, and
	// ChangeBytes the most content its writes carry in all.
	ChangeOperations = 100
	ChangeBytes      = TextBytes
)

// The kinds of an operation of a `change` (§6.3).
const (
	ChangeWrite  = "write"
	ChangeDelete = "delete"
	ChangeMove   = "move"
)

// The kinds of a file a `patch` changed (§6.3): added, modified, deleted,
// and moved (renamed), its content changed or not.
const (
	PatchAdded    = "A"
	PatchModified = "M"
	PatchDeleted  = "D"
	PatchMoved    = "R"
)

// The statuses of one edit of an `edit` (§6.3).
const (
	EditApplied   = "applied"
	EditNoMatch   = "no_match"
	EditAmbiguous = "ambiguous"
	EditOverlap   = "overlap"
)

// version is the argument a changing tool takes to be held to what the
// caller saw (§3.3).
func version(when string) map[string]any {
	return str("The file's version as you last saw it (from read, stat or a change's result); `" + Absent + "` for a path where nothing is. " + when)
}

// check is the argument every changing tool takes (§6.3). A server that
// keeps no change set refuses it and does not leave it out (§10a).
func check() map[string]any {
	return described("A command run once the change is made: exit non-zero and the change is put back and the call refused. "+
		"Taken only where `workspace` reports `checks` true; elsewhere it is refused and nothing is changed.", object(props{
		"command": str("The command, as shell takes it."),
		"timeout": integer("Seconds it may run.", 1),
	}, "command"))
}

// changed are the fields every change's result has: the files it changed
// with their versions before and after, and the receipt where the server
// keeps receipts (§6.3, §10a).
func changed(p props) props {
	p["files"] = array("Each file the call changed.", object(props{
		"path":   str("The file, relative to the root."),
		"before": str("Its version before the call; `" + Absent + "` when it did not exist."),
		"after":  str("Its version now; `" + Absent + "` when it no longer exists."),
	}, "path", "before", "after"))
	p["receipt"] = str("The id of the change's receipt. Present where `workspace` reports `receipts` true and the call changed a file's content; left out elsewhere.")
	p["before_kept"] = boolean("False when what the files held before was larger than the workspace keeps, so it was not kept. Present only then, and only with a receipt.")
	p["check"] = described("What the call's check came to: present where the call carried a check and it passed. Left out of the answer to a call sent again with its id, which is answered from its receipt and runs no check.", object(props{
		"process":      str("The check's process: process_output reads the whole of what it printed."),
		"exit":         integer("Its exit code, 0.", 0),
		"output_bytes": integer("How many bytes it printed.", 0),
		"cut":          boolean("True when the middle of the output was left out of `output`."),
		"next_offset":  integer("Where the part left out begins: read it with process_output from this offset.", 0),
		"snapshot":     str("The snapshot taken before the change and its check, where one was: restore_files with it undoes both."),
		"no_snapshot":  str("Why no snapshot was taken before the change and its check, where the workspace takes snapshots and none could be, and how far back restore_files can still put the files. The change was checked all the same."),
		"output":       str(fmt.Sprintf("What it printed, standard output and error together: at most %d bytes, as a head and a tail.", OutputBytes)),
	}, "process", "exit", "output_bytes", "cut", "output"))
	return p
}

// Write is the definition of `write` (§6.3).
func Write() tool.Def {
	return tool.Def{
		Name: ToolWrite,
		Input: object(props{
			"path":       str("The file, relative to the workspace's root."),
			"content":    str("The whole content of the file, every line of it."),
			"version":    version("Required to overwrite a file that exists."),
			"executable": boolean("True for a script or a program, false to take that away. Left out, a new file is not one that is run and an existing file stays as it is."),
			"check":      check(),
		}, "path", "content"),
		Output: object(changed(props{
			"path":       str("The file, relative to the root."),
			"version":    str("The file's version now."),
			"bytes":      integer("The file's size in bytes.", 0),
			"lines":      integer("How many lines it has.", 0),
			"executable": boolean("Whether the file may be run, as it is now."),
		}), "path", "version", "files", "bytes", "lines", "executable"),
		Hints: tool.Hints{Destructive: true, Idempotent: true},
	}
}

// Edit is the definition of `edit` (§6.3).
func Edit() tool.Def {
	one := object(props{
		"old":         str("The text to replace, exactly as the file holds it, without the `N: ` prefixes read shows. It must occur once, unless replace_all."),
		"new":         str("The text to put in its place. It differs from old."),
		"replace_all": boolean("Replace every occurrence of old. Default false."),
	}, "old", "new")
	edits := array("One is the common case.", one)
	edits["minItems"] = 1
	outcome := object(props{
		"status": enum("What became of the edit.", EditApplied, EditNoMatch, EditAmbiguous, EditOverlap),
		"line":   integer("The line of the first place it was applied.", 1),
		"reason": str("Why it was not applied, with what the file holds there."),
	}, "status")
	return tool.Def{
		Name: ToolEdit,
		Input: object(props{
			"path":    str("The file, relative to the workspace's root."),
			"edits":   edits,
			"version": version("Optional: when given, the edit is refused unless the file is at it."),
			"check":   check(),
		}, "path", "edits"),
		Output: object(changed(props{
			"path":    str("The file, relative to the root."),
			"version": str("The file's version now."),
			"edits":   array("Each edit's outcome, in the order given. Left out of the answer to a call sent again with its id, which is answered from its receipt.", outcome),
			"region":  str("The lines that changed, numbered as read numbers them, with the lines either side. Left out of the answer to a call sent again with its id, which is answered from its receipt."),
			"drifted": boolean("True when you named no version and something other than write, edit, patch and change changed the file since one of them last did (the edit was applied all the same); false when nothing did. Left out when the server does not know: you named a version, or it does not remember changing this path."),
		}), "path", "version", "files"),
		Hints: tool.Hints{Destructive: true},
	}
}

// Patch is the definition of `patch` (§6.3). It takes no version: a patch
// is located by its hunks, whose context lines are the evidence that the
// caller knows the file (§3.3).
func Patch() tool.Def {
	return tool.Def{
		Name: ToolPatch,
		Input: object(props{
			"patch": str("The patch, from `*** Begin Patch` to `*** End Patch`, in the grammar the description gives."),
			"check": check(),
		}, "patch"),
		Output: object(filesByKind("Each file the patch changed"), "files"),
		Hints:  tool.Hints{Destructive: true},
	}
}

// Change is the definition of `change` (§6.3): the change set itself, a
// list of whole-file writes, deletes and moves that lands whole. A delete
// and a move always name a version, and a write over a file that exists
// does (§3.3). Its result is a patch's: each path with its kind.
func Change() tool.Def {
	op := object(props{
		"op":         enum("What it does.", ChangeWrite, ChangeDelete, ChangeMove),
		"path":       str("The file, relative to the root."),
		"to":         str("A move's destination, where nothing is."),
		"content":    str("A write's whole content."),
		"version":    str("The file's version (from read, stat or a change's result): required for a delete, a move and a write over a file that exists."),
		"executable": boolean("A write's: whether the file may be run; left out, as write leaves it."),
	}, "op", "path")
	ops := array(fmt.Sprintf("At most %d, with %d KiB of content in all.", ChangeOperations, ChangeBytes>>10), op)
	ops["minItems"], ops["maxItems"] = 1, ChangeOperations
	return tool.Def{
		Name: ToolChange,
		Input: object(props{
			"operations": ops,
			"check":      check(),
		}, "operations"),
		Output: object(filesByKind("Each file the change changed"), "files"),
		Hints:  tool.Hints{Destructive: true},
	}
}

// filesByKind are the fields of a result that says each file with its
// kind, as patch's and change's do.
func filesByKind(each string) props {
	p := changed(props{})
	p["files"] = array(each+", sorted by path. A move is two entries: the path it left (`after` "+Absent+", `moved_to` naming where it went) and the path it went to (`before` "+Absent+").", object(props{
		"path":     str("The file, relative to the root."),
		"op":       enum("A added, M modified, D deleted, R moved (each of the two paths of a move).", PatchAdded, PatchModified, PatchDeleted, PatchMoved),
		"before":   str("Its version before the call; `" + Absent + "` when it did not exist."),
		"after":    str("Its version now; `" + Absent + "` when it no longer exists."),
		"moved_to": str("Where the file went, on the path a move left."),
	}, "path", "op", "before", "after"))
	return p
}
