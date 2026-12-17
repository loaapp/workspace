package engine_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/engine"
	"github.com/loaapp/workspace/engine/enginetest"
	"github.com/loaapp/workspace/engine/fault"
	"github.com/loaapp/workspace/engine/gitws"
	"github.com/loaapp/workspace/engine/sandbox"
)

func snapFixture(t *testing.T, s engine.Snapshots) (*procFixture, *engine.Engine) {
	t.Helper()
	f := newProcFixture(t)
	f.Config.Snapshots = &s
	openShell(t, f.shellFixture, "p.s", sandbox.None)
	return f, f.eng(t, "p.s")
}

// run starts a command and waits for its end.
func run(t *testing.T, e *engine.Engine, command string) engine.Process {
	t.Helper()
	row, _, err := e.Start(context.Background(), engine.Call{}, engine.Command{Command: command})
	require.NoError(t, err)
	return until(t, e, row.ID, engine.Condition{Until: engine.UntilExit}).Process
}

// A command has a snapshot of the tree before it and one after, and what it
// changed is the difference between them, exactly. A restore puts the files
// back, and is refused while a process runs.
func TestACommandIsSnapshottedAndWhatItChangedIsKnown(t *testing.T) {
	f, e := snapFixture(t, engine.Snapshots{})
	ctx := context.Background()
	root := f.Space("p.s").Root
	assert.True(t, e.SnapshotsOn())
	first, err := e.SnapshotAtStart(ctx)
	require.NoError(t, err)
	assert.Equal(t, "s1", first.Snapshot.ID)
	assert.Equal(t, "the start", first.Snapshot.Why)

	p := run(t, e, "echo made > made.txt; echo changed >> calc.go; mkdir -p node_modules && echo x > node_modules/x.js")
	assert.Equal(t, "s2", p.Snapshot, "the snapshot before it")
	assert.Equal(t, "s3", p.SnapshotAfter, "and the one after")
	assert.Empty(t, p.NoSnapshot)
	changed, _, known, err := e.ChangedBy(ctx, p)
	require.NoError(t, err)
	require.True(t, known)
	assert.ElementsMatch(t, []gitws.FileStatus{{Path: "calc.go", State: "modified"}, {Path: "made.txt", State: "added"}, {Path: "node_modules/x.js", State: "added"}}, changed)

	quiet := run(t, e, "true")
	changed, _, known, err = e.ChangedBy(ctx, quiet)
	require.NoError(t, err)
	assert.True(t, known)
	assert.Empty(t, changed, "a command that changed nothing is known to have changed nothing")

	// a file changed by something else between two commands is not charged to the second
	require.NoError(t, os.WriteFile(filepath.Join(root, "by-hand.txt"), []byte("x\n"), 0o644))
	third := run(t, e, "echo third > third.txt")
	changed, _, _, err = e.ChangedBy(ctx, third)
	require.NoError(t, err)
	assert.Equal(t, []gitws.FileStatus{{Path: "third.txt", State: "added"}}, changed)

	// a restore is refused while a process runs, and names it
	live, _, err := e.Start(ctx, engine.Call{}, engine.Command{Command: "sleep 60"})
	require.NoError(t, err)
	_, err = e.Restore(ctx, p.Snapshot)
	require.Equal(t, engine.CodeProcessRunning, fault.CodeOf(err))
	assert.Contains(t, err.Error(), live.ID)
	_, err = e.Kill(ctx, live.ID)
	require.NoError(t, err)

	// then it puts the files back to before the first command
	r, err := e.Restore(ctx, p.Snapshot)
	require.NoError(t, err)
	assert.Equal(t, p.Snapshot, r.To.ID)
	assert.NoFileExists(t, filepath.Join(root, "made.txt"))
	assert.NoFileExists(t, filepath.Join(root, "third.txt"))
	b, err := os.ReadFile(filepath.Join(root, "calc.go"))
	require.NoError(t, err)
	assert.NotContains(t, string(b), "changed")
	// and the restore can be put back
	_, err = e.Restore(ctx, r.Before.ID)
	require.NoError(t, err)
	assert.FileExists(t, filepath.Join(root, "third.txt"))
	_, err = e.Restore(ctx, "s999")
	assert.Equal(t, gitws.CodeSnapshotNotFound, fault.CodeOf(err))

	list, err := e.Snapshots(ctx)
	require.NoError(t, err)
	assert.Equal(t, "before a restore to "+r.Before.ID, list[0].Why, "the newest first")
}

