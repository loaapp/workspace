package engine

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/loaapp/workspace/engine/fault"
	"github.com/loaapp/workspace/engine/gitws"
)

// Snapshots of the tree around a command (docs/decisions/snapshots.md): one
// before every command started with Start and one after it ends, so that
// what the command changed is known exactly, and so that Restore can put
// the files back. The guard is a time: a snapshot that takes longer is
// stopped, and the repository is past the guard until a later try succeeds.
// A snapshot is also not taken when the files keep changing as git reads
// them (gitws, changing.go): the command runs with none all the same, and
// the next one tries again. A snapshot git fails at for any other reason
// takes the same path: the command runs with none, its result says why,
// and the next one tries again; git's own words go to the log and not to
// the result, since they may name a path of this machine. What git cannot
// add at all (a repository inside the tree with no commit, a file no one
// may read) is left out of the snapshot by name, and the result says so
// beside the snapshot.
//
// What a command with no snapshot before it loses: restore_files cannot
// put the files back to before it, only to the last snapshot, which takes
// back everything changed since as well; and what it changed is not known.
// A change's check that runs with none loses the same of what the check
// wrote outside the change's files: a check that fails still has its
// change put back, from the change's receipt, which needs no snapshot, but
// what it wrote elsewhere stays and is not known. Of a path a snapshot
// left out it loses the same, for that path. The result says so every
// time it happens, not once: each command is told of its own snapshot.

// Snapshots is how an engine takes snapshots. An engine built with none
// takes none.
type Snapshots struct {
	// Guard is how long a snapshot around a command may take (0: 2
	// seconds). StartGuard is how long the first one, which no call waits
	// on, may take (0: 60 seconds).
	Guard, StartGuard time.Duration
	// Refuse says a command that can have no snapshot (the repository is
	// past the guard, its files kept changing as the snapshot was taken, or
	// git failed at it) is refused, CodeNoSnapshot, and a change with a
	// check with it (Check.Ready). Without it the command or the check runs, and its
	// process says no snapshot was taken and why.
	Refuse bool
	// Ignored takes what git ignores too; Keep is how many are kept (0:
	// gitws.DefaultSnapshotsKept).
	Ignored bool
	Keep    int
}

// The defaults of Snapshots.
const (
	DefaultSnapshotGuard      = 2 * time.Second
	DefaultSnapshotStartGuard = 60 * time.Second
	// snapshotRetry is how long a repository past the guard waits before a
	// snapshot is tried again; it doubles with each stopped attempt.
	snapshotRetry = time.Minute
)

// The codes of snapshots.
const (
	// CodeNoSnapshot refuses a command that would run with no snapshot,
	// where the embedder said to refuse it.
	CodeNoSnapshot = "unavailable.snapshot"
	// CodeProcessRunning refuses a restore while a process of the
	// workspace's is running: it would write into the tree as the files
	// are put back.
	CodeProcessRunning = "conflict.process_running"
)

// snapshots is the engine's state of its snapshots.
type snapshots struct {
	mu sync.Mutex
	// past says the repository is past the guard; why says so in words;
	// retryAt is when a snapshot is next tried, and wait the time that
	// doubles.
	past    bool
	why     string
	retryAt time.Time
	wait    time.Duration
}

// Taken is what became of one snapshot.
type Taken struct {
	// Snapshot is the snapshot, when one was taken; its ID is "" when none
	// was, and None says why.
	Snapshot gitws.Snapshot
	None     string
	// Why is None without how far back the files can still be put, where
	// before added it.
	Why string
	// Missed says a snapshot was wanted and could not be had: the
	// repository is past the guard, its files kept changing as it was
	// taken, or git failed at it. A snapshot that left paths out is taken,
	// not missed, and None says what it left out. A workspace with nothing to snapshot misses nothing. Retry
	// says trying again shortly may succeed, as it may when the files were
	// changing.
	Missed, Retry bool
	// Seconds is how long the attempt took, taken or stopped.
	Seconds float64
}

