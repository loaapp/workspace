package engine_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/engine"
	"github.com/loaapp/workspace/engine/enginetest"
	"github.com/loaapp/workspace/engine/fault"
	"github.com/loaapp/workspace/engine/sandbox"
	"github.com/loaapp/workspace/engine/state"
	statefiles "github.com/loaapp/workspace/engine/state/files"
	"github.com/loaapp/workspace/engine/state/memory"
)

// bare is the least an engine is built over: a root, a state, a clock, ids
// and a short directory of its own.
func bare(t *testing.T) engine.Config {
	t.Helper()
	return engine.Config{Root: enginetest.RealDir(t), State: memory.New(), Clock: enginetest.NewClock(enginetest.T0), IDs: enginetest.NewIDs("id"),
		Runtime: enginetest.ShortDir(t)}
}

// An engine is one workspace's, built from its config alone. A state, a
// clock and ids are required; the root is a directory that is there; the
// short directory is named; and a policy that is not valid is refused
// before anything runs under it. It has its own operations from the start.
func TestTheEngineIsBuiltFromItsConfig(t *testing.T) {
	ctx := context.Background()
	_, err := engine.New(ctx, engine.Config{})
	require.Error(t, err)
	assert.True(t, fault.HasCode(err, "internal"), "%v", err)

	for name, change := range map[string]func(*engine.Config){
		"a root that is not absolute": func(c *engine.Config) { c.Root = "relative/root" },
		"a root that is not there":    func(c *engine.Config) { c.Root = filepath.Join(c.Root, "nope") },
		"a root that is a file": func(c *engine.Config) {
			c.Root = filepath.Join(c.Root, "f")
			require.NoError(t, os.WriteFile(c.Root, nil, 0o644))
		},
		"no short directory":                func(c *engine.Config) { c.Runtime = "" },
		"a directory too long for a socket": func(c *engine.Config) { c.Runtime = filepath.Join(c.Runtime, strings.Repeat("r", 100)) },
		"a policy that is not valid":        func(c *engine.Config) { c.Policy.Sandbox = "chroot" },
		"a policy's reserved variable":      func(c *engine.Config) { c.Policy.Env = map[string]string{"PATH": "/evil"} },
	} {
		c := bare(t)
		change(&c)
		_, err := engine.New(ctx, c)
		require.Error(t, err, name)
		assert.True(t, fault.HasCode(err, "req.invalid"), "%s: %v", name, err)
	}

	e, err := engine.New(ctx, bare(t))
	require.NoError(t, err)
	for _, op := range engine.Operations() {
		assert.True(t, e.Handles(op), op)
	}
	assert.False(t, e.Handles("browser"), "an operation of a caller's is not the engine's until it is registered")
}

// A caller adds an operation beside the engine's own: Do performs it as it
// performs the engine's, and the method's reply carries its result or its
// refusal as any operation's does.
func TestACallerRegistersAnOperation(t *testing.T) {
	ctx := context.Background()
	e, err := engine.New(ctx, bare(t))
	require.NoError(t, err)
	call := engine.Call{ID: "c1"}

	_, err = e.Do(ctx, call, "lint", nil)
	require.Error(t, err)
	assert.True(t, fault.HasCode(err, "req.invalid"), "an operation nobody registered is refused: %v", err)

	var got engine.Call
	e.Register("lint", func(_ context.Context, c engine.Call, args json.RawMessage) (engine.Reply, error) {
		got = c
		if string(args) == `{"fail":true}` {
			return engine.Reply{}, fault.Invalid("lint takes no fail")
		}
		return engine.Reply{Result: json.RawMessage(`{"root":"` + e.Root() + `"}`)}, nil
	})
	assert.True(t, e.Handles("lint"))
	r, err := e.Do(ctx, call, "lint", nil)
	require.NoError(t, err)
	assert.JSONEq(t, `{"root":"`+e.Root()+`"}`, string(r.Result))
	assert.Equal(t, call, got, "the handler is handed the call as Do was")

	raw, err := e.Method(ctx, call, "lint", json.RawMessage(`{"fail":true}`))
	require.NoError(t, err, "an operation's refusal is a reply, never the method's error")
	var reply engine.Reply
	require.NoError(t, json.Unmarshal(raw, &reply))
	require.NotNil(t, reply.Error)
	assert.Equal(t, "req.invalid.params", reply.Error.Code)
}

