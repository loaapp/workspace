package files

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/engine/fault"
	"github.com/loaapp/workspace/engine/state"
)

// journal is a Journal for the tests of this package: the change lock, and
// receipts in memory, with what each change recorded kept to be looked at.
// onBegin, when set, runs inside Begin, after the change was verified and
// before a file is written; failBegin and failCommit make those fail.
type journal struct {
	lock sync.Mutex

	mu         sync.Mutex
	n          int
	begun      map[string]begun
	committed  map[string][]state.After
	resolved   map[string]string
	made       map[string]state.Receipt
	onBegin    func()
	failBegin  error
	failCommit error
	commitCtx  error
}

type begun struct {
	call, asked string
	files       []beforeSeen
}

// beforeSeen is a state.Before with its content read.
type beforeSeen struct {
	Path, Version, Intended string
	Mode                    os.FileMode
	Content                 string
}

func newJournal() *journal {
	return &journal{begun: map[string]begun{}, committed: map[string][]state.After{}, resolved: map[string]string{}, made: map[string]state.Receipt{}}
}

func (j *journal) Hold() (func(), error) {
	if !j.lock.TryLock() {
		return nil, Busy()
	}
	return j.lock.Unlock, nil
}

func (j *journal) Made(_ context.Context, call string) (state.Receipt, bool, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	r, ok := j.made[call]
	return r, ok, nil
}

func (j *journal) Begin(_ context.Context, call, asked string, files []state.Before) (string, bool, error) {
	j.mu.Lock()
	fail, hook := j.failBegin, j.onBegin
	j.mu.Unlock()
	if fail != nil {
		return "", false, fail
	}
	b := begun{call: call, asked: asked}
	for _, f := range files {
		seen := beforeSeen{Path: f.Path, Version: f.Version, Intended: f.Intended, Mode: f.Mode}
		if f.Content != nil {
			raw, err := io.ReadAll(f.Content)
			if err != nil {
				return "", false, err
			}
			seen.Content = string(raw)
		}
		b.files = append(b.files, seen)
	}
	j.mu.Lock()
	j.n++
	id := fmt.Sprintf("r%d", j.n)
	j.begun[id] = b
	j.mu.Unlock()
	if hook != nil {
		hook()
	}
	return id, true, nil
}

func (j *journal) Commit(ctx context.Context, id string, after []state.After) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.commitCtx = ctx.Err()
	if j.failCommit != nil {
		return j.failCommit
	}
	j.committed[id] = after
	return nil
}

func (j *journal) Resolve(_ context.Context, id, how string) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.resolved[id] = how
	return nil
}

func journalTree(t *testing.T, o Options) (*Tree, string, *journal) {
	t.Helper()
	j := newJournal()
	o.Journal = j
	tr, root := newTree(t, o)
	return tr, root, j
}

// A write is a change: its receipt begun with the path as it was before and
// what the change means to leave it at, then committed with its version
// after; the result carries the receipt.
func TestAWriteBeginsAndCommitsItsReceipt(t *testing.T) {
	tr, root, j := journalTree(t, Options{})
	require.NoError(t, os.Chmod(put(t, root, "a.sh", "echo a\n"), 0o755))

	r, err := tr.Write(bg, WriteArgs{Path: "a.sh", Content: "echo A\n", Shown: Hash([]byte("echo a\n")), Call: "c1"})
	require.NoError(t, err)
	assert.Equal(t, Receipt{ID: "r1", Kept: true}, r.Receipt)
	assert.Equal(t, begun{call: "c1", files: []beforeSeen{{Path: "a.sh", Version: Hash([]byte("echo a\n")), Intended: Hash([]byte("echo A\n")), Mode: 0o755, Content: "echo a\n"}}}, j.begun["r1"])
	assert.Equal(t, []state.After{{Path: "a.sh", Version: Hash([]byte("echo A\n"))}}, j.committed["r1"])
	assert.NoError(t, j.commitCtx)

	// a new file was absent, and has no content before
	r, err = tr.Write(bg, WriteArgs{Path: "new/b.txt", Content: "b\n"})
	require.NoError(t, err)
	assert.Equal(t, "r2", r.Receipt.ID)
	assert.Equal(t, []beforeSeen{{Path: "new/b.txt", Version: state.Absent, Intended: Hash([]byte("b\n"))}}, j.begun["r2"].files)
}