// SnapshotsOn says the engine takes snapshots.
func (e *Engine) SnapshotsOn() bool { return e.d.Snapshots != nil && e.d.Git != nil }

func (e *Engine) snapshotOptions() gitws.SnapshotOptions {
	return gitws.SnapshotOptions{Ignored: e.d.Snapshots.Ignored, Keep: e.d.Snapshots.Keep, Branch: e.d.Branch}
}

// SnapshotsIgnored says a snapshot holds what git ignores too; SnapshotsKept
// how many are kept.
func (e *Engine) SnapshotsIgnored() bool { return e.d.Snapshots != nil && e.d.Snapshots.Ignored }

func (e *Engine) SnapshotsKept() int {
	if e.d.Snapshots == nil || e.d.Snapshots.Keep <= 0 {
		return gitws.DefaultSnapshotsKept
	}
	return e.d.Snapshots.Keep
}

// SnapshotGuard is how long a snapshot around a command may take.
func (e *Engine) SnapshotGuard() time.Duration {
	if e.d.Snapshots == nil || e.d.Snapshots.Guard <= 0 {
		return DefaultSnapshotGuard
	}
	return e.d.Snapshots.Guard
}

// PastGuard says the repository is past the guard now, and why: its last
// snapshot was stopped, and commands run with none until a later try
// succeeds.
func (e *Engine) PastGuard() (bool, string) {
	e.snap.mu.Lock()
	defer e.snap.mu.Unlock()
	return e.snap.past, e.snap.why
}

// SnapshotAtStart takes the first snapshot, with the longer bound of a
// snapshot no call waits on. An embedder calls it once, off the path of any
// call, when the engine starts.
func (e *Engine) SnapshotAtStart(ctx context.Context) (Taken, error) {
	limit := DefaultSnapshotStartGuard
	if e.d.Snapshots != nil && e.d.Snapshots.StartGuard > 0 {
		limit = e.d.Snapshots.StartGuard
	}
	return e.take(ctx, "the start", limit, true)
}

// take takes a snapshot within limit. A repository past the guard is not
// tried before its time, unless force. A workspace with no repository has
// no snapshot, which is a Taken with why and no error.
func (e *Engine) take(ctx context.Context, why string, limit time.Duration, force bool) (Taken, error) {
	if !e.SnapshotsOn() {
		return Taken{None: "this workspace takes no snapshots"}, nil
	}
	if is, err := e.d.Git.IsClone(ctx, e.root); err != nil {
		return Taken{}, err
	} else if !is {
		return Taken{None: "the workspace has no git repository, so there is nothing to snapshot"}, nil
	}
	now := e.d.Clock.Now()
	e.snap.mu.Lock()
	if e.snap.past && !force && now.Before(e.snap.retryAt) {
		why := e.snap.why
		e.snap.mu.Unlock()
		return Taken{None: why, Missed: true}, nil
	}
	e.snap.mu.Unlock()

	bounded, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	s, err := e.d.Git.Snapshot(bounded, e.root, why, e.snapshotOptions())
	took := e.d.Clock.Now().Sub(now).Seconds()
	e.snap.mu.Lock()
	defer e.snap.mu.Unlock()
	switch {
	case err == nil:
		e.snap.past, e.snap.why, e.snap.wait = false, "", 0
		t := Taken{Snapshot: s, Seconds: took}
		if len(s.LeftOut) > 0 {
			t.None = leftOut(e.git, s.LeftOut)
		}
		return t, nil
	case errors.Is(bounded.Err(), context.DeadlineExceeded) && ctx.Err() == nil:
		// stopped at the guard: past it, and not tried again until a time
		// that doubles has passed
		e.snap.wait = max(snapshotRetry, 2*e.snap.wait)
		e.snap.past, e.snap.retryAt = true, e.d.Clock.Now().Add(e.snap.wait)
		e.snap.why = fmt.Sprintf("the last snapshot of this repository was stopped at the guard of %s, so commands run with no snapshot until one succeeds", limit)
		return Taken{None: e.snap.why, Seconds: took, Missed: true}, nil
	case fault.HasCode(err, gitws.CodeTreeChanging):
		// the files kept changing as git read them: no snapshot now, and
		// the repository is not past the guard, so the next call tries
		// again
		return Taken{None: treeChanging, Seconds: took, Missed: true, Retry: true}, nil
	default:
		// whatever else stops git: said where the call that needed it is
		// answered, and the next call tries again; git's own words stay in
		// the log, since they may name a path of this machine
		e.d.Logger.WarnContext(ctx, "engine: a snapshot could not be taken", slog.String("why", why), slog.Any("error", err))
		return Taken{None: gitFailed, Seconds: took, Missed: true}, nil
	}
}