// Without git the operations that need it are refused with the reason the
// embedder gave, as a reply.
func TestWithoutGitTheGitOperationsAreRefusedWithTheReason(t *testing.T) {
	ctx := context.Background()
	c := bare(t)
	c.GitMissing = "git is not on this machine's PATH"
	e, err := engine.New(ctx, c)
	require.NoError(t, err)
	for _, op := range []string{engine.OpStatus, engine.OpLog, engine.OpCommit, engine.OpPush, engine.OpRead} {
		raw, err := e.Method(ctx, engine.Call{ID: "c1"}, op, json.RawMessage(`{"path":"x","message":"m"}`))
		require.NoError(t, err, op)
		var reply engine.Reply
		require.NoError(t, json.Unmarshal(raw, &reply))
		require.NotNil(t, reply.Error, op)
		assert.Equal(t, engine.CodeGitUnavailable, reply.Error.Code, op)
		assert.Contains(t, reply.Error.Reason, "PATH", op)
	}
	_, err = e.Standing(ctx)
	assert.True(t, fault.HasCode(err, engine.CodeGitUnavailable), "%v", err)
}

// A checkpoint commits a dirty tree as the author the engine was given, and
// it is an operation the embedder asks for: Close makes none, and does
// nothing to a tree that is dirty. After Close every operation is refused
// with one code, and a Close made again does nothing.
func TestCheckpointIsAskedForAndCloseMakesNone(t *testing.T) {
	ctx := context.Background()
	f := newGitFixture(t)
	f.Config.Author.Name, f.Config.Author.Email = "A session of somebody's", "somebody@embedder.invalid"
	sp, err := f.open(t, "p.a1", openInput{})
	require.NoError(t, err)
	e := sp.Engine

	clean := f.do(t, "p.a1", "c0", "checkpoint", map[string]any{"reason": "the end of a turn"})
	require.Nil(t, clean.Error)
	assert.Contains(t, clean.text(t), "clean")
	assert.Equal(t, sp.Placed.Head, enginetest.Git(t, sp.Root, "rev-parse", "HEAD"), "a clean tree makes no commit")

	require.NoError(t, os.WriteFile(filepath.Join(sp.Root, "wip.txt"), []byte("half\n"), 0o644))
	cp := f.do(t, "p.a1", "c1", "checkpoint", map[string]any{"reason": "the end of a turn"})
	require.Nil(t, cp.Error, "%+v", cp.Error)
	assert.Equal(t, "coding.checkpoint", cp.Fact.Kind)
	head := enginetest.Git(t, sp.Root, "rev-parse", "HEAD")
	assert.Equal(t, head, cp.str(t, "hash"), "the checkpoint is the head")
	assert.NotEqual(t, sp.Placed.Head, head)
	assert.Equal(t, sp.Branch, cp.str(t, "branch"))
	assert.Contains(t, enginetest.Git(t, sp.Root, "log", "-1", "--format=%s"), "the end of a turn")
	assert.Equal(t, "A session of somebody's <somebody@embedder.invalid>", enginetest.Git(t, sp.Root, "log", "-1", "--format=%an <%ae>"))

	require.NoError(t, os.WriteFile(filepath.Join(sp.Root, "late.txt"), []byte("late\n"), 0o644))
	require.NoError(t, e.Close(ctx, "the session closed"))
	assert.Equal(t, head, enginetest.Git(t, sp.Root, "rev-parse", "HEAD"), "Close made no commit")
	b, err := os.ReadFile(filepath.Join(sp.Root, "late.txt"))
	require.NoError(t, err, "and left the dirty tree as it was")
	assert.Equal(t, "late\n", string(b))
	assert.True(t, sp.StateClosed(), "Close closed the state, which gives its lock back")
	_, err = os.Stat(filepath.Join(sp.Config.Runtime, "t"))
	assert.True(t, os.IsNotExist(err), "what the engine made in its short directory went with it")

	require.NoError(t, e.Close(ctx, "the session closed"), "a close made again")
	_, err = e.Do(ctx, engine.Call{ID: "c2"}, engine.OpStatus, nil)
	assert.True(t, fault.HasCode(err, engine.CodeClosed), "%v", err)
	for name, r := range map[string]reply{
		"an operation": f.do(t, "p.a1", "c3", "read", map[string]any{"path": "calc.go"}),
		"a checkpoint": f.do(t, "p.a1", "c4", "checkpoint", nil),
		"a command":    f.do(t, "p.a1", "c5", "shell", map[string]any{"command": "true"}),
	} {
		require.NotNil(t, r.Error, name)
		assert.Equal(t, engine.CodeClosed, r.Error.Code, name)
	}
	_, err = e.Standing(ctx)
	assert.True(t, fault.HasCode(err, engine.CodeClosed), "%v", err)
	_, _, err = e.Command(ctx, []string{"/usr/bin/true"}, "")
	assert.True(t, fault.HasCode(err, engine.CodeClosed), "a caller's own command: %v", err)
	assert.NoError(t, e.Watch(ctx), "a tick after the close does nothing")
}

