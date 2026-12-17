package toolset_test

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/contract"
	"github.com/loaapp/workspace/engine"
	"github.com/loaapp/workspace/engine/enginetest"
	"github.com/loaapp/workspace/engine/fault"
	"github.com/loaapp/workspace/engine/files"
	"github.com/loaapp/workspace/tool"
	"github.com/loaapp/workspace/toolset"
)

// fixed is calc.go with its Add fixed.
var fixed = strings.Replace(enginetest.CalcGo, "a - b", "a + b", 1)

// checkArgs are a call of each changing tool that fixes calc.go, with a
// check.
func checkArgs(name string, check map[string]any) map[string]any {
	args := map[string]map[string]any{
		"write":  {"path": "calc.go", "content": fixed, "version": v(enginetest.CalcGo)},
		"edit":   {"path": "calc.go", "edits": []any{map[string]any{"old": "a - b", "new": "a + b"}}},
		"patch":  {"patch": "*** Begin Patch\n*** Update File: calc.go\n@@\n-func Add(a, b int) int { return a - b }\n+func Add(a, b int) int { return a + b }\n*** End Patch\n"},
		"change": {"operations": []any{map[string]any{"op": "write", "path": "calc.go", "content": fixed, "version": v(enginetest.CalcGo)}}},
	}[name]
	args["check"] = check
	return args
}

// receipts are the workspace's receipts.
func (f *fixture) receipts(t *testing.T) []string {
	t.Helper()
	rs, err := f.sp.State.ListReceipts(context.Background())
	require.NoError(t, err)
	var out []string
	for _, r := range rs {
		out = append(out, r.ID+" "+r.State)
	}
	return out
}

// Where shell is listed a change may carry a check, and workspace says so.
// A check that exits 0 lets the change be kept, for each changing tool: the
// result is the change's own and what the check came to, its process, its
// exit code and its output, and the check is a process process_output
// reads.
func TestACheckThatPassesKeepsTheChangeAndSaysWhatItRan(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"write", "edit", "patch", "change"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t, nil)
			assert.Equal(t, true, f.ok(t, "workspace", nil)["checks"])
			r := f.ok(t, name, checkArgs(name, map[string]any{"command": "grep -c 'a + b' calc.go"}))
			assert.Equal(t, fixed, f.onDisk(t, "calc.go"))
			assert.NotEmpty(t, r["receipt"])
			check, ok := r["check"].(map[string]any)
			require.True(t, ok, "%v", r)
			assert.Equal(t, float64(0), check["exit"])
			assert.Equal(t, "1\n", check["output"])
			assert.Equal(t, false, check["cut"])
			assert.Equal(t, float64(2), check["output_bytes"])
			out := f.ok(t, "process_output", map[string]any{"process": check["process"]})
			assert.Equal(t, "1\n", out["output"])
			list := f.ok(t, "process_list", map[string]any{"ended": true})
			assert.Len(t, list["processes"], 1, "the check is a process of the workspace, listed with those that ended")
		})
	}
}

// A check that exits non-zero, or is killed by a signal, is refused,
// conflict.check_failed, for each changing tool: the files are as they were
// before the call, the receipt put back, and the refusal says how the check
// ended, that the change was put back, and the check's output.
func TestACheckThatFailsIsRefusedAndTheChangePutBack(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"write", "edit", "patch", "change"} {
		// one workspace for a tool's two: each puts back what it changed
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t, nil)
			for i, c := range []struct{ command, reason string }{
				{"echo 'it failed'; exit 1", "exited with code 1"},
				{"echo 'it failed'; kill -9 $$", "was killed by signal 9 (killed), exit code 137"},
			} {
				ref := f.refused(t, name, checkArgs(name, map[string]any{"command": c.command}), contract.CodeCheckFailed)
				assert.Equal(t, enginetest.CalcGo, f.onDisk(t, "calc.go"))
				assert.Equal(t, "the check `"+c.command+"` "+c.reason, ref.Reason)
				assert.Contains(t, ref.Now, "the change was put back: every file it named is as it was before the call.")
				assert.Contains(t, ref.Now, "its output (10 bytes), as a JSON string: \"it failed\\n\"")
				assert.Equal(t, "correct the change so that the check passes, and send it again; or send "+name+" without check", ref.Next)
				assert.Equal(t, tool.RetryNo, ref.Retry)
				assert.Len(t, f.receipts(t), i+1)
				for _, r := range f.receipts(t) {
					assert.True(t, strings.HasSuffix(r, " put_back"), r)
				}
			}
		})
	}
}