// gitFailed is why there is no snapshot when git failed at it for a reason
// the engine does not know, and what the command loses by it.
const gitFailed = "git could not take the snapshot of the repository's files, so none was taken: " +
	"restore_files cannot put the files back to before this command, and what it changed is not known; " +
	"each command tries again and says so while it fails, and the server's log says what git said"

// leftOut says what a snapshot holds nothing of, because git cannot add
// it, and what that loses: at most gitws.MaxNamed paths, then how many more.
func leftOut(g *gitws.Git, all []string) string {
	// a path the owner hides is counted and never named
	var paths []string
	hidden := 0
	for _, p := range all {
		if g != nil && g.Hides(p) {
			hidden++
		} else {
			paths = append(paths, p)
		}
	}
	shown := strings.Join(paths[:min(len(paths), gitws.MaxNamed)], ", ")
	if len(paths) > gitws.MaxNamed {
		shown += fmt.Sprintf(" and %d more", len(paths)-gitws.MaxNamed)
	}
	if hidden > 0 {
		if shown != "" {
			shown += " and "
		}
		shown += fmt.Sprintf("%d hidden path(s)", hidden)
	}
	return "the snapshot holds nothing of " + shown + ": git cannot add it (a repository inside the tree with no commit, or a file no one may read), " +
		"so restore_files cannot put it back to before this command, and what the command did to it is not among what it changed; " +
		"every command says so while it is in the tree"
}

// treeChanging is why there is no snapshot when the files kept changing as
// it was taken. It names no path: the one that vanished may be one the
// workspace hides from every tool.
var treeChanging = fmt.Sprintf("the repository's files were changing while the snapshot was taken (a file vanished or was being written as git read it, at each of %d tries), so none was taken", gitws.SnapshotTries)

// before takes the snapshot before a command or a change's check, or says
// why there is none and how far back the files can still be put: one rule
// for both, in the same words. One that can have none is refused where the
// embedder said so, notDone saying what was not done.
func (e *Engine) before(ctx context.Context, notDone string) (Taken, error) {
	t, err := e.take(ctx, "before a command", e.SnapshotGuard(), false)
	if err != nil {
		return Taken{}, err
	}
	t.Why = t.None
	if !t.Missed {
		return t, nil
	}
	if e.d.Snapshots.Refuse {
		return Taken{}, fault.New(CodeNoSnapshot, notDone+", because no snapshot could be taken before it: "+t.None).WithRetryable(t.Retry)
	}
	t.None += "; " + e.lastSnapshot(ctx)
	return t, nil
}

// lastSnapshot says how far back the files can be put where a command has
// no snapshot before it.
func (e *Engine) lastSnapshot(ctx context.Context) string {
	list, err := e.Snapshots(ctx)
	switch {
	case err != nil:
		return "the files can be put back no further than the last snapshot taken"
	case len(list) == 0:
		return "no snapshot has been taken, so the files cannot be put back"
	}
	return "the files can be put back no further than the last snapshot, " + list[0].ID
}