// Standing is where a workspace stands, for an embedder to answer an open
// with beside its own record: the branch it was given, the head, whether
// the tree is dirty, and the sandbox or why there is none.
func TestStandingSaysWhereTheWorkspaceStands(t *testing.T) {
	ctx := context.Background()
	f := newGitFixture(t)
	f.Config.Sandbox = sandbox.NewNode(nil, []string{sandbox.None}, nil)
	f.Policy.Sandbox = sandbox.None
	sp, err := f.open(t, "p.a1", openInput{Branch: "work/mine"})
	require.NoError(t, err)
	st, err := sp.Engine.Standing(ctx)
	require.NoError(t, err)
	assert.Equal(t, engine.Standing{Branch: "work/mine", Head: sp.Placed.Head, Sandbox: sandbox.None}, st)
	require.NoError(t, os.WriteFile(filepath.Join(sp.Root, "wip.txt"), []byte("x\n"), 0o644))
	st, err = sp.Engine.Standing(ctx)
	require.NoError(t, err)
	assert.True(t, st.Dirty)
}

// A workspace beside a clone a person has: its branch is in their clone
// already, so a push is theirs, and the engine says so and pushes nothing.
// A fork is a tree at a commit its origin made, with an engine of its own.
func TestALocalWorkspaceAndAFork(t *testing.T) {
	ctx := context.Background()
	f := newGitFixture(t)
	f.local = filepath.Join(f.Roots, "mine")
	enginetest.Git(t, f.Roots, "clone", f.Remote, f.local)
	sp, err := f.open(t, "p.l1", openInput{Local: true})
	require.NoError(t, err)
	st, err := sp.Engine.Standing(ctx)
	require.NoError(t, err)
	assert.True(t, st.Local)
	require.NoError(t, os.WriteFile(filepath.Join(sp.Root, "a.txt"), []byte("a\n"), 0o644))
	commit := f.do(t, "p.l1", "c1", "commit", map[string]any{"message": "a"})
	require.Nil(t, commit.Error, "%+v", commit.Error)
	push := f.do(t, "p.l1", "c2", "push", nil)
	require.Nil(t, push.Error, "%+v", push.Error)
	assert.Contains(t, push.text(t), "push it with your own git")
	assert.Nil(t, push.Fact, "nothing was pushed")
	assert.Equal(t, commit.State.Head, enginetest.Git(t, f.local, "rev-parse", "refs/heads/"+sp.Branch), "the branch is in the person's clone")
	assert.NotContains(t, enginetest.Git(t, f.Remote, "branch", "--list"), sp.Branch, "and not on the remote")

	fork, err := f.Fork(t, "p.l1", "p.l2", sp.Placed.Head)
	require.NoError(t, err)
	fst, err := fork.Engine.Standing(ctx)
	require.NoError(t, err)
	assert.Equal(t, sp.Placed.Head, fst.Head, "the fork starts where the origin stood")
	_, err = os.Stat(filepath.Join(fork.Root, "a.txt"))
	assert.True(t, os.IsNotExist(err), "nothing the origin did after")
	status := f.do(t, "p.l2", "c3", "status", nil)
	require.Nil(t, status.Error, "%+v", status.Error)
}