// Every change of the Tree's has its receipt: an edit, several edits, a
// patch across files, a delete and a move, which says where the file went.
func TestEveryChangeHasItsReceipt(t *testing.T) {
	tr, root, j := journalTree(t, Options{})
	put(t, root, "a.txt", "one\ntwo\n")
	put(t, root, "b.txt", "bee\n")
	put(t, root, "c.txt", "sea\n")

	e, err := tr.Edit(bg, EditArgs{Path: "a.txt", Old: "one", New: "ONE", Shown: Hash([]byte("one\ntwo\n"))})
	require.NoError(t, err)
	assert.Equal(t, "r1", e.Receipt.ID)
	m, err := tr.MultiEdit(bg, MultiEditArgs{Path: "a.txt", Edits: []EditItem{{Old: "two", New: "TWO"}}, Shown: e.After})
	require.NoError(t, err)
	assert.Equal(t, "r2", m.Receipt.ID)
	assert.Equal(t, []state.After{{Path: "a.txt", Version: Hash([]byte("ONE\nTWO\n"))}}, j.committed["r2"])

	p, err := tr.Patch(bg, PatchArgs{Patch: "*** Begin Patch\n*** Update File: b.txt\n@@\n-bee\n+BEE\n*** Add File: d.txt\n+dee\n*** End Patch\n"})
	require.NoError(t, err)
	assert.Equal(t, "r3", p.Receipt.ID)
	assert.ElementsMatch(t, []state.After{{Path: "b.txt", Version: Hash([]byte("BEE\n"))}, {Path: "d.txt", Version: Hash([]byte("dee\n"))}}, j.committed["r3"])

	d, err := tr.Delete(bg, DeleteArgs{Path: "c.txt", Shown: Hash([]byte("sea\n"))})
	require.NoError(t, err)
	assert.Equal(t, "r4", d.Receipt.ID)
	assert.Equal(t, []beforeSeen{{Path: "c.txt", Version: Hash([]byte("sea\n")), Intended: state.Absent, Mode: 0o644, Content: "sea\n"}}, j.begun["r4"].files)
	assert.Equal(t, []state.After{{Path: "c.txt", Version: state.Absent}}, j.committed["r4"])

	mv, err := tr.Move(bg, MoveArgs{Path: "d.txt", To: "sub/d.txt", Shown: Hash([]byte("dee\n"))})
	require.NoError(t, err)
	assert.Equal(t, "r5", mv.Receipt.ID)
	assert.Equal(t, []beforeSeen{
		{Path: "d.txt", Version: Hash([]byte("dee\n")), Intended: state.Absent, Mode: 0o644, Content: "dee\n"},
		{Path: "sub/d.txt", Version: state.Absent, Intended: Hash([]byte("dee\n"))},
	}, j.begun["r5"].files)
	assert.Equal(t, []state.After{{Path: "d.txt", Version: state.Absent, MovedTo: "sub/d.txt"}, {Path: "sub/d.txt", Version: Hash([]byte("dee\n"))}}, j.committed["r5"])

	// a patch's move is a move on its receipt too, its content changed or
	// not: the path it left says where the file went
	pm, err := tr.Patch(bg, PatchArgs{Patch: "*** Begin Patch\n*** Update File: sub/d.txt\n*** Move to: e.txt\n@@\n-dee\n+DEE\n*** Update File: b.txt\n*** Move to: f.txt\n*** End Patch\n"})
	require.NoError(t, err)
	assert.Equal(t, "r6", pm.Receipt.ID)
	assert.ElementsMatch(t, []state.After{
		{Path: "sub/d.txt", Version: state.Absent, MovedTo: "e.txt"}, {Path: "e.txt", Version: Hash([]byte("DEE\n"))},
		{Path: "b.txt", Version: state.Absent, MovedTo: "f.txt"}, {Path: "f.txt", Version: Hash([]byte("BEE\n"))},
	}, j.committed["r6"])
	assert.Empty(t, j.resolved)
}

