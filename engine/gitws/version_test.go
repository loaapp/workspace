package gitws_test

import (
	"context"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/engine/gitws"
)

// saying is a runner that answers `git --version` with what it is given,
// and counts the times it was asked; every other call is refused, since
// none is made.
type saying struct {
	out  string
	exit int

	mu    sync.Mutex
	asked int
}

func (r *saying) Run(_ context.Context, c gitws.Cmd) (gitws.Result, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(c.Args) > 0 && c.Args[len(c.Args)-1] == "--version" {
		r.asked++
		return gitws.Result{Stdout: []byte(r.out), Exit: r.exit}, nil
	}
	return gitws.Result{Exit: 1, Stderr: []byte("not this test's")}, nil
}

func sayingGit(t *testing.T, out string, exit int) (*gitws.Git, *saying) {
	t.Helper()
	r := &saying{out: out, exit: exit}
	g, err := gitws.New(gitws.Options{Hidden: gitws.HidesNothing, Runner: r, Home: dir(t), Clock: &clock{t: t0}})
	require.NoError(t, err)
	return g, r
}

// The forms of a file changing under git (changing.go) were found on the
// versions in ChangedUnderTried. A git outside them, by its major and minor
// version, older than the oldest or newer than the newest, is said once
// for a Git, with the version found; one whose version cannot be read is
// said the same way, with none found. git is asked once.
func TestAGitOutsideTheVersionsTriedIsSaidOnce(t *testing.T) {
	ctx := context.Background()
	assert.Equal(t, []string{"2.43.0", "2.47.3", "2.56.0"}, gitws.ChangedUnderTried, "the oldest and the newest tried, in order")
	for _, c := range []struct {
		out     string
		exit    int
		found   string
		outside bool
	}{
		{"git version 2.43.0\n", 0, "2.43.0", false},
		{"git version 2.47.3\n", 0, "2.47.3", false},
		{"git version 2.47.0\n", 0, "2.47.0", false},
		{"git version 2.50.1\n", 0, "2.50.1", false},
		{"git version 2.56.9\n", 0, "2.56.9", false},
		{"git version 2.46.4\n", 0, "2.46.4", false},
		{"git version 2.42.9\n", 0, "2.42.9", true},
		{"git version 2.39.5 (Apple Git-154)\n", 0, "2.39.5", true},
		{"git version 2.57.0\n", 0, "2.57.0", true},
		{"git version 3.0.0\n", 0, "3.0.0", true},
		{"git version 2.56.0.windows.1\n", 0, "2.56.0.windows.1", false},
		{"not a git\n", 0, "", true},
		{"", 1, "", true},
	} {
		g, r := sayingGit(t, c.out, c.exit)
		found, outside := g.Untried(ctx)
		assert.Equal(t, c.found, found, c.out)
		assert.Equal(t, c.outside, outside, c.out)
		_, again := g.Untried(ctx)
		assert.False(t, again, "said once: %s", c.out)
		assert.Equal(t, 1, r.asked, "git asked once: %s", c.out)
	}
}

// A real git, made to have a file vanish between its listing of the tree
// and its stat of the file, says so in the form changedUnder matches: the
// snapshot's add is tried again and taken. A clean filter on one file
// removes the next, so the vanishing happens every time and waits on
// nothing. Where the suite runs on a git whose words differ, this fails,
// rather than the fallback hiding it.
func TestARealGitSaysAVanishedFileInTheFormMatched(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	_, clone, _ := f.open(t, "repo")
	sh(t, clone, "config", "filter.vanish.clean", "rm -f b.txt; cat")
	put(t, clone, ".gitattributes", "a.txt filter=vanish\n")
	put(t, clone, "a.txt", "a\n")
	put(t, clone, "b.txt", "b\n")
	before := len(f.rec.all())
	s, err := f.g.Snapshot(ctx, clone, "before a command", gitws.SnapshotOptions{})
	require.NoError(t, err, "a vanished file is tried again, and the second try is taken")
	adds := 0
	for _, c := range f.rec.all()[before:] {
		if isAdd(c.Args) {
			adds++
		}
	}
	assert.Equal(t, 2, adds, "the first add met b.txt gone and was matched; the second was taken")
	held := sh(t, clone, "ls-tree", "-r", "--name-only", s.Commit)
	assert.Contains(t, held, "a.txt")
	assert.NotContains(t, held, "b.txt")
}
