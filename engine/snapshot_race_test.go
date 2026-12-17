package engine_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/engine"
	"github.com/loaapp/workspace/engine/enginetest"
	"github.com/loaapp/workspace/engine/fault"
	"github.com/loaapp/workspace/engine/files"
	"github.com/loaapp/workspace/engine/gitws"
)

// A command runs outside the change lock, so the tree may change while its
// snapshot is taken: a write of the file tools in flight, or a process of
// the workspace making and removing files of its own. Neither ever refuses
// the command (docs/decisions/snapshots.md, "The tree changing under a
// snapshot").

// steadySnapshots are snapshots whose guard no test here meets: what
// decides is the tree, never the time.
func steadySnapshots(f *enginetest.Fixture) {
	f.Config.Snapshots = &engine.Snapshots{Guard: time.Minute, StartGuard: time.Minute}
}

// raceCommands is how many commands a race test runs while the tree
// changes, and raceWrites the most writes the writer makes: a bound on its
// loop, which ends when the commands have run.
const (
	raceCommands = 20
	raceWrites   = 1 << 20
)

// The file tools write a temporary file beside the target and rename it
// over it. A command's snapshot, taken while such a write is in flight,
// leaves the temporary file out: the command is never refused, and every
// command has its snapshot before it and after it.
func TestAWriteInFlightNeverRefusesACommand(t *testing.T) {
	sp, _ := checkFixture(t, steadySnapshots)
	e := sp.Engine
	tr, err := e.Files()
	require.NoError(t, err)
	ctx := context.Background()
	assert.Equal(t, gitws.WriteTemporaryInfix, files.WriteTemporaryInfix, "a snapshot leaves out what a write makes")
	assert.Equal(t, gitws.CheckTemporaryPrefix, files.CheckTemporaryPrefix, "and what a check reads")

	// the writer is a busy loop on purpose: the race is inside git, between
	// its listing of the tree and its read of a file, and only a tree that
	// changes all the time meets it
	var done atomic.Bool
	var wg sync.WaitGroup
	var writeErr atomic.Value
	wg.Add(1)
	go func() {
		defer wg.Done()
		for n := 0; n < raceWrites && !done.Load(); n++ {
			if _, err := tr.Write(ctx, files.WriteArgs{Path: fmt.Sprintf("d%d/f%d.txt", n%8, n), Content: "written\n"}); err != nil {
				writeErr.Store(err.Error())
				return
			}
		}
	}()
	var refused []string
	for i := 0; i < raceCommands; i++ {
		row, _, err := e.Start(ctx, engine.Call{}, engine.Command{Command: "true"})
		if err != nil {
			refused = append(refused, err.Error())
			continue
		}
		p := until(t, e, row.ID, engine.Condition{Until: engine.UntilExit}).Process
		assert.NotEmpty(t, p.Snapshot, "a snapshot before it: %s", p.NoSnapshot)
		assert.NotEmpty(t, p.SnapshotAfter, "and one after it")
	}
	done.Store(true)
	wg.Wait()
	assert.Nil(t, writeErr.Load(), "every write was made")
	assert.Empty(t, refused, "no command was refused while a write was in flight")
}

// churnCommand makes files and removes them in eight directories, as a
// bundler or a test runner does, in a bounded loop: each round makes fifty
// with the shell's own builtins and removes them with one rm, so that many
// vanish at once.
const churnCommand = `for d in 0 1 2 3 4 5 6 7; do mkdir -p out/$d; done
for round in $(seq 1 20000); do
  for d in 0 1 2 3 4 5 6 7; do for f in $(seq 1 50); do : > out/$d/chunk-$f.js; done; done
  rm -f out/*/chunk-*.js
done`