// While a change holds the lock another is refused at once, unavailable.busy,
// and changes nothing; a read is not held by the lock.
func TestAChangeWhileAnotherHoldsTheLockIsBusy(t *testing.T) {
	tr, root, j := journalTree(t, Options{})
	put(t, root, "a.txt", "a\n")
	h := Hash([]byte("a\n"))
	release, err := j.Hold()
	require.NoError(t, err)

	for name, change := range map[string]func() error{
		"write": func() error { _, err := tr.Write(bg, WriteArgs{Path: "a.txt", Content: "A\n", Shown: h}); return err },
		"edit":  func() error { _, err := tr.Edit(bg, EditArgs{Path: "a.txt", Old: "a", New: "A", Shown: h}); return err },
		"multiedit": func() error {
			_, err := tr.MultiEdit(bg, MultiEditArgs{Path: "a.txt", Edits: []EditItem{{Old: "a", New: "A"}}, Shown: h})
			return err
		},
		"patch": func() error {
			_, err := tr.Patch(bg, PatchArgs{Patch: "*** Begin Patch\n*** Update File: a.txt\n@@\n-a\n+A\n*** End Patch\n"})
			return err
		},
		"delete":     func() error { _, err := tr.Delete(bg, DeleteArgs{Path: "a.txt", Shown: h}); return err },
		"move":       func() error { _, err := tr.Move(bg, MoveArgs{Path: "a.txt", To: "b.txt", Shown: h}); return err },
		"executable": func() error { _, err := tr.SetExecutable(bg, "a.txt", true); return err },
	} {
		de := requireCode(t, change(), CodeBusy)
		assert.True(t, de.Retryable, name)
		assert.Contains(t, de.Reason, "another change", name)
	}
	assert.Equal(t, "a\n", content(t, root, "a.txt"))
	assert.NoFileExists(t, filepath.Join(root, "b.txt"))
	assert.Empty(t, j.begun)
	_, err = tr.Read(bg, ReadArgs{Path: "a.txt"})
	assert.NoError(t, err, "a read takes no lock")

	release()
	_, err = tr.Write(bg, WriteArgs{Path: "a.txt", Content: "A\n", Shown: h})
	assert.NoError(t, err, "the lock given back, the change is made")
}

// The gap piece 1 found: a file that appears at a move's destination
// between the move's verification and its rename. Another change of the
// engine's cannot come there, for it is refused busy; and something outside
// the engine that writes there (a command) is not replaced: the move is
// refused, conflict.exists, and the file it wrote keeps its content.
func TestNothingComesBetweenAMovesVerificationAndItsRename(t *testing.T) {
	tr, root, j := journalTree(t, Options{})
	put(t, root, "a.txt", "a\n")
	h := Hash([]byte("a\n"))

	var during error
	tried := false
	j.onBegin = func() {
		if !tried {
			tried = true
			_, during = tr.Write(bg, WriteArgs{Path: "b.txt", Content: "the engine's\n"})
		}
	}
	_, err := tr.Move(bg, MoveArgs{Path: "a.txt", To: "b.txt", Shown: h})
	require.NoError(t, err)
	requireCode(t, during, CodeBusy)
	assert.Equal(t, "a\n", content(t, root, "b.txt"))

	// a command's write at the destination, after the verification
	put(t, root, "c.txt", "c\n")
	j.onBegin = func() { put(t, root, "d.txt", "the command's\n") }
	_, err = tr.Move(bg, MoveArgs{Path: "c.txt", To: "d.txt", Shown: Hash([]byte("c\n"))})
	de := requireCode(t, err, CodeExists)
	assert.Contains(t, de.Reason, "something was put at d.txt while the change was being made")
	assert.Equal(t, "the command's\n", content(t, root, "d.txt"))
	assert.Equal(t, "c\n", content(t, root, "c.txt"), "the move was put back")
	assert.Equal(t, state.PutBack, j.resolved["r2"])
}

