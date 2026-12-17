package engine_test

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/engine"
	"github.com/loaapp/workspace/engine/enginetest"
	"github.com/loaapp/workspace/engine/fault"
	"github.com/loaapp/workspace/engine/files"
	"github.com/loaapp/workspace/engine/state"
	statefiles "github.com/loaapp/workspace/engine/state/files"
)

// stopping is a state through which a test stops an engine where it says:
// onBegin runs once a receipt is begun, onCommit before one is committed;
// either may close the state beneath (as the death of the engine's process
// would) and answer an error.
type stopping struct {
	state.State
	mu       sync.Mutex
	onBegin  func() error
	onCommit func() error
}

func (s *stopping) BeginReceipt(ctx context.Context, c state.Change) (bool, error) {
	kept, err := s.State.BeginReceipt(ctx, c)
	s.mu.Lock()
	hook := s.onBegin
	s.mu.Unlock()
	if err == nil && hook != nil {
		return kept, hook()
	}
	return kept, err
}

func (s *stopping) CommitReceipt(ctx context.Context, id string, after []state.After) (state.Receipt, error) {
	s.mu.Lock()
	hook := s.onCommit
	s.mu.Unlock()
	if hook != nil {
		if err := hook(); err != nil {
			return state.Receipt{}, err
		}
	}
	return s.State.CommitReceipt(ctx, id, after)
}

// logBuffer is a log a test reads, safe for the engine's goroutines.
type logBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *logBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *logBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// stopped is a workspace whose engine keeps its state in files in dir,
// through a stopping state, with its log in log.
type stopped struct {
	f    *enginetest.Fixture
	sp   *enginetest.Space
	dir  string
	held *statefiles.State
	st   *stopping
	log  *logBuffer
}

func newStopped(t *testing.T) *stopped {
	t.Helper()
	s := &stopped{f: enginetest.NewFixture(t), dir: t.TempDir(), log: &logBuffer{}}
	s.f.Config.Logger = slog.New(slog.NewTextHandler(s.log, nil))
	var err error
	s.held, err = statefiles.Open(s.dir)
	require.NoError(t, err)
	s.st = &stopping{State: s.held}
	s.f.NewState = func(testing.TB) state.State { return s.st }
	s.sp, err = s.f.Open(t, "p.w1", enginetest.Open{})
	require.NoError(t, err)
	return s
}

// die closes the state beneath the engine, as the death of its process
// does: nothing more is written through it.
func (s *stopped) die() error {
	_ = s.held.Close()
	return errors.New("the engine's process died here")
}

// restart opens the state directory again and constructs a second engine
// over it and the same tree.
func (s *stopped) restart(t *testing.T) *enginetest.Space {
	t.Helper()
	held, err := statefiles.Open(s.dir)
	require.NoError(t, err)
	s.held = held
	t.Cleanup(func() { _ = held.Close() })
	sp, err := s.f.RestartWith(t, "p.w1", held)
	require.NoError(t, err)
	s.sp = sp
	return sp
}

// image is every file of the tree but git's, by its path, and its content.
func image(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	require.NoError(t, filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		require.NoError(t, err)
		if d.Name() == ".git" {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		b, err := os.ReadFile(p)
		require.NoError(t, err)
		rel, _ := filepath.Rel(root, p)
		out[filepath.ToSlash(rel)] = string(b)
		return nil
	}))
	return out
}

// lay puts the tree as img has it: what a stop left on the disk.
func lay(t *testing.T, root string, img map[string]string) {
	t.Helper()
	for rel := range image(t, root) {
		if _, ok := img[rel]; !ok {
			require.NoError(t, os.Remove(filepath.Join(root, rel)))
		}
	}
	for rel, c := range img {
		p := filepath.Join(root, rel)
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
		require.NoError(t, os.WriteFile(p, []byte(c), 0o644))
	}
}

// threeFiles is the change the recovery tests cut short: an update, an add
// into a directory the change makes, and a delete.
const threeFiles = "*** Begin Patch\n*** Update File: a.txt\n@@\n-a\n+A\n*** Add File: new/b.txt\n+b\n*** Delete File: c.txt\n*** End Patch\n"