// The guard is a time. A snapshot that takes longer is stopped: the command
// runs with none and its process says why, the repository is past the guard,
// and no snapshot is tried again until a time that doubles has passed. An
// embedder may have the command refused in place of running blind.
func TestTheGuardStopsASnapshotAndTheCommandRunsWithNone(t *testing.T) {
	f, e := snapFixture(t, engine.Snapshots{Guard: time.Nanosecond})
	ctx := context.Background()
	root := f.Space("p.s").Root
	p := run(t, e, "echo ran > ran.txt")
	assert.FileExists(t, filepath.Join(root, "ran.txt"), "the command ran")
	assert.Empty(t, p.Snapshot)
	assert.Empty(t, p.SnapshotAfter)
	assert.Contains(t, p.NoSnapshot, "was stopped at the guard of 1ns")
	_, _, known, err := e.ChangedBy(ctx, p)
	require.NoError(t, err)
	assert.False(t, known, "what it changed is not known")
	past, why := e.PastGuard()
	assert.True(t, past)
	assert.Equal(t, why+"; no snapshot has been taken, so the files cannot be put back", p.NoSnapshot, "why, and how far back the files can be put")
	list, err := e.Snapshots(ctx)
	require.NoError(t, err)
	assert.Empty(t, list)

	// the first snapshot has a longer bound of its own, and one that succeeds ends the guard
	first, err := e.SnapshotAtStart(ctx)
	require.NoError(t, err)
	assert.Equal(t, "s1", first.Snapshot.ID)
	past, _ = e.PastGuard()
	assert.False(t, past)

	// past the guard again, a snapshot is not tried before its time: one minute, then two
	run(t, e, "true")
	past, _ = e.PastGuard()
	require.True(t, past)
	f.Clock.Advance(30 * time.Second)
	again := run(t, e, "true")
	assert.Contains(t, again.NoSnapshot, "stopped at the guard")
	assert.Zero(t, again.SnapshotSeconds, "not tried: it cost the command nothing")

	g, eg := snapFixture(t, engine.Snapshots{Guard: time.Nanosecond, Refuse: true})
	_, _, err = eg.Start(ctx, engine.Call{}, engine.Command{Command: "echo ran > ran.txt"})
	require.Equal(t, engine.CodeNoSnapshot, fault.CodeOf(err))
	assert.NoFileExists(t, filepath.Join(g.Space("p.s").Root, "ran.txt"), "refused: nothing ran")
}

// An engine built with no snapshots takes none, and says so.
func TestAnEngineWithNoSnapshotsTakesNone(t *testing.T) {
	_, e := cmdFixture(t, "p.c")
	ctx := context.Background()
	assert.False(t, e.SnapshotsOn())
	p := run(t, e, "echo x > x.txt")
	assert.Empty(t, p.Snapshot)
	assert.Empty(t, p.NoSnapshot)
	_, _, known, err := e.ChangedBy(ctx, p)
	require.NoError(t, err)
	assert.False(t, known)
	_, err = e.Restore(ctx, "")
	assert.Equal(t, engine.CodeNoSnapshot, fault.CodeOf(err))
	assert.Empty(t, enginetest.Git(t, e.Root(), "for-each-ref", gitws.SnapshotRefs), "no hidden ref was made")
}
