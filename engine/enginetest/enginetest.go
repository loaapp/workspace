// Package enginetest is what a test of the engine, or of something that
// embeds it, builds the engine from: a clock the test moves, ids in a known
// order, a real git over a bare remote, and a Fixture that places a
// repository and constructs an engine over it. An embedder's tests use the
// same doubles the engine's own do, so that both mean the same thing by
// "the clock moved".
//
// It is a package for tests and holds no test of its own. Nothing here reads
// the machine's clock or makes randomness.
package enginetest

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/loaapp/workspace/internal/testenv"
)

// Clock is a clock the test moves, safe for concurrent use.
type Clock struct {
	mu  sync.Mutex
	now time.Time
}

// NewClock returns a clock that stands at t until it is advanced.
func NewClock(t time.Time) *Clock { return &Clock{now: t} }

// Now is the time the clock stands at.
func (c *Clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

// Advance moves the clock forward by d.
func (c *Clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// IDs mints <prefix>-1, <prefix>-2, and so on, safe for concurrent use.
type IDs struct {
	mu     sync.Mutex
	prefix string
	n      int
}

// NewIDs returns a generator of ids that begin with prefix.
func NewIDs(prefix string) *IDs { return &IDs{prefix: prefix} }

// NewID is the next id.
func (g *IDs) NewID() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.n++
	return fmt.Sprintf("%s-%d", g.prefix, g.n)
}

// RealDir is a temporary directory of the test's with its symbolic links
// resolved, which is how the engine's path rules see a directory.
func RealDir(t testing.TB) string {
	t.Helper()
	d, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatalf("resolving the test's directory: %v", err)
	}
	return d
}

// GitBin is the machine's git. A test that needs it skips where there is
// none, and on a runner where no test may skip it fails.
func GitBin(t testing.TB) string {
	t.Helper()
	p, err := exec.LookPath("git")
	if err != nil {
		testenv.Skip(t, "git is not installed")
	}
	return p
}

// Git runs the test's own git in cwd, for setting a scene and checking it,
// outside the engine. It answers what git printed, trimmed, and fails the
// test when git does.
func Git(t testing.TB, cwd string, args ...string) string {
	t.Helper()
	cmd := exec.Command(GitBin(t), args...)
	cmd.Dir = cwd
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + cwd, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t"}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v: %s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

// BareRemote makes a bare repository whose main holds one file, calc.go, and
// answers its path.
func BareRemote(t testing.TB) string {
	t.Helper()
	root := RealDir(t)
	remote := filepath.Join(root, "app.git")
	Git(t, root, "init", "--bare", "-b", "main", remote)
	seed := filepath.Join(root, "seed")
	Git(t, root, "clone", remote, seed)
	if err := os.WriteFile(filepath.Join(seed, "calc.go"), []byte(CalcGo), 0o644); err != nil {
		t.Fatalf("seeding the remote: %v", err)
	}
	Git(t, seed, "add", "-A")
	Git(t, seed, "commit", "-m", "seed")
	Git(t, seed, "push", "origin", "HEAD:main")
	return remote
}

// CalcGo is the one file BareRemote's repository holds: an Add that
// subtracts, for a test to find and fix.
const CalcGo = "package calc\n\nfunc Add(a, b int) int { return a - b }\n"