// A process of the workspace makes and removes files while commands run and
// a change with a check is made. A command is never refused for it: it has
// its snapshot, or it runs with none and says the files were changing. The
// snapshot after it is taken or is not, and what it changed is known
// exactly when both were. A change with a check is made, with its snapshot
// before it or with none and the engine's words for why.
func TestAProcessChangingTheTreeNeverRefusesACommand(t *testing.T) {
	sp, _ := checkFixture(t, steadySnapshots)
	e := sp.Engine
	ctx := context.Background()
	tr, err := e.Files()
	require.NoError(t, err)
	churning, _, err := e.Start(ctx, engine.Call{}, engine.Command{Command: churnCommand})
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = e.Kill(context.Background(), churning.ID) })
	var refused []string
	missed := 0
	for i := 0; i < raceCommands; i++ {
		row, _, err := e.Start(ctx, engine.Call{}, engine.Command{Command: "true"})
		if err != nil {
			refused = append(refused, err.Error())
			continue
		}
		p := until(t, e, row.ID, engine.Condition{Until: engine.UntilExit}).Process
		if p.Snapshot == "" {
			missed++
			assert.Contains(t, p.NoSnapshot, "files were changing", "said in the engine's words")
		}
		_, _, known, err := e.ChangedBy(ctx, p)
		require.NoError(t, err)
		assert.Equal(t, p.Snapshot != "" && p.SnapshotAfter != "", known)
	}
	assert.Empty(t, refused, "no command was refused while a process changed the tree")
	t.Logf("%d of %d commands ran with no snapshot", missed, raceCommands)

	for i := 0; i < raceCommands/4; i++ {
		path := fmt.Sprintf("checked-%d.txt", i)
		c := checkOf(t, e, "true")
		_, err := tr.Write(ctx, files.WriteArgs{Path: path, Content: "checked\n", Check: c})
		require.NoError(t, err, "a change with a check is made whether its snapshot is taken or not")
		assert.FileExists(t, filepath.Join(sp.Root, path))
		row, ran := c.Process()
		require.True(t, ran)
		if row.Snapshot == "" {
			assert.Contains(t, row.NoSnapshot, "files were changing", "said in the engine's words, as a command's is")
		}
	}
	past, _ := e.PastGuard()
	assert.False(t, past, "a tree that changes is not a repository past the guard")
}

// changing answers every `add` of git's, once it is on, with what git says
// of a file that vanished as it read it: the files never stop changing.
type changing struct {
	next gitws.Runner
	on   atomic.Bool
}

func (r *changing) Run(ctx context.Context, c gitws.Cmd) (gitws.Result, error) {
	if r.on.Load() && gitArgsAre(c.Args, "add") {
		return gitws.Result{Exit: 128, Stderr: []byte("fatal: unable to stat 'out/3/chunk-7.js': No such file or directory\n")}, nil
	}
	return r.next.Run(ctx, c)
}

// gitArgsAre says git's arguments, past the -c flags, begin with sub.
func gitArgsAre(args []string, sub string) bool {
	for i := 0; i < len(args); i++ {
		if args[i] == "-c" {
			i++
			continue
		}
		return args[i] == sub
	}
	return false
}

func changingFixture(t *testing.T, refuse bool) (*enginetest.Space, *changing) {
	t.Helper()
	r := &changing{next: gitws.Exec{Path: enginetest.GitBin(t)}}
	sp, _ := checkFixture(t, func(f *enginetest.Fixture) {
		f.Config.Snapshots = &engine.Snapshots{Guard: time.Minute, StartGuard: time.Minute, Refuse: refuse}
		g, err := gitws.New(gitws.Options{Hidden: gitws.HidesNothing, Runner: r, Home: f.Home, Clock: f.Clock})
		require.NoError(t, err)
		f.Config.Git = g
	})
	return sp, r
}

// A snapshot that cannot be taken because the files keep changing takes the
// path of one stopped at the guard: the command runs with none, and says
// why in the engine's words and how far back the files can still be put;
// the repository is not past the guard, so the next command tries again.
// Where the embedder said a command is refused then, it is, saying the
// true reason.
func TestACommandWhoseSnapshotCannotBeTakenRunsAndSaysWhy(t *testing.T) {
	sp, r := changingFixture(t, false)
	e := sp.Engine
	ctx := context.Background()
	_, err := e.SnapshotAtStart(ctx)
	require.NoError(t, err)
	r.on.Store(true)
	p := run(t, e, "echo ran > ran.txt")
	assert.FileExists(t, filepath.Join(sp.Root, "ran.txt"), "the command ran")
	assert.Empty(t, p.Snapshot)
	assert.Equal(t, "the repository's files were changing while the snapshot was taken (a file vanished or was being written as git read it, at each of 5 tries), so none was taken; the files can be put back no further than the last snapshot, s1", p.NoSnapshot)
	assert.NotContains(t, p.NoSnapshot, "chunk-", "no path of git's")
	_, _, known, err := e.ChangedBy(ctx, p)
	require.NoError(t, err)
	assert.False(t, known)
	past, _ := e.PastGuard()
	assert.False(t, past)

	r.on.Store(false)
	again := run(t, e, "true")
	assert.Equal(t, "s2", again.Snapshot, "the next command tries again, and has one")

	rsp, rr := changingFixture(t, true)
	rr.on.Store(true)
	_, _, err = rsp.Engine.Start(ctx, engine.Call{}, engine.Command{Command: "echo ran > ran.txt"})
	require.Equal(t, engine.CodeNoSnapshot, fault.CodeOf(err))
	assert.Contains(t, err.Error(), "the command was not run, because no snapshot could be taken before it: the repository's files were changing")
	assert.True(t, fault.IsRetryable(err), "the files may be still shortly")
	assert.NoFileExists(t, filepath.Join(rsp.Root, "ran.txt"), "refused: nothing ran")
}