// A check runs for at most its timeout: past it the check and what it
// started are killed, the change is put back and the refusal says so. A
// timeout past the most is refused before anything is written.
func TestACheckPastItsTimeoutIsRefusedAndTheChangePutBack(t *testing.T) {
	t.Parallel()
	f, ts := cmdFixture(t, nil)
	done := f.async(t, context.Background(), "write", checkArgs("write", map[string]any{"command": "echo waiting; sleep 1000", "timeout": 2}))
	ts.fireAfter(t, 2*time.Second)
	a := got(t, done)
	require.NotNil(t, a.ref, "%v", a.result)
	assert.Equal(t, contract.CodeCheckFailed, a.ref.Code)
	assert.Equal(t, "the check `echo waiting; sleep 1000` ran past its 2 seconds and was killed, with everything it started", a.ref.Reason)
	assert.Equal(t, enginetest.CalcGo, f.onDisk(t, "calc.go"))
	assert.Equal(t, "send write again with a check that ends within its timeout, at most 88 seconds; or send it without check and run the command with shell, which waits on a process", a.ref.Next)

	ref := f.refused(t, "write", checkArgs("write", map[string]any{"command": "true", "timeout": 89}), contract.CodeParams)
	assert.Equal(t, "check.timeout", ref.Details["field"])
	assert.Contains(t, ref.Reason, "past the most, 88")
	assert.Equal(t, []string{"r1 put_back"}, f.receipts(t), "the second was refused before a receipt was begun")
}

// A check the approval rule holds is refused before anything is written:
// the file's version unchanged and no receipt begun.
func TestACheckThatNeedsApprovalIsRefusedBeforeTheChange(t *testing.T) {
	t.Parallel()
	f := newFixture(t, nil)
	ref := f.refused(t, "write", checkArgs("write", map[string]any{"command": "rm -rf src"}), contract.CodeNeedsApproval)
	assert.Equal(t, "nothing was changed, and the check did not run: the command was not run", ref.Now)
	assert.Contains(t, ref.Next, "ask a person to approve this command")
	assert.Contains(t, ref.Next, "or call write again without check")
	assert.Equal(t, v(enginetest.CalcGo), f.ok(t, "stat", map[string]any{"path": "calc.go"})["version"])
	assert.Empty(t, f.receipts(t))
	rows, err := f.sp.Engine.ProcessRows(context.Background())
	require.NoError(t, err)
	assert.Empty(t, rows, "nothing ran")
}

// A check that rewrites or deletes one of the change's own files and fails
// leaves the file as it was before the call; what it wrote elsewhere stays,
// and where the workspace takes snapshots the refusal names it.
func TestAFailedCheckPutsBackTheChangesFilesAndLeavesTheRest(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ name, command string }{
		{"rewrote", "echo by-the-check > calc.go; echo made > elsewhere.txt; exit 1"},
		{"deleted", "rm calc.go; echo made > elsewhere.txt; exit 1"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := snapFixture(t, engine.Snapshots{})
			ref := f.refused(t, "write", checkArgs("write", map[string]any{"command": c.command}), contract.CodeCheckFailed)
			assert.Equal(t, enginetest.CalcGo, f.onDisk(t, "calc.go"))
			assert.Equal(t, "made\n", f.onDisk(t, "elsewhere.txt"))
			assert.Contains(t, ref.Now, "What the check wrote outside the change stays: 1 file, elsewhere.txt")
		})
	}
	// without snapshots what the check wrote is not known, and said so
	f := newFixture(t, nil)
	ref := f.refused(t, "write", checkArgs("write", map[string]any{"command": "echo made > elsewhere.txt; exit 1"}), contract.CodeCheckFailed)
	assert.Contains(t, ref.Now, "What the check wrote outside the change stays, and this workspace cannot say what it was")
	assert.Equal(t, "made\n", f.onDisk(t, "elsewhere.txt"))
}

