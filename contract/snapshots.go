package contract

import (
	"fmt"

	"github.com/loaapp/workspace/tool"
)

// The tools of §6.6.
const (
	ToolFileSnapshots = "file_snapshots"
	ToolRestoreFiles  = "restore_files"
)

// The bounds of snapshots (§6.4, §6.6).
const (
	ChangedFiles   = 50
	SnapshotsPage  = 20
	SnapshotsKept  = 50
	SnapshotGuard  = 2
	RestoredFiles  = 50
	StateRestored  = "restored"
	StateRemoved   = "removed"
	UnknownRunning = "unknown yet (the command is still running)"
)

// changedFiles are the facts of what a command changed, on the results
// that carry them (§6.4).
func changedFiles(p props) props {
	p["snapshot"] = str("The snapshot of the files taken before the command: pass it to restore_files to put them back as they were.")
	p["snapshot_after"] = str("The snapshot taken when the command ended.")
	p["snapshot_seconds"] = map[string]any{"type": "number", "minimum": 0, "description": "How long the snapshot before the command took, taken or given up."}
	p["no_snapshot"] = str("Why no snapshot was taken before the command, when none was: its file changes are then not known and cannot be put back. Beside a snapshot: the paths it holds nothing of, whose changes are not known and which restore_files cannot put back.")
	p["changed"] = map[string]any{"description": "How many files the command changed; or `" + ChangedUnknown + "` where this workspace cannot say; or `" + UnknownRunning + "`.",
		"anyOf": []any{map[string]any{"type": "integer", "minimum": 0}, map[string]any{"type": "string"}}}
	p["changed_files"] = array(fmt.Sprintf("Up to %d of the files it changed, so that you read again only those.", ChangedFiles), object(props{
		"path":    str("The file, relative to the root."),
		"state":   enum("What the command did to it.", "added", "modified", "deleted"),
		"version": str("The file's version now; `" + Absent + "` for one it deleted."),
	}, "path", "state", "version"))
	p["changed_hidden"] = integer("How many of the files it changed are ones the workspace's configuration hides from every tool: counted in `changed`, never named in `changed_files`. Left out when none.", 1)
	p["refused_hosts"] = array(fmt.Sprintf("Hosts outside this machine that were asked for while the command ran and refused by the workspace's proxy, at most %d. The command, or a program it started, did not reach them: "+
		"a download or an install that needed one did not happen, whatever the exit code says. The workspace's owner decides which hosts are reached; trying again does not help. "+
		"The proxy cannot tell which command asked: where other commands were running, a refusal may be another's, and `refused_note` says so.", RefusedHosts), object(props{
		"host": str("The host that was asked for."),
		"port": integer("The port.", 1),
		"why":  str("Which rule refused it: the host is not one this workspace reaches, or it resolves to an address no workspace reaches."),
	}, "host", "port", "why"))
	p["refused_note"] = str("Said with `refused_hosts` when other commands of the workspace were running: these hosts may have been asked for by one of them.")
	return p
}

// RefusedHosts is how many refused hosts a command's result carries, and
// RefusedCounted how many `workspace` reports.
const (
	RefusedHosts   = 10
	RefusedCounted = 20
)

// FileSnapshots is the definition of `file_snapshots` (§6.6).
func FileSnapshots() tool.Def {
	one := object(props{
		"snapshot":     str("The snapshot's id."),
		"taken":        str("When it was taken, RFC 3339."),
		"reason":       str("What it was taken for: the start, before a command, after one, before a restore."),
		"before":       str("The process it was taken before, when it was taken before a command."),
		"after":        str("The process it was taken after, when it was taken as one ended."),
		"repositories": array("The repositories it covers, as paths in the workspace.", str("A repository.")),
	}, "snapshot", "taken", "reason", "repositories")
	return tool.Def{
		Name:  ToolFileSnapshots,
		Input: object(paged(props{}, SnapshotsPage, SnapshotsKept)),
		Output: object(pagedResult(props{
			"snapshots": array("The snapshots that are kept, the newest first.", one),
			"total":     integer("How many are kept in all.", 0),
		}), "snapshots", "total", "cut"),
		Hints: readOnly,
	}
}

// RestoreFiles is the definition of `restore_files` (§6.6).
func RestoreFiles() tool.Def {
	return tool.Def{
		Name: ToolRestoreFiles,
		Input: object(props{
			"snapshot": str("The snapshot to put the files back to: a command's `snapshot`, or one from file_snapshots. Default the newest."),
		}),
		Output: object(props{
			"snapshot": str("The snapshot the files now hold."),
			"before":   str("The snapshot taken of the files as they were just before: pass it to restore_files to undo this restore."),
			"files": array(fmt.Sprintf("Up to %d of the files put back or removed.", RestoredFiles), object(props{
				"path":    str("The file, relative to the root."),
				"state":   enum("`restored`: written back as the snapshot holds it. `removed`: it was made since, and is gone.", StateRestored, StateRemoved),
				"version": str("The file's version now; `" + Absent + "` for one removed."),
			}, "path", "state", "version")),
			"hidden": integer("How many of the files put back or removed are ones the workspace's configuration hides from every tool: counted in `total`, never listed in `files`. Left out when none.", 1),
			"total":  integer("How many files were put back or removed in all.", 0),
		}, "snapshot", "before", "files", "total"),
		Hints: tool.Hints{Destructive: true},
	}
}
