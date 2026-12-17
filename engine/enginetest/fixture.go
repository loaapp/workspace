package enginetest

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/loaapp/workspace/engine"
	"github.com/loaapp/workspace/engine/gitws"
	"github.com/loaapp/workspace/engine/state"
	"github.com/loaapp/workspace/engine/state/memory"
)

// T0 is the time a Fixture's clock stands at when it is made.
var T0 = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

// Fixture is what an embedder is to the engine, for a test: a git over a
// home, a bare remote, and as many workspaces of that remote as the test
// opens, each placed by gitws.Place and each with an engine of its own over
// a state in memory. What an embedder decides (where a tree goes, what its
// branch is called, the policy) the fixture decides, plainly.
type Fixture struct {
	Clock *Clock
	Git   *gitws.Git
	// Home is the git's home (the mirrors, and the trees the fixture
	// places); Remote the bare remote; Roots a directory a local clone may
	// be under.
	Home   string
	Remote string
	Roots  string
	// Config is what every engine the fixture makes is built over. A test
	// changes it before it opens a workspace. Root, State, Policy, Branch,
	// Local and Runtime are set at each open, and Clock, IDs, Git, Author and
	// Hidden when the test left them empty.
	Config engine.Config
	// Policy is the policy the next workspace opens under.
	Policy engine.Policy
	// NewState, when set, makes the state the next workspace's engine is
	// given (a files state over a directory of the test's, to restart over
	// with RestartWith). Nil: a state in memory.
	NewState func(t testing.TB) state.State

	mu     sync.Mutex
	spaces map[string]*Space
	ids    *IDs
}

// heldState is the state an engine of the fixture is given: a state in
// memory that stays readable after the engine closed it, so that a test
// reads what the engine left, as an embedder reads a state directory it
// opens again. Closed says whether the engine closed it.
type heldState struct {
	state.State
	mu     sync.Mutex
	closed bool
}

func (h *heldState) Close() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.closed = true
	return nil
}

// StateClosed says the workspace's engine closed its state.
func (sp *Space) StateClosed() bool {
	h := sp.State.(*heldState)
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.closed
}

// Space is one workspace of a Fixture: where its repository was placed, its
// engine and the state the engine was given.
type Space struct {
	Engine *engine.Engine
	// State is the engine's state, in memory. It stays readable after the
	// engine's Close (StateClosed says the engine closed it).
	State  state.State
	Placed gitws.Placement
	// Root is the work tree (Placed.Tree); Branch its branch.
	Root   string
	Branch string
	// Config is what Engine was built over.
	Config engine.Config
}

// NewFixture makes a fixture with a real git, a bare remote holding calc.go,
// and no workspace yet.
func NewFixture(t testing.TB) *Fixture {
	t.Helper()
	home, roots := RealDir(t), RealDir(t)
	clock := NewClock(T0)
	g, err := gitws.New(gitws.Options{Hidden: gitws.HidesNothing, Runner: gitws.Exec{Path: GitBin(t)}, Home: home, Clock: clock})
	if err != nil {
		t.Fatalf("the fixture's git: %v", err)
	}
	return &Fixture{Clock: clock, Git: g, Home: home, Remote: BareRemote(t), Roots: roots, spaces: map[string]*Space{}, ids: NewIDs("id")}
}

// Open is how a workspace is opened: beside the local clone at Local when
// it is set, else from the fixture's remote; at Ref; on Branch ("": a
// branch named for the workspace).
type Open struct {
	Local  string
	Ref    string
	Branch string
}

// BranchOf is the branch the fixture gives the workspace named name when a
// test names none.
func BranchOf(name string) string { return "work/" + name }

// Open places a repository for the workspace named name and constructs its
// engine. A name that is open already answers the workspace there, as an
// embedder that kept its record would. The engine is closed when the test
// ends.
func (f *Fixture) Open(t testing.TB, name string, o Open) (*Space, error) {
	t.Helper()
	f.mu.Lock()
	sp, ok := f.spaces[name]
	f.mu.Unlock()
	if ok {
		return sp, nil
	}
	ctx := context.Background()
	branch := o.Branch
	if branch == "" {
		branch = BranchOf(name)
	}
	req := gitws.PlaceRequest{Ref: o.Ref, Tree: filepath.Join(f.Home, "trees", name), Branch: branch}
	if o.Local != "" {
		req.Local, req.Roots = o.Local, []string{f.Roots}
	} else {
		req.URL = f.Remote
	}
	placed, err := f.Git.Place(ctx, req)
	if err != nil {
		return nil, err
	}
	return f.build(t, name, placed, f.newState(t))
}