// A create, a patch's add and a patch's move never replace a file that
// appeared at their path after they were verified.
func TestACreateDoesNotReplaceWhatAppeared(t *testing.T) {
	tr, root, j := journalTree(t, Options{})
	j.onBegin = func() { put(t, root, "n.txt", "the command's\n") }
	_, err := tr.Write(bg, WriteArgs{Path: "n.txt", Content: "mine\n"})
	requireCode(t, err, CodeExists)
	assert.Equal(t, "the command's\n", content(t, root, "n.txt"))

	put(t, root, "m.txt", "m\n")
	j.onBegin = func() { put(t, root, "added.txt", "the command's\n"); put(t, root, "moved.txt", "the command's\n") }
	_, err = tr.Patch(bg, PatchArgs{Patch: "*** Begin Patch\n*** Add File: added.txt\n+mine\n*** End Patch\n"})
	requireCode(t, err, CodeExists)
	assert.Equal(t, "the command's\n", content(t, root, "added.txt"))
	require.NoError(t, os.Remove(filepath.Join(root, "moved.txt")))
	_, err = tr.Patch(bg, PatchArgs{Patch: "*** Begin Patch\n*** Update File: m.txt\n*** Move to: moved.txt\n@@\n-m\n+M\n*** End Patch\n"})
	requireCode(t, err, CodeExists)
	assert.Equal(t, "the command's\n", content(t, root, "moved.txt"))
	assert.Equal(t, "m\n", content(t, root, "m.txt"))
}

// An overwrite of a file something outside the engine wrote after the
// verification read it (a check's command, here) is refused, and the file
// keeps what was written.
func TestAnOverwriteOfAFileThatChangedSinceItWasVerifiedIsRefused(t *testing.T) {
	var root string
	check := func(ctx context.Context, command, language, abs, path string) (bool, string, error) {
		put(t, root, "a.go", "package changed\n")
		return true, "", nil
	}
	tr, r, j := journalTree(t, Options{Checks: map[string]string{"go": "gofmt -l"}, Check: check})
	root = r
	put(t, root, "a.go", "package a\n")
	_, err := tr.Edit(bg, EditArgs{Path: "a.go", Old: "package a", New: "package b", Shown: Hash([]byte("package a\n"))})
	de := requireCode(t, err, "conflict.stale_read")
	assert.Contains(t, de.Reason, "changed while the change was being made")
	assert.Equal(t, "package changed\n", content(t, root, "a.go"))
	assert.Empty(t, j.begun, "nothing was begun")
}

// A failure while the change is applied puts back what it did and resolves
// the receipt put back; one whose put-back fails too resolves it abandoned
// and names the paths that are not as they were.
func TestAFailedChangeResolvesItsReceipt(t *testing.T) {
	var fail func(kind, abs string) bool
	tr, root, j := journalTree(t, Options{Disk: failing{fail: func(kind, abs string) bool { return fail != nil && fail(kind, abs) }}})
	put(t, root, "a.txt", "a\n")
	patch := "*** Begin Patch\n*** Update File: a.txt\n@@\n-a\n+A\n*** Add File: blocked/y.txt\n+y\n*** End Patch\n"
	// the add's directory becomes a file once the patch is verified
	j.onBegin = func() { put(t, root, "blocked", "a command's\n") }
	_, err := tr.Patch(bg, PatchArgs{Patch: patch})
	requireCode(t, err, "unavailable")
	assert.Empty(t, NotPutBack(err))
	assert.True(t, PutBackWhole(err), "the failure says the change was put back whole")
	assert.Equal(t, "a\n", content(t, root, "a.txt"))
	assert.Equal(t, "a command's\n", content(t, root, "blocked"), "what the command put in the change's way is not the change's to remove")
	assert.Equal(t, state.PutBack, j.resolved["r1"])
	assert.Empty(t, j.committed)

	// a put-back that fails too: the add fails, and so does writing a.txt
	// back
	require.NoError(t, os.Remove(filepath.Join(root, "blocked")))
	j.onBegin = nil
	a := filepath.Join(root, "a.txt")
	fail = func(kind, abs string) bool {
		if abs == filepath.Join(root, "blocked", "y.txt") {
			return true
		}
		b, _ := os.ReadFile(a)
		return kind == "write" && abs == a && string(b) == "A\n"
	}
	_, err = tr.Patch(bg, PatchArgs{Patch: patch})
	de := requireCode(t, err, "unavailable")
	assert.Contains(t, de.Reason, "these paths are not as they were: a.txt")
	assert.Equal(t, []string{"a.txt"}, NotPutBack(err))
	assert.False(t, PutBackWhole(err))
	assert.Equal(t, state.Abandoned, j.resolved["r2"])
	assert.Equal(t, "A\n", content(t, root, "a.txt"))
}

