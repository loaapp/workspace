package toolset_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/contract"
	"github.com/loaapp/workspace/engine"
	"github.com/loaapp/workspace/engine/enginetest"
	"github.com/loaapp/workspace/engine/gitws"
	"github.com/loaapp/workspace/tool"
	"github.com/loaapp/workspace/toolset"
)

func snapFixture(t *testing.T, s engine.Snapshots) *fixture {
	t.Helper()
	return newFixture(t, func(f *enginetest.Fixture) { f.Config.Snapshots = steady(s) })
}

// steadyGuard is the guard a test's snapshots are taken under where the
// test is not about the guard: long enough that no load on the machine
// trips it, so that a snapshot is taken however busy the machine is. A
// test about the guard names its own.
const steadyGuard = 60 * time.Second

// steady is s with the guard of a test that is not about the guard, where
// s names none.
func steady(s engine.Snapshots) *engine.Snapshots {
	if s.Guard == 0 {
		s.Guard = steadyGuard
	}
	if s.StartGuard == 0 {
		s.StartGuard = steadyGuard
	}
	return &s
}

// Where snapshots are on, a command's result says exactly what it changed,
// with each file's version now, and names the snapshot that puts the files
// back. restore_files puts them back, says what it did, and can be undone.
func TestACommandSaysWhatItChangedAndRestorePutsItBack(t *testing.T) {
	f := snapFixture(t, engine.Snapshots{})
	names := map[string]bool{}
	for _, d := range f.reg.Defs() {
		names[d.Name] = true
		assert.LessOrEqual(t, len(d.Description), 1500, d.Name)
	}
	assert.True(t, names["file_snapshots"] && names["restore_files"], "listed where snapshots are on")

	w := f.ok(t, "workspace", nil)
	assert.Equal(t, map[string]any{"on": true, "guard_seconds": float64(60), "ignored": false, "kept": float64(50)}, w["file_snapshots"])
	assert.Equal(t, false, w["repositories"].([]any)[0].(map[string]any)["past_guard"])

	f.write(t, "notes.txt", "kept\n")
	r := f.ok(t, "shell", map[string]any{"command": "echo more >> calc.go; echo made > made.txt; rm notes.txt"})
	assert.Equal(t, float64(3), r["changed"])
	assert.ElementsMatch(t, []any{
		map[string]any{"path": "calc.go", "state": "modified", "version": v(f.onDisk(t, "calc.go"))},
		map[string]any{"path": "made.txt", "state": "added", "version": v("made\n")},
		map[string]any{"path": "notes.txt", "state": "deleted", "version": "absent"},
	}, r["changed_files"], "each with its version now, so only those are read again")
	before := r["snapshot"].(string)
	assert.NotEmpty(t, before)
	assert.NotEmpty(t, r["snapshot_after"])
	assert.Contains(t, r, "snapshot_seconds")
	assert.NotContains(t, r, "no_snapshot")

	none := f.ok(t, "shell", map[string]any{"command": "true"})
	assert.Equal(t, float64(0), none["changed"], "a command that changed nothing is known to have changed nothing")
	assert.NotContains(t, none, "changed_files")

	// the snapshots, newest first, each with the process it was taken around
	list := f.ok(t, "file_snapshots", nil)
	snaps := list["snapshots"].([]any)
	require.Len(t, snaps, 4)
	newest := snaps[0].(map[string]any)
	assert.Equal(t, "p2", newest["after"])
	assert.Equal(t, []any{"."}, newest["repositories"])
	_, err := time.Parse(time.RFC3339, newest["taken"].(string))
	assert.NoError(t, err)
	oldest := snaps[3].(map[string]any)
	assert.Equal(t, before, oldest["snapshot"])
	assert.Equal(t, "p1", oldest["before"])
	page := f.ok(t, "file_snapshots", map[string]any{"limit": 3})
	assert.Equal(t, true, page["cut"])
	assert.Len(t, f.ok(t, "file_snapshots", map[string]any{"cursor": page["next_cursor"]})["snapshots"], 1)

	// put the files back to before the first command
	put := f.ok(t, "restore_files", map[string]any{"snapshot": before})
	assert.Equal(t, before, put["snapshot"])
	assert.Equal(t, float64(3), put["total"])
	assert.ElementsMatch(t, []any{
		map[string]any{"path": "calc.go", "state": "restored", "version": v(enginetest.CalcGo)},
		map[string]any{"path": "made.txt", "state": "removed", "version": "absent"},
		map[string]any{"path": "notes.txt", "state": "restored", "version": v("kept\n")},
	}, put["files"])
	assert.Equal(t, enginetest.CalcGo, f.onDisk(t, "calc.go"))
	assert.NoFileExists(t, filepath.Join(f.sp.Root, "made.txt"))
	assert.Equal(t, "kept\n", f.onDisk(t, "notes.txt"))
	// an edit after a restore is no drift: the restore was the tools' own change
	e := f.ok(t, "edit", map[string]any{"path": "calc.go", "edits": []any{map[string]any{"old": "a - b", "new": "a + b"}}})
	assert.NotEqual(t, true, e["drifted"])

	// and the restore can itself be undone
	undo := f.ok(t, "restore_files", map[string]any{"snapshot": put["before"]})
	assert.Equal(t, put["before"], undo["snapshot"])
	assert.FileExists(t, filepath.Join(f.sp.Root, "made.txt"))

	ref := f.refused(t, "restore_files", map[string]any{"snapshot": "s999"}, "not_found.snapshot")
	assert.Contains(t, ref.Next, "list the snapshots")
}