// A change of several files, and a patch with a move into a directory it
// makes, whose checks fail: every path back, the directories the change made
// removed.
func TestAFailedCheckPutsBackEveryPathOfAChange(t *testing.T) {
	t.Parallel()
	f := newFixture(t, nil)
	f.write(t, "a.txt", "a\n")
	f.write(t, "b.txt", "b\n")
	f.refused(t, "change", map[string]any{"operations": []any{
		map[string]any{"op": "write", "path": "a.txt", "content": "A\n", "version": v("a\n")},
		map[string]any{"op": "move", "path": "b.txt", "to": "deep/b.txt", "version": v("b\n")},
		map[string]any{"op": "write", "path": "new/c.txt", "content": "c\n"},
	}, "check": map[string]any{"command": "test -f deep/b.txt && exit 1"}}, contract.CodeCheckFailed)
	f.refused(t, "patch", map[string]any{"patch": "*** Begin Patch\n*** Update File: a.txt\n*** Move to: moved/a.txt\n@@\n-a\n+A\n*** Delete File: b.txt\n*** End Patch\n",
		"check": map[string]any{"command": "exit 3"}}, contract.CodeCheckFailed)
	assert.Equal(t, "a\n", f.onDisk(t, "a.txt"))
	assert.Equal(t, "b\n", f.onDisk(t, "b.txt"))
	for _, dir := range []string{"deep", "new", "moved"} {
		assert.NoDirExists(t, filepath.Join(f.sp.Root, dir))
	}
	assert.ElementsMatch(t, []string{"r1 put_back", "r2 put_back"}, f.receipts(t))
}

// A put-back that fails after a failed check is conflict.not_put_back, which
// says the check failed too, and names the check's snapshot before the
// change as the wider way back: the latest is the one after the check, which
// holds the change.
func TestAFailedPutBackAfterAFailedCheckIsNotPutBack(t *testing.T) {
	t.Parallel()
	var root string
	writes := 0
	f := newFixture(t, func(f *enginetest.Fixture) {
		f.Config.Snapshots = steady(engine.Snapshots{})
		f.Config.Disk = enginetest.FailingDisk{Fail: func(op, abs string) bool {
			if op == "write" && abs == filepath.Join(root, "calc.go") {
				writes++
				return writes > 1 // the change's write lands, its put-back does not
			}
			return false
		}}
	})
	root = f.sp.Root
	ref := f.refused(t, "write", checkArgs("write", map[string]any{"command": "exit 1"}), contract.CodeNotPutBack)
	assert.Contains(t, ref.Reason, "the check `exit 1` exited with code 1; putting the change back failed too, and these paths are not as they were: calc.go")
	assert.Equal(t, fixed, f.onDisk(t, "calc.go"))
	rows, err := f.sp.Engine.ProcessRows(context.Background())
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Contains(t, ref.Next, "restore_files with snapshot "+rows[0].Snapshot+" of the repository at . (which holds calc.go)")
	assert.Contains(t, ref.Next, "before this change and its check")
}

// While a check runs it holds the change lock. A tool's call behind it waits
// its turn in the queue and, when its wait runs out, is refused busy saying
// that a change's check is running and for at most how many more seconds;
// a change the engine meets while an embedder's check holds the lock says
// the same.
func TestAChangeBehindACheckIsToldWhatHoldsIt(t *testing.T) {
	t.Parallel()
	f, ts := cmdFixture(t, nil)
	first := f.async(t, context.Background(), "write", checkArgs("write", map[string]any{"command": "while [ ! -e go ]; do sleep 0.05; done"}))
	select {
	case <-f.sp.Engine.CheckStarted():
	case <-time.After(20 * time.Second):
		t.Fatal("no check started")
	}
	second := f.async(t, context.Background(), "write", map[string]any{"path": "other.txt", "content": "other\n"})
	ts.fire(t, "write queue")
	a := got(t, second)
	require.NotNil(t, a.ref)
	assert.Equal(t, contract.CodeBusy, a.ref.Code)
	assert.Equal(t, "the call waited 30 seconds for the changes sent before it, the longest a call waits; a change's check (process p1) is running, and holds the lock on the workspace's files for at most 88 more seconds", a.ref.Reason)
	assert.Equal(t, "call write again, the same call, in 88 seconds or once that check has ended", a.ref.Next)
	assert.Equal(t, tool.RetryAfter(88), a.ref.Retry)
	assert.NoFileExists(t, filepath.Join(f.sp.Root, "other.txt"))
	f.touch(t, "go")
	require.Nil(t, got(t, first).ref)

	// an embedder's own change with a check holds the lock outside the queue
	tr, err := f.sp.Engine.Files()
	require.NoError(t, err)
	c, err := f.sp.Engine.NewCheck(context.Background(), engine.Call{}, engine.CheckCommand{Command: "while [ -e go ]; do sleep 0.05; done", Timeout: 40 * time.Second})
	require.NoError(t, err)
	defer c.Close()
	outside := make(chan error, 1)
	go func() {
		_, err := tr.Write(context.Background(), files.WriteArgs{Path: "embedder.txt", Content: "e\n", Check: c})
		outside <- err
	}()
	select {
	case <-f.sp.Engine.CheckStarted():
	case <-time.After(20 * time.Second):
		t.Fatal("no check started")
	}
	ref := f.refused(t, "write", map[string]any{"path": "other.txt", "content": "other\n"}, contract.CodeBusy)
	assert.Equal(t, "another change to the workspace's files is being made: a change's check (process p2) is running, and holds the lock on the workspace's files for at most 40 more seconds", ref.Reason)
	assert.Equal(t, "call write again, the same call, in 40 seconds or once that change's check has ended", ref.Next)
	assert.Equal(t, tool.RetryAfter(40), ref.Retry)
	require.NoError(t, os.Remove(filepath.Join(f.sp.Root, "go")))
	require.NoError(t, <-outside)
}