// A put-back leaves a path something else wrote after the change wrote it:
// nothing of the change is there.
func TestAPutBackLeavesWhatSomethingElseWrote(t *testing.T) {
	var fail func(kind, abs string) bool
	tr, root, _ := journalTree(t, Options{Disk: failing{fail: func(kind, abs string) bool { return fail != nil && fail(kind, abs) }}})
	put(t, root, "a.txt", "a\n")
	put(t, root, "b.txt", "b\n")
	fail = func(kind, abs string) bool {
		if abs != filepath.Join(root, "b.txt") {
			return false
		}
		put(t, root, "a.txt", "a command's\n") // after the change wrote a.txt
		return true
	}
	_, err := tr.Patch(bg, PatchArgs{Patch: "*** Begin Patch\n*** Update File: a.txt\n@@\n-a\n+A\n*** Update File: b.txt\n@@\n-b\n+B\n*** End Patch\n"})
	requireCode(t, err, "unavailable")
	assert.Equal(t, "a command's\n", content(t, root, "a.txt"))
	assert.Equal(t, "b\n", content(t, root, "b.txt"))
}

// A begin that fails writes nothing; a commit that fails puts back the
// change it made, so that the caller, told it failed, is told the truth.
func TestAChangeThatCannotBeRecordedIsNotMade(t *testing.T) {
	tr, root, j := journalTree(t, Options{})
	put(t, root, "a.txt", "a\n")
	h := Hash([]byte("a\n"))
	stopped := errors.New("the state cannot be written")

	j.failBegin = stopped
	_, err := tr.Write(bg, WriteArgs{Path: "a.txt", Content: "A\n", Shown: h})
	assert.ErrorIs(t, err, stopped)
	assert.Equal(t, "a\n", content(t, root, "a.txt"))

	j.failBegin, j.failCommit = nil, stopped
	_, err = tr.Patch(bg, PatchArgs{Patch: "*** Begin Patch\n*** Update File: a.txt\n@@\n-a\n+A\n*** Add File: sub/b.txt\n+b\n*** End Patch\n"})
	assert.ErrorIs(t, err, stopped)
	assert.Equal(t, "a\n", content(t, root, "a.txt"))
	assert.NoDirExists(t, filepath.Join(root, "sub"), "the directory it made is gone again")
	assert.Equal(t, state.PutBack, j.resolved["r1"])
}

// A change once begun goes to its end though its caller went away.
func TestABegunChangeOutlivesItsCaller(t *testing.T) {
	tr, root, j := journalTree(t, Options{})
	ctx, cancel := context.WithCancel(bg)
	j.onBegin = cancel
	_, err := tr.Write(ctx, WriteArgs{Path: "a.txt", Content: "a\n"})
	require.NoError(t, err)
	assert.NoError(t, j.commitCtx)
	assert.Equal(t, "a\n", content(t, root, "a.txt"))
	assert.Contains(t, j.committed, "r1")
}

// A call whose id made a change already is answered with its receipt, and
// nothing is done again.
func TestACallThatMadeAChangeIsNotMadeAgain(t *testing.T) {
	tr, root, j := journalTree(t, Options{})
	j.made["c1"] = state.Receipt{ID: "r9", Call: "c1", State: state.Committed}
	_, err := tr.Write(bg, WriteArgs{Path: "a.txt", Content: "a\n", Call: "c1"})
	var rep *Repeated
	require.ErrorAs(t, err, &rep)
	assert.Equal(t, "r9", rep.Receipt.ID)
	assert.NoFileExists(t, filepath.Join(root, "a.txt"))
	_, err = tr.Write(bg, WriteArgs{Path: "a.txt", Content: "a\n", Call: "c2"})
	assert.NoError(t, err)
}