// A restore is refused while a process runs, naming it and the call that
// ends it. A command still running says its change is not known yet, and
// the wait for its end says what it changed.
func TestARestoreWaitsForProcessesAndAWaitSaysWhatChanged(t *testing.T) {
	ts := newTimers()
	f := newFixtureWith(t, toolset.Config{Timer: ts.timer}, func(f *enginetest.Fixture) {
		f.Config.After = ts.after
		f.Config.Snapshots = steady(engine.Snapshots{})
	})
	ctx := context.Background()
	call := f.async(t, ctx, "shell", map[string]any{"command": "echo early > early.txt; while [ ! -e go ]; do sleep 0.05; done; echo late > late.txt"})
	f.running(t, 1)
	ts.fire(t, "shell p1 bound")
	r := got(t, call)
	require.Nil(t, r.ref, "%+v", r.ref)
	assert.Equal(t, "running", r.result["state"])
	assert.Equal(t, contract.UnknownRunning, r.result["changed"], "not zero and not left out: not known yet")
	assert.NotEmpty(t, r.result["snapshot"])

	ref := f.refused(t, "restore_files", map[string]any{"snapshot": r.result["snapshot"]}, "conflict.process_running")
	assert.Contains(t, ref.Now, "p1")
	assert.Contains(t, ref.Next, "process_kill")

	ts.mark()
	wait := f.async(t, ctx, "process_wait", map[string]any{"process": "p1", "until": "exit"})
	f.touch(t, "go")
	w := got(t, wait)
	require.Nil(t, w.ref, "%+v", w.ref)
	assert.Equal(t, true, w.result["met"])
	assert.Equal(t, float64(3), w.result["changed"], "the two files it made and the one the test made to let it go")
	assert.Len(t, w.result["changed_files"], 3)
	assert.Equal(t, r.result["snapshot"], w.result["snapshot"])
}

// Past the guard a command runs with no snapshot, and its result says so
// and why, with the change unknown; workspace says the repository is past
// the guard.
func TestPastTheGuardACommandSaysItHasNoSnapshot(t *testing.T) {
	f := snapFixture(t, engine.Snapshots{Guard: time.Nanosecond})
	r := f.ok(t, "shell", map[string]any{"command": "echo x > x.txt"})
	assert.Equal(t, contract.ChangedUnknown, r["changed"])
	assert.Contains(t, r["no_snapshot"], "stopped at the guard")
	assert.NotContains(t, r, "snapshot")
	assert.NotContains(t, r, "changed_files")
	w := f.ok(t, "workspace", nil)
	assert.Equal(t, true, w["repositories"].([]any)[0].(map[string]any)["past_guard"])

	g := snapFixture(t, engine.Snapshots{Guard: time.Nanosecond, Refuse: true})
	ref := g.refused(t, "shell", map[string]any{"command": "echo x > x.txt"}, "unavailable.snapshot")
	assert.Contains(t, ref.Now, "the command was not run")
	assert.NoFileExists(t, filepath.Join(g.sp.Root, "x.txt"))
}

// changingGit answers every `add` of git's, once it is on, with what git
// says of a file that vanished as it read it: the files never stop
// changing.
type changingGit struct {
	next gitws.Runner
	on   atomic.Bool
}

