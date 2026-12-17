package gitws

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/loaapp/workspace/engine/fault"
)

// The hold of a repository's objects. A prune that runs now (RemoveWorkspaceRefs
// in a mirror) takes what no ref reaches, and a writer that has made objects
// and not yet pointed a ref at them has such objects for a moment: a commit
// between `commit-tree` and `update-ref`. So every git command the engine
// runs in a repository holds it shared while it runs, an operation that makes
// objects over several commands (a snapshot) holds it shared across them, and
// a prune holds it exclusively: it waits for those in flight and they wait
// for it. The hold is per repository, by its common directory, and per Git
// (every view of it shares one). What it cannot cover is a git the engine
// does not run: a `git commit` typed in a workspace's own shell.

// objectsHold is one repository's hold: any number of shared holders, or
// one exclusive. It is in this process alone, the same as the mirror locks
// (Git.lock): one process owns a mirror, and one Git a home. A second
// process on the same mirror, or a second Git over the same home, is not
// held off by it (RemoveWorkspaceRefs's Grace is for that). Both waits end
// with their context, and a waiting exclusive holder keeps new shared holders
// out, so a prune waiting behind a long fetch or push makes every new git
// command of that repository queue behind it.
type objectsHold struct {
	mu      sync.Mutex
	readers int
	writer  bool
	waiting int // exclusive holders waiting
	changed chan struct{}
	// spans counts the shared holds that span several commands (tests)
	spans atomic.Int32
}

// wake tells every waiter the state changed. Called with mu held.
func (h *objectsHold) wake() {
	if h.changed != nil {
		close(h.changed)
	}
	h.changed = make(chan struct{})
}

func (h *objectsHold) waitErr(ctx context.Context) error {
	return fault.Unavailable("gitws: waiting for the repository's objects (a prune or a writer holds them)", ctx.Err())
}

// share waits until no exclusive holder holds or waits, and holds shared.
func (h *objectsHold) share(ctx context.Context) error {
	for {
		h.mu.Lock()
		if !h.writer && h.waiting == 0 {
			h.readers++
			h.mu.Unlock()
			return nil
		}
		if h.changed == nil {
			h.changed = make(chan struct{})
		}
		ch := h.changed
		h.mu.Unlock()
		select {
		case <-ch:
		case <-ctx.Done():
			return h.waitErr(ctx)
		}
	}
}

func (h *objectsHold) unshare() {
	h.mu.Lock()
	h.readers--
	if h.readers == 0 {
		h.wake()
	}
	h.mu.Unlock()
}

// exclusive waits until no one holds, and holds alone; onWait, when given,
// is called once if it has to wait (a test's seam). It answers the release.
func (h *objectsHold) exclusive(ctx context.Context, onWait func()) (func(), error) {
	h.mu.Lock()
	h.waiting++
	told := false
	for {
		if !h.writer && h.readers == 0 {
			h.waiting--
			h.writer = true
			h.mu.Unlock()
			return func() {
				h.mu.Lock()
				h.writer = false
				h.wake()
				h.mu.Unlock()
			}, nil
		}
		if h.changed == nil {
			h.changed = make(chan struct{})
		}
		ch := h.changed
		h.mu.Unlock()
		if !told && onWait != nil {
			told = true
			onWait()
		}
		select {
		case <-ch:
			h.mu.Lock()
		case <-ctx.Done():
			h.mu.Lock()
			h.waiting--
			h.wake()
			h.mu.Unlock()
			return nil, h.waitErr(ctx)
		}
	}
}

// objects is the hold of the repository key names.
func (s *shared) objects(key string) *objectsHold {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.holds == nil {
		s.holds = map[string]*objectsHold{}
	}
	h, ok := s.holds[key]
	if !ok {
		h = &objectsHold{}
		s.holds[key] = h
	}
	return h
}

// heldKey marks a context whose caller holds the repository already: a
// command run under it does not take the hold again (a second shared hold
// taken while a prune waits for the first would wait for the prune).
type heldKey struct{}

func held(ctx context.Context) bool { return ctx.Value(heldKey{}) != nil }

// holding is ctx for work done under a hold taken by the caller.
func holding(ctx context.Context) context.Context { return context.WithValue(ctx, heldKey{}, true) }

// span holds dir's repository shared until done, for an operation of several
// commands that makes objects before it refers to them. The context it
// answers is for the commands run under it.
func (g *Git) span(ctx context.Context, dir string) (context.Context, func(), error) {
	key := repoKey(dir)
	if key == "" || held(ctx) {
		return ctx, func() {}, nil
	}
	h := g.shared.objects(key)
	if err := h.share(ctx); err != nil {
		return ctx, nil, err
	}
	h.spans.Add(1)
	return holding(ctx), func() { h.spans.Add(-1); h.unshare() }, nil
}

// exclusively holds dir's repository alone until the release, waiting for
// what is in flight within ctx. The context it answers is for the commands
// run under it.
func (g *Git) exclusively(ctx context.Context, dir string) (context.Context, func(), error) {
	key := repoKey(dir)
	if key == "" || held(ctx) {
		return ctx, func() {}, nil
	}
	release, err := g.shared.objects(key).exclusive(ctx, g.shared.onPruneWait)
	if err != nil {
		return ctx, nil, err
	}
	return holding(ctx), release, nil
}

// repoKey names the repository dir is the top of, or inside, by its common
// directory, made canonical: a mirror or a bare repository is its own, a
// clone's is its .git, a linked work tree's is the repository it is of.
// "" when dir is in none (a command that makes one, or a path that is gone).
// It reads files and runs no git.
func repoKey(dir string) string {
	for d := dir; d != "" && d != string(filepath.Separator); d = filepath.Dir(d) {
		if key := commonDirAt(d); key != "" {
			if real, err := filepath.EvalSymlinks(key); err == nil {
				return real
			}
			return key
		}
		if filepath.Dir(d) == d {
			break
		}
	}
	return ""
}

func commonDirAt(d string) string {
	dotgit := filepath.Join(d, ".git")
	fi, err := os.Lstat(dotgit)
	switch {
	case err == nil && fi.IsDir():
		return dotgit
	case err == nil:
		// a linked work tree: ".git" is a file, "gitdir: <dir>", and that
		// directory's commondir is the repository's
		b, err := os.ReadFile(dotgit)
		if err != nil {
			return ""
		}
		gitdir, ok := strings.CutPrefix(strings.TrimSpace(string(b)), "gitdir: ")
		if !ok {
			return ""
		}
		if !filepath.IsAbs(gitdir) {
			gitdir = filepath.Join(d, gitdir)
		}
		c, err := os.ReadFile(filepath.Join(gitdir, "commondir"))
		if err != nil {
			return gitdir
		}
		common := strings.TrimSpace(string(c))
		if !filepath.IsAbs(common) {
			common = filepath.Join(gitdir, common)
		}
		return filepath.Clean(common)
	}
	// a bare repository: its own directory
	if _, err := os.Stat(filepath.Join(d, "objects")); err == nil {
		if _, err := os.Stat(filepath.Join(d, "HEAD")); err == nil {
			return d
		}
	}
	return ""
}

// guarded is the Runner every command goes through: it holds the
// repository's objects shared for the command's run.
type guarded struct {
	next Runner
	sh   *shared
}

// Run implements Runner.
func (r guarded) Run(ctx context.Context, c Cmd) (Result, error) {
	if !held(ctx) {
		if key := repoKey(c.Dir); key != "" {
			h := r.sh.objects(key)
			if err := h.share(ctx); err != nil {
				return Result{}, err
			}
			defer h.unshare()
		}
	}
	return r.next.Run(ctx, c)
}