// An id names one call with its arguments: the same id with the same hash
// of what was asked is answered with its receipt; with another hash it is
// refused, and nothing is done; a receipt that keeps no hash is refused to
// a call that gives one, and a call that gives none is answered by its id
// alone. The hash is begun with the receipt.
func TestAnIdNamesOneCallWithItsArguments(t *testing.T) {
	tr, root, j := journalTree(t, Options{})
	j.made["c1"] = state.Receipt{ID: "r9", Call: "c1", Asked: "sha256:one", State: state.Committed}
	j.made["old"] = state.Receipt{ID: "r8", Call: "old", State: state.Committed}
	var rep *Repeated
	_, err := tr.Write(bg, WriteArgs{Path: "a.txt", Content: "a\n", Call: "c1", Asked: "sha256:one"})
	require.ErrorAs(t, err, &rep, "the same call")
	var other *OtherCall
	_, err = tr.Write(bg, WriteArgs{Path: "a.txt", Content: "b\n", Call: "c1", Asked: "sha256:two"})
	require.ErrorAs(t, err, &other, "another call under the same id")
	assert.Equal(t, "r9", other.Receipt.ID)
	assert.True(t, fault.HasCode(err, CodeOtherCall), "a fault to a caller that reads faults: %v", err)
	assert.Contains(t, err.Error(), "nothing was changed")
	_, err = tr.Delete(bg, DeleteArgs{Path: "a.txt", Shown: "x", Call: "old", Asked: "sha256:three"})
	require.ErrorAs(t, err, &other, "a receipt with no hash cannot be told to be this call")
	assert.Contains(t, err.Error(), "before receipts kept what a call asked")
	_, err = tr.Write(bg, WriteArgs{Path: "a.txt", Content: "b\n", Call: "old"})
	require.ErrorAs(t, err, &rep, "no hash given: the id alone answers")
	assert.NoFileExists(t, filepath.Join(root, "a.txt"))

	_, err = tr.Write(bg, WriteArgs{Path: "a.txt", Content: "a\n", Call: "c2", Asked: "sha256:four"})
	require.NoError(t, err)
	assert.Equal(t, begun{call: "c2", asked: "sha256:four", files: []beforeSeen{{Path: "a.txt", Version: absent, Intended: Hash([]byte("a\n"))}}}, j.begun["r1"])
}

// Asked is the same for two spellings of the same arguments, and differs
// for other arguments or another tool.
func TestAskedIsOfTheArgumentsDecoded(t *testing.T) {
	type args struct {
		Path    string         `json:"path"`
		Version string         `json:"version"`
		Meta    map[string]any `json:"meta"`
	}
	decode := func(raw string) args {
		var a args
		require.NoError(t, json.Unmarshal([]byte(raw), &a))
		return a
	}
	one, err := Asked("write", decode(`{"path": "a", "meta": {"x": 1, "y": 2}}`))
	require.NoError(t, err)
	two, err := Asked("write", decode(`{"meta":{"y":2.0,"x":1},"version":"","path":"a"}`))
	require.NoError(t, err)
	assert.Equal(t, one, two, "the same arguments, spelled two ways")
	three, _ := Asked("write", decode(`{"path": "b", "meta": {"x": 1, "y": 2}}`))
	assert.NotEqual(t, one, three)
	four, _ := Asked("edit", decode(`{"path": "a", "meta": {"x": 1, "y": 2}}`))
	assert.NotEqual(t, one, four, "another tool")
}

// MultiEdit's Require holds the edit to a version, under the lock.
func TestMultiEditIsHeldToTheVersionItRequires(t *testing.T) {
	tr, root, _ := journalTree(t, Options{})
	put(t, root, "a.txt", "a\n")
	_, err := tr.MultiEdit(bg, MultiEditArgs{Path: "a.txt", Edits: []EditItem{{Old: "a", New: "A"}}, Shown: "-", Require: Hash([]byte("b\n"))})
	requireCode(t, err, "conflict.stale_read")
	assert.Equal(t, "a\n", content(t, root, "a.txt"))
	_, err = tr.MultiEdit(bg, MultiEditArgs{Path: "a.txt", Edits: []EditItem{{Old: "a", New: "A"}}, Shown: "-", Require: Hash([]byte("a\n"))})
	assert.NoError(t, err)
}