// A change sent again with its id after its check passed is answered from
// its receipt: the check is not run again, and the answer carries no
// `check`, which the receipt does not hold. One whose check failed made no
// change that is kept: sent again, the change and its check are made again.
func TestARepeatAfterACheckIsAnsweredFromTheReceipt(t *testing.T) {
	t.Parallel()
	f := newFixture(t, nil)
	args := checkArgs("write", map[string]any{"command": "echo ran >> ../ran.log"})
	first, _, repeated := f.callAs(t, "id-1", "write", args)
	require.NotNil(t, first)
	assert.False(t, repeated)
	assert.Contains(t, first, "check")
	again, _, repeated := f.callAs(t, "id-1", "write", args)
	require.NotNil(t, again)
	assert.True(t, repeated)
	assert.NotContains(t, again, "check")
	assert.Equal(t, first["receipt"], again["receipt"])
	rows, err := f.sp.Engine.ProcessRows(context.Background())
	require.NoError(t, err)
	assert.Len(t, rows, 1, "the check ran once")

	failing := checkArgs("edit", map[string]any{"command": "echo ran; exit 1"})
	failing["edits"] = []any{map[string]any{"old": "a + b", "new": "a * b"}}
	_, ref, _ := f.callAs(t, "id-2", "edit", failing)
	require.NotNil(t, ref)
	assert.Equal(t, contract.CodeCheckFailed, ref.Code)
	_, ref, repeated = f.callAs(t, "id-2", "edit", failing)
	require.NotNil(t, ref)
	assert.Equal(t, contract.CodeCheckFailed, ref.Code)
	assert.False(t, repeated)
	rows, err = f.sp.Engine.ProcessRows(context.Background())
	require.NoError(t, err)
	assert.Len(t, rows, 3, "the failed one's check ran again with its change")
}

// A check's output is bounded as shell's is: past 30,000 bytes a head and a
// tail, the part left out said with the call that reads it, in the result
// of a check that passed and in the refusal of one that failed.
func TestACheckOutputIsBoundedAsShells(t *testing.T) {
	t.Parallel()
	f := newFixture(t, nil)
	long := "head -c 40000 /dev/zero | tr '\\0' x"
	r := f.ok(t, "write", map[string]any{"path": "a.txt", "content": "a\n", "check": map[string]any{"command": long}})
	check := r["check"].(map[string]any)
	assert.Equal(t, true, check["cut"])
	assert.Equal(t, float64(40000), check["output_bytes"])
	assert.Equal(t, float64(15000), check["next_offset"])
	assert.Contains(t, check["output"], "bytes left out: read them with process_output {\"process\": \""+check["process"].(string)+"\", \"offset\": 15000}")
	ref := f.refused(t, "write", map[string]any{"path": "b.txt", "content": "b\n", "check": map[string]any{"command": long + "; exit 1"}}, contract.CodeCheckFailed)
	assert.Contains(t, ref.Now, "its output (40000 bytes), as a JSON string: ")
	assert.Contains(t, ref.Now, strconv.Quote("bytes left out: read them with process_output {\"process\": \"p2\", \"offset\": 15000}")[1:40])
	assert.Less(t, len(ref.Now), 32_000, "bounded")
}