func (r *changingGit) Run(ctx context.Context, c gitws.Cmd) (gitws.Result, error) {
	if r.on.Load() && gitSub(c.Args) == "add" {
		return gitws.Result{Exit: 128, Stderr: []byte("fatal: unable to stat 'out/.env.cache': No such file or directory\n")}, nil
	}
	return r.next.Run(ctx, c)
}

// gitSub is git's subcommand, past the -c flags.
func gitSub(args []string) string {
	for i := 0; i < len(args); i++ {
		if args[i] == "-c" {
			i++
			continue
		}
		return args[i]
	}
	return ""
}

func changingFixture(t *testing.T, s engine.Snapshots) (*fixture, *changingGit) {
	t.Helper()
	r := &changingGit{next: gitws.Exec{Path: enginetest.GitBin(t)}}
	f, _ := cmdFixture(t, func(f *enginetest.Fixture) {
		f.Config.Snapshots = steady(s)
		g, err := gitws.New(gitws.Options{Hidden: gitws.HidesNothing, Runner: r, Home: f.Home, Clock: f.Clock})
		require.NoError(t, err)
		f.Config.Git = g
	})
	return f, r
}

// A snapshot that cannot be taken because the files keep changing is never
// git's refusal of the caller's call: the command runs with none, and its
// result says why in the server's words, that what it changed is unknown,
// and how far back restore_files can go; workspace does not call the
// repository past the guard. Where the owner chose that a command does not
// run without one, it is refused saying the true reason and that a call
// shortly may succeed. A change with a check is made and its check run, as
// a command is (TestAChangeWithACheckRunsWithNoSnapshot). git_diff, the
// caller's own git call, is refused in the server's words and not git's.
func TestAChangingTreeIsSaidInTheServersWords(t *testing.T) {
	f, r := changingFixture(t, engine.Snapshots{})
	_, err := f.sp.Engine.SnapshotAtStart(context.Background())
	require.NoError(t, err)
	r.on.Store(true)
	res := f.ok(t, "shell", map[string]any{"command": "echo x > x.txt"})
	assert.Equal(t, contract.ChangedUnknown, res["changed"])
	assert.Equal(t, "the repository's files were changing while the snapshot was taken (a file vanished or was being written as git read it, at each of 5 tries), so none was taken; the files can be put back no further than the last snapshot, s1", res["no_snapshot"])
	assert.NotContains(t, res, "snapshot")
	w := f.ok(t, "workspace", nil)
	assert.Equal(t, false, w["repositories"].([]any)[0].(map[string]any)["past_guard"], "the next command tries again")

	ref := f.refused(t, "git_diff", nil, contract.CodeGit)
	assert.Equal(t, "the repository's files were changing while git read them: at each of 5 tries a file vanished or was being written as it was read", ref.Reason)
	assert.NotContains(t, ref.Now, ".env")
	assert.Equal(t, "call git_diff again shortly, when the files may have stopped changing; a command running in the background may be writing them (process_list)", ref.Next)

	ref = f.refused(t, "restore_files", map[string]any{"snapshot": "s1"}, contract.CodeNoSnapshotTaken)
	assert.Equal(t, "nothing was put back", ref.Now)
	assert.Equal(t, "call restore_files again shortly, when the files may have stopped changing", ref.Next)

	g, gr := changingFixture(t, engine.Snapshots{Refuse: true})
	gr.on.Store(true)
	ref = g.refused(t, "shell", map[string]any{"command": "echo x > x.txt"}, contract.CodeNoSnapshotTaken)
	assert.Contains(t, ref.Reason, "files were changing")
	assert.Equal(t, "the command was not run", ref.Now)
	assert.Equal(t, "call shell again shortly, when the files may have stopped changing; or ask the workspace's owner, who chose that a command does not run without a snapshot", ref.Next)
	assert.NoFileExists(t, filepath.Join(g.sp.Root, "x.txt"))
}