// noSnapshotCases are the two ways a snapshot cannot be taken before a
// change with a check: the files keep changing as git reads them (a runner
// that answers every add as git does when a file vanished), and the
// repository past the guard (a guard of a nanosecond, which trips at once
// and waits on no real time). Each opens a workspace with the first
// snapshot, s1, taken, and says why in the engine's words.
func noSnapshotCases(refuse bool) []struct {
	name, why string
	retry     bool
	open      func(t *testing.T) *enginetest.Space
} {
	return []struct {
		name, why string
		retry     bool
		open      func(t *testing.T) *enginetest.Space
	}{
		{"the tree changing", "the repository's files were changing while the snapshot was taken (a file vanished or was being written as git read it, at each of 5 tries), so none was taken", true,
			func(t *testing.T) *enginetest.Space {
				sp, r := changingFixture(t, refuse)
				_, err := sp.Engine.SnapshotAtStart(context.Background())
				require.NoError(t, err)
				r.on.Store(true)
				return sp
			}},
		{"past the guard", "the last snapshot of this repository was stopped at the guard of 1ns, so commands run with no snapshot until one succeeds", false,
			func(t *testing.T) *enginetest.Space {
				sp, _ := checkFixture(t, func(f *enginetest.Fixture) {
					f.Config.Snapshots = &engine.Snapshots{Guard: time.Nanosecond, StartGuard: time.Minute, Refuse: refuse}
				})
				_, err := sp.Engine.SnapshotAtStart(context.Background())
				require.NoError(t, err)
				return sp
			}},
	}
}

// The promise of a check is that a failed check puts the change's files
// back, and the receipt keeps that promise with no snapshot at all: the
// snapshot before a check is an extra way back, as it is for a command. So
// where none can be taken, the files changing or the repository past the
// guard, a change with a check is made and its check runs, as a command
// runs. Passed, the change is kept, and the check's process says no
// snapshot was taken, why and how far back the files can still be put, in
// the words a command's has; failed, every file of the change is put back
// exactly as it was, and what the check wrote elsewhere stays. No snapshot
// is taken after it either, as after a command that had none before it.
func TestAChangeWithACheckRunsWithoutItsSnapshot(t *testing.T) {
	ctx := context.Background()
	for _, c := range noSnapshotCases(false) {
		t.Run(c.name, func(t *testing.T) {
			sp := c.open(t)
			e := sp.Engine
			tr, err := e.Files()
			require.NoError(t, err)
			none := c.why + "; the files can be put back no further than the last snapshot, s1"

			passing := checkOf(t, e, "echo ran > check-ran.txt")
			_, err = tr.Write(ctx, files.WriteArgs{Path: "calc.go", Content: "package calc\n", Shown: files.Hash([]byte(enginetest.CalcGo)), Check: passing})
			require.NoError(t, err)
			assert.Equal(t, "package calc\n", onDisk(t, sp.Root, "calc.go"), "the change was made")
			assert.FileExists(t, filepath.Join(sp.Root, "check-ran.txt"), "and its check ran")
			row, ran := passing.Process()
			require.True(t, ran)
			assert.Equal(t, engine.ProcessExited, row.State)
			assert.Empty(t, row.Snapshot)
			assert.Empty(t, row.SnapshotAfter, "no snapshot after a check that had none before it, as after a command")
			assert.Equal(t, none, row.NoSnapshot, "why, and how far back the files can be put, as a command's says")
			why, missed := passing.NoSnapshot()
			assert.True(t, missed)
			assert.Equal(t, c.why, why)

			failing := checkOf(t, e, "echo by-the-check > calc.go; echo made > elsewhere.txt; exit 1")
			_, err = tr.Write(ctx, files.WriteArgs{Path: "calc.go", Content: "package calc // again\n", Shown: files.Hash([]byte("package calc\n")), Check: failing})
			require.Equal(t, engine.CodeCheckFailed, fault.CodeOf(err), "%v", err)
			assert.Equal(t, "package calc\n", onDisk(t, sp.Root, "calc.go"), "the change's file put back exactly as it was, by its receipt")
			assert.Equal(t, "made\n", onDisk(t, sp.Root, "elsewhere.txt"), "what the check wrote elsewhere stays")
			row, ran = failing.Process()
			require.True(t, ran)
			assert.Empty(t, row.Snapshot)
			assert.Equal(t, none, row.NoSnapshot)
			receipts, err := sp.State.ListReceipts(ctx)
			require.NoError(t, err)
			require.Len(t, receipts, 2)
			states := []string{receipts[0].State, receipts[1].State}
			assert.ElementsMatch(t, []string{"committed", "put_back"}, states)

			// a write of the content the file already holds runs its check
			// all the same, with nothing to put back
			again := checkOf(t, e, "echo again > again.txt")
			require.NoError(t, e.RunCheck(ctx, again))
			row, ran = again.Process()
			require.True(t, ran)
			assert.Equal(t, none, row.NoSnapshot)
			assert.FileExists(t, filepath.Join(sp.Root, "again.txt"))
			fails := checkOf(t, e, "exit 3")
			require.Equal(t, engine.CodeCheckFailed, fault.CodeOf(e.RunCheck(ctx, fails)))
			row, _ = fails.Process()
			assert.Equal(t, none, row.NoSnapshot)
		})
	}
}