// A check's output carries no exposed secret's value: it is redacted as
// shell's is, in a passed check's result and a failed one's refusal.
func TestACheckOutputHidesAnExposedSecret(t *testing.T) {
	t.Parallel()
	f := newFixture(t, func(f *enginetest.Fixture) {
		f.Policy.Env = map[string]string{"NPM_TOKEN": "secret:npm"}
		f.Config.IsSecretRef = func(v string) bool { return strings.HasPrefix(v, "secret:") }
		f.Config.Secrets = func(context.Context, string) (string, error) { return "tok-very-secret", nil }
	})
	r := f.ok(t, "write", map[string]any{"path": "a.txt", "content": "a\n", "check": map[string]any{"command": "echo token=$NPM_TOKEN"}})
	assert.Equal(t, "token=[NPM_TOKEN]\n", r["check"].(map[string]any)["output"])
	ref := f.refused(t, "write", map[string]any{"path": "b.txt", "content": "b\n", "check": map[string]any{"command": "echo token=$NPM_TOKEN; exit 1"}}, contract.CodeCheckFailed)
	assert.NotContains(t, ref.Now, "tok-very-secret")
	assert.Contains(t, ref.Now, "token=[NPM_TOKEN]")
	assert.NotContains(t, ref.Reason, "tok-very-secret")
}

// With a check, an edit's edits land all or none: one that does not match
// refuses the call before anything is written, and the check never runs.
func TestWithACheckAnEditsEditsLandAllOrNone(t *testing.T) {
	t.Parallel()
	f := newFixture(t, nil)
	ref := f.refused(t, "edit", map[string]any{"path": "calc.go", "edits": []any{
		map[string]any{"old": "a - b", "new": "a + b"},
		map[string]any{"old": "not in the file", "new": "x"},
	}, "check": map[string]any{"command": "true"}}, contract.CodeNoEditMatch)
	assert.Equal(t, "1 of the 2 edits did not apply, and with a check the edits land all or none, so the file is unchanged and the check did not run", ref.Reason)
	assert.Contains(t, ref.Now, "edit 2: old was not found")
	assert.Equal(t, enginetest.CalcGo, f.onDisk(t, "calc.go"))
	assert.Empty(t, f.receipts(t))
	rows, err := f.sp.Engine.ProcessRows(context.Background())
	require.NoError(t, err)
	assert.Empty(t, rows)
}

// A check that cannot start once the change is made puts the change back,
// and the refusal says nothing of it was kept.
func TestACheckThatCannotStartPutsTheChangeBack(t *testing.T) {
	t.Parallel()
	f := newFixture(t, func(f *enginetest.Fixture) { f.Config.Bash = "/nonexistent/bash" })
	ref := f.refused(t, "write", checkArgs("write", map[string]any{"command": "true"}), contract.CodeNoShell)
	assert.Equal(t, "the change was put back: nothing of it was kept, and the check did not run", ref.Now)
	assert.True(t, strings.HasPrefix(ref.Reason, "the check could not start once the change was made: "), ref.Reason)
	assert.Equal(t, enginetest.CalcGo, f.onDisk(t, "calc.go"))
}

// A write of the content the file already holds, with a check: the call
// asks that the file hold this and be checked, and it does, so the check is
// run, with nothing to put back. Passed, the result is the write's that
// changed nothing, with what the check came to; failed, it is refused,
// saying that the call changed nothing. Where the call also changes the
// file's mode it is a change like any other, put back when its check fails.
func TestAWriteOfWhatTheFileHoldsRunsItsCheck(t *testing.T) {
	t.Parallel()
	f := newFixture(t, nil)
	same := map[string]any{"path": "calc.go", "content": enginetest.CalcGo, "check": map[string]any{"command": "echo checked"}}
	r := f.ok(t, "write", same)
	assert.Equal(t, []any{map[string]any{"path": "calc.go", "before": v(enginetest.CalcGo), "after": v(enginetest.CalcGo)}}, r["files"])
	assert.NotContains(t, r, "receipt", "nothing was changed, so nothing was kept")
	check, ok := r["check"].(map[string]any)
	require.True(t, ok, "the check ran, and the result says so: %v", r)
	assert.Equal(t, float64(0), check["exit"])
	assert.Equal(t, "checked\n", check["output"])

	same["check"] = map[string]any{"command": "echo it failed; exit 1"}
	ref := f.refused(t, "write", same, contract.CodeCheckFailed)
	assert.True(t, strings.HasPrefix(ref.Now, "the file already held this content, so this call changed nothing and there was nothing to put back. "), ref.Now)
	assert.Contains(t, ref.Now, "\"it failed\\n\"")
	assert.Equal(t, enginetest.CalcGo, f.onDisk(t, "calc.go"))
	assert.Empty(t, f.receipts(t))

	// the mode as well: a change, and put back with its check
	same["executable"] = true
	f.refused(t, "write", same, contract.CodeCheckFailed)
	assert.Equal(t, false, f.ok(t, "stat", map[string]any{"path": "calc.go"})["executable"], "the mode was put back")
	assert.Equal(t, []string{"r1 put_back"}, f.receipts(t))
}