func (f *Fixture) newState(t testing.TB) state.State {
	if f.NewState != nil {
		return f.NewState(t)
	}
	return memory.New()
}

// Fork places a workspace named name at the commit at of the repository the
// workspace origin was placed from, and constructs its engine: what an
// embedder does for a fork.
func (f *Fixture) Fork(t testing.TB, origin, name, at string) (*Space, error) {
	t.Helper()
	src := f.Space(origin)
	if src == nil {
		t.Fatalf("no workspace %s to fork", origin)
	}
	placed, err := f.Git.PlaceAt(context.Background(), gitws.PlaceAtRequest{Mirror: src.Placed.Mirror, Tree: filepath.Join(f.Home, "trees", name), Branch: BranchOf(name), At: at})
	if err != nil {
		return nil, err
	}
	placed.Remote, placed.Local = src.Placed.Remote, src.Placed.Local
	return f.build(t, name, placed, f.newState(t))
}

// Restart constructs a new engine for the workspace named name over the
// same tree and the same state, without closing the engine there was: what
// a machine does when the process that held the engine died. The fixture's
// Config and Policy of the moment are used.
func (f *Fixture) Restart(t testing.TB, name string) (*Space, error) {
	t.Helper()
	old := f.Space(name)
	if old == nil {
		t.Fatalf("no workspace %s to restart", name)
	}
	return f.build(t, name, old.Placed, old.State)
}

// RestartWith is Restart over the state st in place of the one there was:
// what a machine does when the process that held the engine died, and the
// next opened the workspace's state directory again. The test closes the
// state there was first, as the death of its process would.
func (f *Fixture) RestartWith(t testing.TB, name string, st state.State) (*Space, error) {
	t.Helper()
	old := f.Space(name)
	if old == nil {
		t.Fatalf("no workspace %s to restart", name)
	}
	return f.build(t, name, old.Placed, st)
}

func (f *Fixture) build(t testing.TB, name string, placed gitws.Placement, st state.State) (*Space, error) {
	t.Helper()
	cfg := f.Config
	held := &heldState{State: st}
	if h, ok := st.(*heldState); ok {
		held = &heldState{State: h.State}
	}
	cfg.Root, cfg.State, cfg.Policy = placed.Tree, held, f.Policy
	cfg.Branch, cfg.Local = placed.Branch, placed.Local != ""
	cfg.Runtime = ShortDir(t)
	if cfg.Clock == nil {
		cfg.Clock = f.Clock
	}
	if cfg.IDs == nil {
		cfg.IDs = f.ids // one for the fixture, so that no two engines' numberings share an epoch
	}
	if cfg.Git == nil && cfg.GitMissing == "" {
		cfg.Git = f.Git
	}
	if cfg.Author == (gitws.Identity{}) {
		cfg.Author = Author
	}
	if cfg.Hidden == nil {
		cfg.Hidden = []string{f.Home}
	}
	e, err := engine.New(context.Background(), cfg)
	if err != nil {
		return nil, err
	}
	t.Cleanup(func() { _ = e.Close(context.Background(), "the test ended") })
	sp := &Space{Engine: e, State: held, Placed: placed, Root: placed.Tree, Branch: placed.Branch, Config: cfg}
	f.mu.Lock()
	f.spaces[name] = sp
	f.mu.Unlock()
	return sp, nil
}

// Space is the workspace named name, nil when the fixture opened none.
func (f *Fixture) Space(name string) *Space {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.spaces[name]
}

// Author is who a Fixture's engines commit as when a test names nobody.
var Author = gitws.Identity{Name: "Workspace test", Email: "test@workspace.invalid"}

// ShortDir is a short temporary directory of the test's: a Unix socket's
// path is at most 104 bytes, and the test's own temporary directory is
// often longer than that leaves room for.
func ShortDir(t testing.TB) string {
	t.Helper()
	d, err := os.MkdirTemp("/tmp", "ws")
	if err != nil {
		t.Fatalf("a short directory: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(d) })
	if real, err := filepath.EvalSymlinks(d); err == nil {
		return real
	}
	return d
}
