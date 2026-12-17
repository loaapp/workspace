package toolset

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/loaapp/workspace/contract"
	"github.com/loaapp/workspace/engine"
	"github.com/loaapp/workspace/tool"
)

// Snapshots (docs/workspace-1.md §6.6, docs/decisions/snapshots.md): what a
// command changed, said from the snapshots either side of it, and the two
// tools named for what they cover, files.

type fileNow struct {
	Path    string `json:"path"`
	State   string `json:"state"`
	Version string `json:"version"`
}

// changes are the facts of what a command changed, as its result carries
// them.
type commandChanges struct {
	Snapshot        string    `json:"snapshot,omitempty"`
	SnapshotAfter   string    `json:"snapshot_after,omitempty"`
	SnapshotSeconds *float64  `json:"snapshot_seconds,omitempty"`
	NoSnapshot      string    `json:"no_snapshot,omitempty"`
	Changed         any       `json:"changed"`
	ChangedFiles    []fileNow `json:"changed_files,omitempty"`
	ChangedHidden   int       `json:"changed_hidden,omitempty"`
	// RefusedHosts are the hosts the proxy refused while the command ran,
	// said once it has ended; RefusedNote says they may be another
	// command's.
	RefusedHosts []refusedHost `json:"refused_hosts,omitempty"`
	RefusedNote  string        `json:"refused_note,omitempty"`
}

type refusedHost struct {
	Host string `json:"host"`
	Port int    `json:"port"`
	Why  string `json:"why"`
}

// refusedBy adds to out the hosts the workspace's proxy refused since they
// were last said, for a command that has ended. The proxy cannot tell which
// command a connection was for: where another command is running, the note
// says a refusal may be its.
func (s *server) refusedBy(ctx context.Context, p engine.Process, out *commandChanges) {
	if !p.Ended() {
		return
	}
	refused := s.e.RefusedSince()
	if len(refused) == 0 {
		return
	}
	for _, r := range refused[:min(len(refused), contract.RefusedHosts)] {
		out.RefusedHosts = append(out.RefusedHosts, refusedHost{Host: r.Host, Port: r.Port, Why: r.Why})
	}
	if rows, err := s.e.ProcessRows(ctx); err == nil {
		for _, row := range rows {
			if row.ID != p.ID && !row.Ended() {
				out.RefusedNote = "another command of the workspace was running (" + row.ID + "): a host here may have been asked for by it, not by this command"
				break
			}
		}
	}
}

// refusedNext is what a result says to do about the hosts that were
// refused, "" when there were none.
func (s *server) refusedNext(c commandChanges) string {
	if len(c.RefusedHosts) == 0 {
		return ""
	}
	hosts := make([]string, len(c.RefusedHosts))
	for i, r := range c.RefusedHosts {
		hosts[i] = r.Host
	}
	reach := "this workspace reaches no outside host"
	if allowed := s.e.Policy().Allow; len(allowed) > 0 {
		reach = "this workspace reaches only " + cut(strings.Join(allowed, ", "), 200)
	}
	return fmt.Sprintf("the workspace's proxy refused %s: %s. What needed it did not happen. Do not retry: do without, or ask the workspace's owner to allow the host",
		cut(strings.Join(slices.Compact(hosts), ", "), 200), reach)
}

// versionNow is a path's version as it is now: absent for one that is not
// there, and for one no tool may read.
func (s *server) versionNow(ctx context.Context, path string) string {
	t, err := s.e.Files()
	if err != nil {
		return contract.Absent
	}
	st, err := t.Stat(ctx, path)
	if err != nil || !st.Exists || st.Dir {
		return contract.Absent
	}
	return contract.VersionOfHash(st.Hash)
}

// changedBy says what a process changed. Where the workspace takes no
// snapshot, or took none before this command, the change is unknown, and
// said to be: never zero, never left out.
func (s *server) changedBy(ctx context.Context, p engine.Process) (commandChanges, error) {
	out := commandChanges{Snapshot: p.Snapshot, SnapshotAfter: p.SnapshotAfter, NoSnapshot: p.NoSnapshot, Changed: contract.ChangedUnknown}
	s.refusedBy(ctx, p, &out)
	if p.Snapshot != "" || p.NoSnapshot != "" {
		seconds := p.SnapshotSeconds
		out.SnapshotSeconds = &seconds
	}
	if p.Snapshot != "" && !p.Ended() {
		out.Changed = contract.UnknownRunning
		return out, nil
	}
	files, hidden, known, err := s.e.ChangedBy(ctx, p)
	if err != nil || !known {
		return out, err
	}
	// a file whose path the workspace hides is counted and never named
	out.Changed, out.ChangedHidden = len(files)+hidden, hidden
	for i, f := range files {
		if i == contract.ChangedFiles {
			break
		}
		out.ChangedFiles = append(out.ChangedFiles, fileNow{Path: f.Path, State: f.State, Version: s.versionNow(ctx, f.Path)})
	}
	return out, nil
}

// ---- file_snapshots -----------------------------------------------------------------------------

type snapshotEntry struct {
	Snapshot     string   `json:"snapshot"`
	Taken        string   `json:"taken"`
	Reason       string   `json:"reason"`
	Before       string   `json:"before,omitempty"`
	After        string   `json:"after,omitempty"`
	Repositories []string `json:"repositories"`
}