// Where the embedder said a command is refused when no snapshot can be
// taken, a change with a check is refused too, before anything is written:
// the file unchanged, no receipt begun, the check not run; the reason is
// the true one, and a call shortly may succeed only where the files were
// changing. A write of the content the file holds, with a check, is refused
// the same way.
func TestWhereACommandIsRefusedWithoutASnapshotSoIsAChangeWithACheck(t *testing.T) {
	ctx := context.Background()
	for _, c := range noSnapshotCases(true) {
		t.Run(c.name, func(t *testing.T) {
			sp := c.open(t)
			e := sp.Engine
			tr, err := e.Files()
			require.NoError(t, err)
			chk := checkOf(t, e, "echo ran > check-ran.txt")
			_, err = tr.Write(ctx, files.WriteArgs{Path: "calc.go", Content: "package calc\n", Shown: files.Hash([]byte(enginetest.CalcGo)), Check: chk})
			require.Equal(t, engine.CodeNoSnapshot, fault.CodeOf(err))
			assert.Equal(t, "the change was not made and its check did not run, because no snapshot could be taken before it: "+c.why, fault.As(err).Reason)
			assert.Equal(t, c.retry, fault.IsRetryable(err))
			assert.Equal(t, enginetest.CalcGo, onDisk(t, sp.Root, "calc.go"), "nothing was written")
			assert.NoFileExists(t, filepath.Join(sp.Root, "check-ran.txt"), "the check did not run")
			_, ran := chk.Process()
			assert.False(t, ran)
			receipts, err := sp.State.ListReceipts(ctx)
			require.NoError(t, err)
			assert.Empty(t, receipts, "no receipt was begun")

			same := checkOf(t, e, "echo ran > check-ran.txt")
			require.Equal(t, engine.CodeNoSnapshot, fault.CodeOf(e.RunCheck(ctx, same)))
			assert.NoFileExists(t, filepath.Join(sp.Root, "check-ran.txt"))

			// the same change without a check takes no snapshot, and is made
			_, err = tr.Write(ctx, files.WriteArgs{Path: "calc.go", Content: "package calc\n", Shown: files.Hash([]byte(enginetest.CalcGo))})
			require.NoError(t, err)
		})
	}
}

// A restore first takes a snapshot of the files as they are, so that it can
// itself be put back; where that cannot be taken, nothing is put back.
func TestARestoreWhoseSnapshotCannotBeTakenPutsNothingBack(t *testing.T) {
	sp, r := changingFixture(t, false)
	e := sp.Engine
	ctx := context.Background()
	_, err := e.SnapshotAtStart(ctx)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(sp.Root, "made.txt"), []byte("made\n"), 0o644))
	r.on.Store(true)
	_, err = e.Restore(ctx, "s1")
	require.Equal(t, engine.CodeNoSnapshot, fault.CodeOf(err))
	assert.Contains(t, err.Error(), "nothing was put back")
	assert.FileExists(t, filepath.Join(sp.Root, "made.txt"))
}