// noSnapshotTrees are the two ways a snapshot cannot be taken before a
// change with a check, each a workspace with the first snapshot taken or
// not, and the engine's words for why: the files changing at every try,
// and the repository past the guard (a guard of a nanosecond, which trips
// at once and waits on no real time).
func noSnapshotTrees(refuse, first bool) []struct {
	name, why string
	open      func(t *testing.T) *fixture
} {
	start := func(t *testing.T, f *fixture) {
		if first {
			_, err := f.sp.Engine.SnapshotAtStart(context.Background())
			require.NoError(t, err)
		}
	}
	return []struct {
		name, why string
		open      func(t *testing.T) *fixture
	}{
		{"the tree changing", "the repository's files were changing while the snapshot was taken (a file vanished or was being written as git read it, at each of 5 tries), so none was taken",
			func(t *testing.T) *fixture {
				f, r := changingFixture(t, engine.Snapshots{Refuse: refuse})
				start(t, f)
				r.on.Store(true)
				return f
			}},
		{"past the guard", "the last snapshot of this repository was stopped at the guard of 1ns, so commands run with no snapshot until one succeeds",
			func(t *testing.T) *fixture {
				f := snapFixture(t, engine.Snapshots{Guard: time.Nanosecond, Refuse: refuse})
				start(t, f)
				return f
			}},
	}
}

// Where no snapshot can be taken before a change with a check, the change
// is made and its check runs, for each changing tool: the receipt is what
// puts a failed check's change back, and the snapshot only an extra way
// back. Passed, the result's `check` says no snapshot was taken, why and
// how far back the files can be put, in the words shell's result has;
// failed, every file of the change is as it was before the call, and the
// refusal says no snapshot was taken and why, that what the check wrote
// outside the change's files stays, and how far back restore_files can go
// (the last snapshot, named, or none yet). A write of what the file holds,
// with a check, runs its check the same way.
func TestAChangeWithACheckRunsWithNoSnapshot(t *testing.T) {
	for _, first := range []bool{true, false} {
		for _, c := range noSnapshotTrees(false, first) {
			for _, name := range []string{"write", "edit", "patch", "change"} {
				t.Run(fmt.Sprintf("%s/%s/first snapshot %v", c.name, name, first), func(t *testing.T) {
					f := c.open(t)
					back, wider := "no snapshot has been taken, so the files cannot be put back", "restore_files cannot put it back: no snapshot has been taken yet"
					if first {
						back, wider = "the files can be put back no further than the last snapshot, s1", "restore_files can put the files back no further than the last snapshot, s1, taken "
					}
					ref := f.refused(t, name, checkArgs(name, map[string]any{"command": "echo by-the-check > calc.go; echo made > elsewhere.txt; exit 1"}), contract.CodeCheckFailed)
					assert.Equal(t, enginetest.CalcGo, readFile(t, f.sp.Root, "calc.go"), "the change's file put back exactly")
					assert.Equal(t, "made\n", readFile(t, f.sp.Root, "elsewhere.txt"), "what the check wrote elsewhere stays")
					assert.True(t, strings.HasPrefix(ref.Now, "the change was put back: every file it named is as it was before the call. No snapshot was taken before the change and its check: "+c.why+
						". What the check wrote outside the change's files stays and is not known, and "+wider), ref.Now)
					assert.NotContains(t, ref.Now, "cannot say")
					assert.NotContains(t, ref.Now, ".env", "no path of git's")

					res := f.ok(t, name, checkArgs(name, map[string]any{"command": "grep -c 'a + b' calc.go"}))
					assert.Equal(t, fixed, readFile(t, f.sp.Root, "calc.go"), "the change was made")
					check := res["check"].(map[string]any)
					assert.Equal(t, float64(0), check["exit"])
					assert.Equal(t, "1\n", check["output"])
					assert.NotContains(t, check, "snapshot")
					assert.Equal(t, c.why+"; "+back, check["no_snapshot"], "in the words shell's result has")
					sh := f.ok(t, "shell", map[string]any{"command": "true"})
					assert.Equal(t, sh["no_snapshot"], check["no_snapshot"], "the same words as a command's")
				})
			}
		}
	}
	for _, c := range noSnapshotTrees(false, true) {
		t.Run(c.name+"/a write of what the file holds", func(t *testing.T) {
			f := c.open(t)
			same := map[string]any{"path": "calc.go", "content": enginetest.CalcGo, "check": map[string]any{"command": "echo checked"}}
			res := f.ok(t, "write", same)
			assert.Equal(t, c.why+"; the files can be put back no further than the last snapshot, s1", res["check"].(map[string]any)["no_snapshot"])
			same["check"] = map[string]any{"command": "echo made > elsewhere.txt; exit 1"}
			ref := f.refused(t, "write", same, contract.CodeCheckFailed)
			assert.True(t, strings.HasPrefix(ref.Now, "the file already held this content, so this call changed nothing and there was nothing to put back. No snapshot was taken before the change and its check: "+c.why+
				". What the check wrote outside the change's files stays and is not known, and restore_files can put the files back no further than the last snapshot, s1, taken "), ref.Now)
			assert.Equal(t, enginetest.CalcGo, readFile(t, f.sp.Root, "calc.go"))
		})
	}
}