type fileSnapshotsResult struct {
	Snapshots  []snapshotEntry `json:"snapshots"`
	Total      int             `json:"total"`
	Cut        bool            `json:"cut"`
	NextCursor string          `json:"next_cursor,omitempty"`
}

// covers says what a snapshot holds and does not, in the words both tools'
// descriptions use.
func (s *server) covers() string {
	if s.e.SnapshotsIgnored() {
		return "A snapshot holds the repository's files, tracked and untracked, and what git ignores too. It does not hold packages installed on the machine, a database, or anything outside the repository."
	}
	return "A snapshot holds the repository's files, tracked and untracked. It does not hold what git ignores (a node_modules, a build directory), packages installed on the machine, a database, or anything outside the repository."
}

func (s *server) fileSnapshotsTool() tool.Tool {
	def := contract.FileSnapshots()
	def.Description = fmt.Sprintf("Lists the snapshots of the workspace's files that are kept, the newest first: each one's id, when it was taken and what for "+
		"(the start, before a command, after one, before a restore), with the process it was taken before or after. One is taken before every command shell runs and one when it ends; the last %d are kept. "+
		"Use it to find the snapshot to give restore_files when you no longer have a command's result. %s "+
		"%d to a page; when `cut` is true, call again with `cursor` set to `next_cursor`.", contract.SnapshotsKept, s.covers(), contract.SnapshotsPage)
	return tool.Tool{Def: def, Handler: handle(s, def.Name, func(ctx context.Context, a struct {
		Limit  int    `json:"limit"`
		Cursor string `json:"cursor"`
	}) (*fileSnapshotsResult, error) {
		from, err := s.offset(def.Name, a.Cursor)
		if err != nil {
			return nil, err
		}
		list, err := s.e.Snapshots(ctx)
		if err != nil {
			return nil, err
		}
		rows, err := s.e.ProcessRows(ctx)
		if err != nil {
			return nil, err
		}
		before, after := map[string]string{}, map[string]string{}
		for _, p := range rows {
			if p.Snapshot != "" {
				before[p.Snapshot] = p.ID
			}
			if p.SnapshotAfter != "" {
				after[p.SnapshotAfter] = p.ID
			}
		}
		limit := a.Limit
		if limit <= 0 || limit > contract.SnapshotsKept {
			limit = contract.SnapshotsPage
		}
		out := &fileSnapshotsResult{Snapshots: []snapshotEntry{}, Total: len(list)}
		from = min(from, len(list))
		end := min(from+limit, len(list))
		for _, sn := range list[from:end] {
			out.Snapshots = append(out.Snapshots, snapshotEntry{Snapshot: sn.ID, Taken: sn.At.UTC().Format(time.RFC3339), Reason: oneLine(sn.Why),
				Before: before[sn.ID], After: after[sn.ID], Repositories: []string{repoPath}})
		}
		if end < len(list) {
			out.Cut, out.NextCursor = true, s.cursor(end)
		}
		return out, nil
	})}
}

// ---- restore_files ------------------------------------------------------------------------------

type restoreResult struct {
	Snapshot string    `json:"snapshot"`
	Before   string    `json:"before"`
	Files    []fileNow `json:"files"`
	Hidden   int       `json:"hidden,omitempty"`
	Total    int       `json:"total"`
}

func (s *server) restoreFilesTool() tool.Tool {
	def := contract.RestoreFiles()
	def.Description = fmt.Sprintf("Puts the workspace's files back to a snapshot: a command's `snapshot` puts them back as they were before that command; with none given, as they were at the newest snapshot. "+
		"Files the snapshot holds are written back, and files made since are removed. %s "+
		"It moves no branch and does not touch git's index: a commit made since stays and shows as a difference, and what was staged stays staged. "+
		"It is refused while a process is running: end it with process_kill or wait for it first. "+
		"It first takes a snapshot of the files as they are and returns it as `before`, so a restore can itself be undone. The result lists up to %d of the files put back or removed, each with its version now.",
		s.covers(), contract.RestoredFiles)
	return tool.Tool{Def: def, Handler: handle(s, def.Name, func(ctx context.Context, a struct {
		Snapshot string `json:"snapshot"`
	}) (*restoreResult, error) {
		// in the tools' queue, and then under the engine's change lock: a
		// write or an edit does not land in the middle of the files put back
		release, err := s.enqueue(ctx, def.Name)
		if err != nil {
			return nil, err
		}
		defer release()
		r, err := s.e.Restore(ctx, a.Snapshot)
		if err != nil {
			return nil, err
		}
		out := &restoreResult{Snapshot: r.To.ID, Before: r.Before.ID, Files: []fileNow{}, Hidden: r.Hidden, Total: len(r.Files) + r.Hidden}
		for i, f := range r.Files {
			if i == contract.RestoredFiles {
				break
			}
			state := contract.StateRestored
			if f.State == "deleted" {
				state = contract.StateRemoved
			}
			out.Files = append(out.Files, fileNow{Path: f.Path, State: state, Version: s.versionNow(ctx, f.Path)})
			s.changes.leave(f.Path, s.versionNow(ctx, f.Path)) // the tools' own change: no drift
		}
		return out, nil
	})}
}