// A workspace that was given no branch of its own pushes nothing: the
// engine does not push whatever branch the tree happens to be on.
func TestAWorkspaceGivenNoBranchPushesNothing(t *testing.T) {
	ctx := context.Background()
	f := newGitFixture(t)
	sp, err := f.open(t, "p.a1", openInput{})
	require.NoError(t, err)
	c := sp.Config
	c.Branch, c.State, c.Runtime = "", memory.New(), enginetest.ShortDir(t)
	e, err := engine.New(ctx, c)
	require.NoError(t, err)
	defer e.Close(ctx, "")
	_, err = e.Do(ctx, engine.Call{ID: "c1"}, engine.OpPush, nil)
	assert.True(t, fault.HasCode(err, engine.CodePushRefused), "%v", err)
	st, err := e.Standing(ctx)
	require.NoError(t, err)
	assert.Equal(t, sp.Branch, st.Branch, "the branch is what git says the tree is on")
}

// The state as files: an engine holds its directory's lock while it lives,
// so a second engine on the same workspace is refused plainly; Close gives
// the lock back, and what the engine recorded is there for the next. A
// directory says whether it records a running process without being opened.
func TestTheStateDirectoryIsLockedReleasedAndPeeked(t *testing.T) {
	ctx := context.Background()
	f := newProcFixture(t)
	openShell(t, f.shellFixture, "p.seed", sandbox.None)
	seed := f.Space("p.seed")
	dir := filepath.Join(enginetest.RealDir(t), "state")
	assert.Equal(t, engine.Peek{}, engine.PeekRunning(dir), "a directory that is not there records nothing")

	st, err := statefiles.Open(dir)
	require.NoError(t, err)
	c := seed.Config
	c.State, c.Runtime, c.Events = st, enginetest.ShortDir(t), nil
	e, err := engine.New(ctx, c)
	require.NoError(t, err)
	assert.Equal(t, engine.Peek{}, engine.PeekRunning(dir), "an engine with no process")

	_, err = statefiles.Open(dir)
	require.Error(t, err, "a second engine's state on the same directory")
	assert.True(t, fault.HasCode(err, state.CodeLocked), "%v", err)

	done := make(chan json.RawMessage, 1)
	go func() {
		raw, _ := e.Method(ctx, engine.Call{ID: "bg-1"}, engine.OpShell, mustRaw(map[string]any{"command": "sleep 60", "background": true}))
		done <- raw
	}()
	f.ts.fire(t, time.Second)
	var started reply
	require.NoError(t, json.Unmarshal(<-done, &started))
	require.Nil(t, started.Error, "%+v", started.Error)
	assert.Equal(t, engine.Peek{Running: true}, engine.PeekRunning(dir), "read while the engine holds the lock")

	require.NoError(t, e.Close(ctx, "the workspace was let go"))
	assert.Equal(t, engine.Peek{}, engine.PeekRunning(dir), "its processes ended with it")
	again, err := statefiles.Open(dir)
	require.NoError(t, err, "the lock went with the close")
	defer again.Close()
	rows, err := again.ListProcesses(ctx)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, engine.ProcessKilled, rows[0].State)
	assert.Equal(t, "the workspace was let go", rows[0].Reason)
	assert.Equal(t, "bg-1", rows[0].Call, "the process carries the id of the call that made it")
	gone(t, rows[0].PID)

	// what it cannot say, it says it cannot, with the reason
	newer := filepath.Join(enginetest.RealDir(t), "newer")
	require.NoError(t, os.MkdirAll(newer, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(newer, "version"), []byte("999\n"), 0o644))
	p := engine.PeekRunning(newer)
	assert.True(t, p.Unknown)
	assert.Contains(t, p.Reason, "999")
	assert.False(t, p.Running)
	require.NoError(t, again.Close())
	require.NoError(t, os.WriteFile(filepath.Join(dir, "processes", rows[0].ID, "meta.json"), []byte("{half"), 0o644))
	p = engine.PeekRunning(dir)
	assert.True(t, p.Unknown, "a record that does not read")
	assert.True(t, strings.Contains(p.Reason, rows[0].ID), p.Reason)
}