// Where the owner chose that a command does not run without a snapshot, a
// change with a check is refused with it, for each changing tool and a
// write of what the file holds, before anything is written: the file
// unchanged, no receipt begun, the check not run. The reason is the true
// one; `next` says to call again shortly only where the files were
// changing, that the change without its check needs no snapshot, and who
// chose.
func TestWhereACommandIsRefusedWithoutASnapshotSoIsAChangeWithACheck(t *testing.T) {
	for _, c := range noSnapshotTrees(true, true) {
		for _, name := range []string{"write", "edit", "patch", "change"} {
			t.Run(c.name+"/"+name, func(t *testing.T) {
				f := c.open(t)
				ref := f.refused(t, name, checkArgs(name, map[string]any{"command": "echo ran > ran.txt"}), contract.CodeNoSnapshotTaken)
				assert.Equal(t, "the change was not made and its check did not run, because no snapshot could be taken before it: "+c.why, ref.Reason)
				assert.Equal(t, "nothing was changed, and the check did not run", ref.Now)
				again := "call " + name + " again later, when a snapshot may succeed"
				if c.name == "the tree changing" {
					again = "call " + name + " again shortly, when the files may have stopped changing"
				}
				assert.Equal(t, again+"; or send the same change without check, which needs no snapshot; or ask the workspace's owner, who chose that a command, a check among them, does not run without a snapshot", ref.Next)
				assert.Equal(t, tool.RetryNo, ref.Retry)
				assert.Equal(t, enginetest.CalcGo, readFile(t, f.sp.Root, "calc.go"), "nothing was written")
				assert.NoFileExists(t, filepath.Join(f.sp.Root, "ran.txt"), "the check did not run")
				assert.Empty(t, f.receipts(t), "no receipt was begun")

				ref = f.refused(t, "write", map[string]any{"path": "calc.go", "content": enginetest.CalcGo, "check": map[string]any{"command": "echo ran > ran.txt"}}, contract.CodeNoSnapshotTaken)
				assert.Equal(t, "nothing was changed: the file already held this content, and the check did not run", ref.Now)
				assert.NoFileExists(t, filepath.Join(f.sp.Root, "ran.txt"))

				without := checkArgs(name, nil)
				delete(without, "check")
				f.ok(t, name, without)
				assert.Equal(t, fixed, readFile(t, f.sp.Root, "calc.go"), "the change without its check is made")
			})
		}
	}
}

// A put-back that fails after a failed check, where no snapshot was taken
// before the change and its check, names the latest snapshot there is as
// the wider way back, saying what it undoes and why no snapshot was taken
// before this change.
func TestANotPutBackWithNoSnapshotNamesTheLatest(t *testing.T) {
	var root string
	writes := 0
	f := newFixture(t, func(f *enginetest.Fixture) {
		f.Config.Snapshots = steady(engine.Snapshots{Guard: time.Nanosecond})
		f.Config.Disk = enginetest.FailingDisk{Fail: func(op, abs string) bool {
			if op == "write" && abs == filepath.Join(root, "calc.go") {
				writes++
				return writes > 1 // the change's write lands, its put-back does not
			}
			return false
		}}
	})
	root = f.sp.Root
	_, err := f.sp.Engine.SnapshotAtStart(context.Background())
	require.NoError(t, err)
	ref := f.refused(t, "write", checkArgs("write", map[string]any{"command": "exit 1"}), contract.CodeNotPutBack)
	assert.Equal(t, fixed, readFile(t, f.sp.Root, "calc.go"))
	assert.Contains(t, ref.Next, "; or, as the wider way back, restore_files with snapshot s1, the latest of the repository at . (which holds calc.go; the start, taken ")
	assert.True(t, strings.HasSuffix(ref.Next, "): it puts back every file of the repository as it was then, undoing everything changed since and not this change alone, since no snapshot could be taken before this change and its check: "+
		"the last snapshot of this repository was stopped at the guard of 1ns, so commands run with no snapshot until one succeeds; a path git ignores is in no snapshot"), ref.Next)
	assert.NotContains(t, ref.Next, "takes no snapshot unless it carries a check", "untrue of a change that carried one")
}

func readFile(t *testing.T, root, rel string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(root, rel))
	require.NoError(t, err)
	return string(b)
}