// An edit whose old matches only with quotes made plain, and whose new is
// the text the file holds there already: the edit is made and changes
// nothing. It goes the way of every change, so its check is run, and the
// result says what the check came to; a check that fails is refused as any
// change's is, with the file as it was. No check is said to have passed
// that did not run.
func TestAnEditThatChangesNothingRunsItsCheck(t *testing.T) {
	t.Parallel()
	f := newFixture(t, func(f *enginetest.Fixture) { f.Config.Snapshots = steady(engine.Snapshots{}) })
	const held = "say(“hi”)\n"
	f.write(t, "quote.txt", held)
	plain, typographic := `say("hi")`, "say(“hi”)"
	require.NotContains(t, held, plain, "old is found only with its quotes made plain")
	edit := func(check string) map[string]any {
		return map[string]any{"path": "quote.txt", "edits": []any{map[string]any{"old": plain, "new": typographic}},
			"check": map[string]any{"command": check}}
	}

	r := f.ok(t, "edit", edit("echo checked"))
	assert.Equal(t, held, f.onDisk(t, "quote.txt"))
	assert.Equal(t, []any{map[string]any{"path": "quote.txt", "before": v(held), "after": v(held)}}, r["files"])
	assert.Equal(t, []any{map[string]any{"status": files.EditApplied, "line": float64(1)}}, r["edits"])
	check, ok := r["check"].(map[string]any)
	require.True(t, ok, "the check ran, and the result says so: %v", r)
	assert.Equal(t, float64(0), check["exit"])
	assert.Equal(t, "checked\n", check["output"])
	out := f.ok(t, "process_output", map[string]any{"process": check["process"]})
	assert.Equal(t, "checked\n", out["output"], "the check is a process that ran")

	ref := f.refused(t, "edit", edit("echo it failed; exit 1"), contract.CodeCheckFailed)
	assert.Contains(t, ref.Now, "\"it failed\\n\"")
	assert.Equal(t, held, f.onDisk(t, "quote.txt"))
}

// An edit that the policy's check gate (coding.check.<lang>) rejects was
// refused before anything was written. The tools are not made over a policy
// that sets that check (toolset.New), so the failure is the engine's, said
// by the table: it reaches the caller as the contract's code, says the
// change was not made, and names no check process, which only a check the
// change carries has.
func TestAnEditTheCheckGateRejectedIsSaidAsNotMade(t *testing.T) {
	f := newFixture(t, nil)
	cfg := toolset.Config{Engine: f.sp.Engine}
	gate := fault.New(engine.CodeCheckFailed, "the check coding.check.go (\"gofmt -e\") rejected the edit, and a.go is unchanged").
		WithDetails(fault.Detail{Code: engine.DetailCheckApplied, Value: "no"})
	ref := toolset.Refuse(cfg, "edit", gate)
	assert.Equal(t, contract.CodeCheckFailed, ref.Code)
	assert.Equal(t, "the change was not made: the check rejected it before anything was written", ref.Now)
	assert.NotContains(t, ref.Now, "process")
	assert.NotContains(t, ref.Next, "without check")
	assert.Nil(t, ref.Details, "no check process")
	require.NoError(t, ref.Check())

	put := fault.New(engine.CodeCheckFailed, "the check exited with code 1").
		WithDetails(fault.Detail{Code: engine.DetailCheckApplied, Value: "put_back"})
	assert.Contains(t, toolset.Refuse(cfg, "edit", put).Now, "the change was put back")
}