// cutShort makes threeFiles and stops the engine where hook says, and
// answers the tree as it was before the change and as it was after every
// write.
func (s *stopped) cutShort(t *testing.T, at string) (before, after map[string]string) {
	t.Helper()
	root := s.sp.Root
	require.NoError(t, os.WriteFile(filepath.Join(root, "a.txt"), []byte("a\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(root, "c.txt"), []byte("c\n"), 0o644))
	before = image(t, root)
	switch at {
	case "begin":
		s.st.onBegin = s.die
	case "commit":
		s.st.onCommit = func() error { after = image(t, root); return s.die() }
	}
	tr, err := s.sp.Engine.Files()
	require.NoError(t, err)
	_, err = tr.Patch(context.Background(), files.PatchArgs{Patch: threeFiles})
	require.Error(t, err)
	return before, after
}

func receiptOf(t *testing.T, st state.State, id string) state.Receipt {
	t.Helper()
	r, err := st.GetReceipt(context.Background(), id)
	require.NoError(t, err)
	return r
}

// A stop after the receipt is begun and before a file is written: every
// path is as it was, and the second engine resolves the receipt put back,
// touching nothing.
func TestAStopAfterTheBeginIsPutBackWithNothingToDo(t *testing.T) {
	s := newStopped(t)
	before, _ := s.cutShort(t, "begin")
	assert.Equal(t, before, image(t, s.sp.Root), "nothing was written")
	sp := s.restart(t)
	assert.Equal(t, before, image(t, sp.Root))
	assert.Equal(t, state.PutBack, receiptOf(t, s.held, "r1").State)
}

// A stop part way through a change of several files: those written are put
// back, those not reached are as they were.
func TestAStopPartWayIsPutBack(t *testing.T) {
	s := newStopped(t)
	before, after := s.cutShort(t, "commit")
	// the stop came after the first write and before the second
	mid := map[string]string{}
	for k, v := range before {
		mid[k] = v
	}
	mid["a.txt"] = after["a.txt"]
	require.Equal(t, "A\n", mid["a.txt"])
	lay(t, s.sp.Root, mid)

	sp := s.restart(t)
	assert.Equal(t, before, image(t, sp.Root))
	assert.Equal(t, state.PutBack, receiptOf(t, s.held, "r1").State)
	assert.Contains(t, s.log.String(), "was put back")
	assert.Contains(t, s.log.String(), "receipt=r1")
}

// A stop after every write and before the commit: every path is as the
// change left it, and each is put back: the update's content, the add
// removed, the delete's file there again.
func TestAStopBeforeTheCommitIsPutBack(t *testing.T) {
	s := newStopped(t)
	before, after := s.cutShort(t, "commit")
	assert.Equal(t, map[string]string{"a.txt": "A\n", "new/b.txt": "b\n", "calc.go": before["calc.go"]}, after)
	lay(t, s.sp.Root, after)

	sp := s.restart(t)
	assert.Equal(t, before, image(t, sp.Root))
	assert.Equal(t, state.PutBack, receiptOf(t, s.held, "r1").State)
	// the directory the change made for the new file stays, empty: the
	// receipt does not say the change made it
	assert.DirExists(t, filepath.Join(sp.Root, "new"))
	// the receipts' ids go on from those the state keeps
	tr, err := sp.Engine.Files()
	require.NoError(t, err)
	w, err := tr.Write(context.Background(), files.WriteArgs{Path: "d.txt", Content: "d\n"})
	require.NoError(t, err)
	assert.Equal(t, "r2", w.Receipt.ID)
}

// Something else wrote a path of the change between the stop and the start:
// none of the change's files is touched, the receipt is let go, and the log
// names the receipt and the path, never what a file holds.
func TestAThirdWriteLetsTheChangeGoAndTouchesNothing(t *testing.T) {
	s := newStopped(t)
	_, after := s.cutShort(t, "commit")
	left := map[string]string{}
	for k, v := range after {
		left[k] = v
	}
	left["a.txt"] = "a command's secret line\n"
	lay(t, s.sp.Root, left)

	sp := s.restart(t)
	assert.Equal(t, left, image(t, sp.Root), "nothing was touched: not a.txt, not the add, not the delete")
	assert.Equal(t, state.Abandoned, receiptOf(t, s.held, "r1").State)
	log := s.log.String()
	assert.Contains(t, log, "receipt=r1")
	assert.Contains(t, log, "a.txt")
	assert.NotContains(t, log, "secret line")
	assert.NotContains(t, log, "A\\n")
}

// Recovery run again finds nothing to do.
func TestRecoveryTwiceDoesNothingTheSecondTime(t *testing.T) {
	s := newStopped(t)
	before, after := s.cutShort(t, "commit")
	lay(t, s.sp.Root, after)
	s.restart(t)
	require.Equal(t, before, image(t, s.sp.Root))

	// a file the first recovery put back is changed, as work goes on
	require.NoError(t, os.WriteFile(filepath.Join(s.sp.Root, "a.txt"), []byte("later\n"), 0o644))
	require.NoError(t, s.held.Close())
	s.log.mu.Lock()
	s.log.b.Reset()
	s.log.mu.Unlock()
	sp := s.restart(t)
	assert.Equal(t, "later\n", image(t, sp.Root)["a.txt"])
	assert.NotContains(t, s.log.String(), "cut short")
	unfinished, err := s.held.UnfinishedReceipts(context.Background())
	require.NoError(t, err)
	assert.Empty(t, unfinished)
}

// A change through the engine keeps its receipt in the engine's state, its
// call's id on it; the same call again is answered from it and nothing is
// done twice.
func TestAChangeKeepsItsReceiptAndARepeatIsAnsweredFromIt(t *testing.T) {
	f := newGitFixture(t)
	require.Nil(t, call(t, f, "open", map[string]any{}).Error)
	sp := f.Space("p.w1")
	w := f.do(t, "p.w1", "call-1", "write", map[string]any{"path": "notes.txt", "content": "one\n"})
	require.Nil(t, w.Error)
	r, ok, err := sp.State.ReceiptByCall(context.Background(), "call-1")
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, "r1", r.ID)
	assert.Equal(t, state.Committed, r.State)
	assert.Equal(t, []state.ReceiptFile{{Path: "notes.txt", Before: state.Absent, Intended: files.Hash([]byte("one\n")), After: files.Hash([]byte("one\n"))}}, r.Files)

	// the file is removed by something else; the same call again does not
	// write it a second time
	require.NoError(t, os.Remove(filepath.Join(sp.Root, "notes.txt")))
	again := f.do(t, "p.w1", "call-1", "write", map[string]any{"path": "notes.txt", "content": "one\n"})
	require.Nil(t, again.Error)
	assert.Contains(t, again.text(t), "a repeated call")
	assert.Equal(t, files.Hash([]byte("one\n")), again.State.Shown["notes.txt"])
	assert.NoFileExists(t, filepath.Join(sp.Root, "notes.txt"))
	all, err := sp.State.ListReceipts(context.Background())
	require.NoError(t, err)
	assert.Len(t, all, 1)

	patch := f.do(t, "p.w1", "call-2", "patch", map[string]any{"patch": "*** Begin Patch\n*** Add File: p.txt\n+p\n*** End Patch\n"})
	require.Nil(t, patch.Error)
	again = f.do(t, "p.w1", "call-2", "patch", map[string]any{"patch": "*** Begin Patch\n*** Add File: p.txt\n+p\n*** End Patch\n"})
	require.Nil(t, again.Error, "%+v", again.Error)
	assert.Contains(t, again.text(t), "applied already (a repeated call)")
}

// While the change lock is held (withChange, as a check will hold it) a
// change is refused at once, unavailable.busy and retryable.
func TestAChangeWhileTheLockIsHeldIsBusy(t *testing.T) {
	f := newGitFixture(t)
	require.Nil(t, call(t, f, "open", map[string]any{}).Error)
	e := f.Space("p.w1").Engine
	err := engine.WithChange(e, func(held *files.Tree) error {
		// to an embedder's Do it is a retryable failure, which its step
		// tries again, as it does any retryable unavailable
		_, err := e.Method(context.Background(), engine.Call{ID: "busy-1"}, engine.OpWrite, mustRaw(map[string]any{"path": "x.txt", "content": "x\n"}))
		assert.True(t, fault.HasCode(err, files.CodeBusy), "%v", err)
		other, err := e.Files()
		require.NoError(t, err)
		_, err = other.Write(context.Background(), files.WriteArgs{Path: "x.txt", Content: "x\n"})
		assert.True(t, fault.HasCode(err, files.CodeBusy))
		assert.True(t, fault.IsRetryable(err))
		// the holder's own tree makes its change under the lock it holds
		_, err = held.Write(context.Background(), files.WriteArgs{Path: "y.txt", Content: "y\n"})
		return err
	})
	require.NoError(t, err)
	assert.FileExists(t, filepath.Join(f.Space("p.w1").Root, "y.txt"))
	assert.NoFileExists(t, filepath.Join(f.Space("p.w1").Root, "x.txt"))
	require.Nil(t, call(t, f, "write", map[string]any{"path": "x.txt", "content": "x\n"}).Error, "the lock given back")
}

// A change whose put-back fails says which paths are not as they were, in
// the engine's own words, and its receipt is let go.
func TestAFailedPutBackIsSaidAndItsReceiptLetGo(t *testing.T) {
	f := newGitFixture(t)
	var root string
	f.Config.Disk = enginetest.FailingDisk{Fail: func(op, abs string) bool {
		if abs == filepath.Join(root, "b.txt") {
			return true
		}
		b, _ := os.ReadFile(filepath.Join(root, "a.txt"))
		return op == "write" && abs == filepath.Join(root, "a.txt") && string(b) == "A\n"
	}}
	require.Nil(t, call(t, f, "open", map[string]any{}).Error)
	sp := f.Space("p.w1")
	root = sp.Root
	require.NoError(t, os.WriteFile(filepath.Join(root, "a.txt"), []byte("a\n"), 0o644))
	tr, err := sp.Engine.Files()
	require.NoError(t, err)
	_, err = tr.Patch(context.Background(), files.PatchArgs{Patch: "*** Begin Patch\n*** Update File: a.txt\n@@\n-a\n+A\n*** Add File: b.txt\n+b\n*** End Patch\n"})
	require.Error(t, err)
	assert.Equal(t, []string{"a.txt"}, files.NotPutBack(err))
	assert.Contains(t, fault.As(err).Reason, "these paths are not as they were: a.txt")
	assert.ErrorIs(t, err, enginetest.ErrDisk)
	assert.Equal(t, state.Abandoned, receiptOf(t, sp.State, "r1").State)
	assert.True(t, strings.HasPrefix(fault.CodeOf(err), "unavailable"))
}

// A checkout rewrites the tree, so it is made under the change lock: while
// another holds it, it is refused at once, and the tree is not moved.
func TestACheckoutWhileTheLockIsHeldIsBusy(t *testing.T) {
	f := newGitFixture(t)
	open := call(t, f, "open", map[string]any{})
	require.Nil(t, open.Error)
	e := f.Space("p.w1").Engine
	require.NoError(t, os.WriteFile(filepath.Join(f.Space("p.w1").Root, "wip.txt"), []byte("wip\n"), 0o644))
	require.NoError(t, engine.WithChange(e, func(*files.Tree) error {
		_, err := e.Method(context.Background(), engine.Call{ID: "co-1"}, engine.OpCheckout, mustRaw(map[string]any{"ref": open.State.Head}))
		assert.True(t, fault.HasCode(err, files.CodeBusy), "%v", err)
		return nil
	}))
	assert.FileExists(t, filepath.Join(f.Space("p.w1").Root, "wip.txt"), "the tree was not moved")
	co := call(t, f, "checkout", map[string]any{"ref": open.State.Head})
	require.Nil(t, co.Error, "the lock given back: %+v", co.Error)
}

// Restore puts files back under the change lock: while another holds it,
// it is refused at once.
func TestARestoreWhileTheLockIsHeldIsBusy(t *testing.T) {
	f := newGitFixture(t)
	f.Config.Snapshots = &engine.Snapshots{}
	require.Nil(t, call(t, f, "open", map[string]any{}).Error)
	e := f.Space("p.w1").Engine
	require.NoError(t, engine.WithChange(e, func(*files.Tree) error {
		_, err := e.Restore(context.Background(), "")
		assert.True(t, fault.HasCode(err, files.CodeBusy), "%v", err)
		return nil
	}))
}