// Snapshots are the workspace's snapshots that are kept, the newest first.
func (e *Engine) Snapshots(ctx context.Context) ([]gitws.Snapshot, error) {
	if !e.SnapshotsOn() {
		return []gitws.Snapshot{}, nil
	}
	return e.d.Git.Snapshots(ctx, e.root, e.d.Branch)
}

// ChangedBy are the files a process changed: the difference between the
// snapshot before it and the one after. known is false when either was not
// taken, or the process has not ended, or one of them has been pruned.
func (e *Engine) ChangedBy(ctx context.Context, p Process) (files []gitws.FileStatus, hidden int, known bool, err error) {
	if !e.SnapshotsOn() || p.Snapshot == "" || p.SnapshotAfter == "" {
		return nil, 0, false, nil
	}
	from, err := e.d.Git.SnapshotOf(ctx, e.root, e.d.Branch, p.Snapshot)
	if fault.HasCode(err, gitws.CodeSnapshotNotFound) {
		return nil, 0, false, nil
	}
	if err != nil {
		return nil, 0, false, err
	}
	to, err := e.d.Git.SnapshotOf(ctx, e.root, e.d.Branch, p.SnapshotAfter)
	if fault.HasCode(err, gitws.CodeSnapshotNotFound) {
		return nil, 0, false, nil
	}
	if err != nil {
		return nil, 0, false, err
	}
	files, err = e.d.Git.Between(ctx, e.root, from, to)
	if err != nil {
		return nil, 0, false, err
	}
	// a path the owner hides is counted and never named
	files, hidden = e.git.Reveal(files)
	return files, hidden, true, nil
}

// Restore puts the workspace's files back to a snapshot (the newest when id
// is ""), having first taken one of the tree as it is. It is refused while
// a process of the workspace's is running, which would write into the tree
// as the files are put back, and while a change to the files is being made
// (files.CodeBusy).
func (e *Engine) Restore(ctx context.Context, id string) (gitws.Restored, error) {
	if e.isClosed() {
		return gitws.Restored{}, errClosed()
	}
	if !e.SnapshotsOn() {
		return gitws.Restored{}, fault.New(CodeNoSnapshot, "this workspace takes no snapshots, so there is nothing to put files back to").WithRetryable(false)
	}
	// the files are put back under the change lock, so that no change of
	// the engine's lands in the middle of them (change.go)
	release, err := e.holdChange()
	if err != nil {
		return gitws.Restored{}, err
	}
	defer release()
	rows, err := e.d.State.ListProcesses(ctx)
	if err != nil {
		return gitws.Restored{}, err
	}
	var running []string
	for _, r := range rows {
		if !r.Ended() {
			running = append(running, r.ID)
		}
	}
	if len(running) > 0 {
		return gitws.Restored{}, fault.Conflict(CodeProcessRunning, fmt.Sprintf(
			"the files were not put back, because %s still running and would write into the tree as they are", listOf(running))).
			WithRetryable(false).WithDetails(fault.Detail{Code: "running", Message: "the processes running", Value: strings.Join(running, " ")})
	}
	r, err := e.d.Git.RestoreSnapshot(ctx, e.root, id, e.snapshotOptions())
	if err == nil {
		// a path the owner hides is counted and never named
		r.Files, r.Hidden = e.git.Reveal(r.Files)
	}
	if fault.HasCode(err, gitws.CodeTreeChanging) {
		return gitws.Restored{}, fault.New(CodeNoSnapshot, "nothing was put back, because a restore first takes a snapshot of the files as they are, so that it can itself be put back, and none could be taken: "+treeChanging).WithRetryable(true)
	}
	return r, err
}

func listOf(ids []string) string {
	if len(ids) == 1 {
		return "process " + ids[0] + " is"
	}
	return "processes " + strings.Join(ids, ", ") + " are"
}
