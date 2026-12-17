package daemon_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/engine/enginetest"
)

// A refusal a model reads says how many paths the owner's policy hides and
// the way on, and names no hidden path and no pattern: list, glob and grep
// never show one, and a refusal does not either.
func TestACommitRefusalToAModelNamesNoHiddenPath(t *testing.T) {
	g := newGitPlace(t, enginetest.MadeUpCredential, nil)
	session, stop := g.connect(t)
	require.NoError(t, os.WriteFile(filepath.Join(g.root, "server.pem"), []byte("made up\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(g.root, "id_made_up"), []byte("made up\n"), 0o644))
	out, refused := called(t, session, "git_commit", map[string]any{"message": "all"})
	require.True(t, refused, out)
	assert.Contains(t, out, "2 paths")
	for _, leak := range []string{"server.pem", "id_made_up", "*.pem", "id_*", "deny_read"} {
		assert.NotContains(t, out, leak)
	}
	assert.Contains(t, out, "paths", "the way on: commit with paths naming what is meant")
	require.NoError(t, stop())
}

// hiddenWork is a workspace whose tree holds, beside a file a tool may name, a
// tracked file the owner hides that was changed and untracked ones that are
// hidden too: every tool that lists files has to count them and name none.
type hiddenWork struct {
	*gitPlace
	names []string
}

func newHiddenWork(t *testing.T) *hiddenWork {
	t.Helper()
	g := newGitPlace(t, enginetest.MadeUpCredential, nil)
	require.NoError(t, os.WriteFile(filepath.Join(g.root, "tracked-customers.pem"), []byte("made up first\n"), 0o644))
	enginetest.Git(t, g.root, "add", "-f", "tracked-customers.pem")
	enginetest.Git(t, g.root, "-c", "user.name=t", "-c", "user.email=t@workspace.invalid", "commit", "-q", "-m", "tracked")
	require.NoError(t, os.WriteFile(filepath.Join(g.root, "tracked-customers.pem"), []byte("MADE-UP-CONTENT-OF-A-HIDDEN-FILE\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(g.root, "new-customers.pem"), []byte("MADE-UP-CONTENT-OF-A-HIDDEN-FILE\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(g.root, "id_customers"), []byte("MADE-UP-CONTENT-OF-A-HIDDEN-FILE\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(g.root, "visible.txt"), []byte("a visible file\n"), 0o644))
	return &hiddenWork{gitPlace: g, names: []string{"tracked-customers", "new-customers", "id_customers", "customers.pem", "MADE-UP-CONTENT", "*.pem", "id_*", "deny_read"}}
}

func (h *hiddenWork) never(t *testing.T, what, out string) {
	t.Helper()
	for _, name := range h.names {
		assert.NotContains(t, out, name, "%s names a hidden path or says its content", what)
	}
}

// git_status lists what a tool may name and counts the rest.
func TestGitStatusCountsHiddenPathsAndNamesNone(t *testing.T) {
	h := newHiddenWork(t)
	session, stop := h.connect(t)
	out, refused := called(t, session, "git_status", nil)
	require.False(t, refused, out)
	h.never(t, "git_status", out)
	assert.Contains(t, out, "visible.txt")
	assert.Contains(t, out, `"hidden":3`, "three hidden paths, counted")
	assert.Contains(t, out, `"total":1`)
	require.NoError(t, stop())
}

// git_diff shows what a tool may show and counts the files it leaves out: not
// a name and not a line of one.
func TestGitDiffCountsHiddenPathsAndShowsNoneOfThem(t *testing.T) {
	h := newHiddenWork(t)
	session, stop := h.connect(t)
	out, refused := called(t, session, "git_diff", nil)
	require.False(t, refused, out)
	h.never(t, "git_diff", out)
	assert.Contains(t, out, "visible.txt")
	assert.Contains(t, out, "hidden")
	assert.Contains(t, out, "files: 1")

	// the diff of a commit to another holds the tracked hidden file: left out the same way
	enginetest.Git(t, h.root, "-c", "user.name=t", "-c", "user.email=t@workspace.invalid", "commit", "-q", "-a", "-m", "again")
	out, refused = called(t, session, "git_diff", map[string]any{"from": "HEAD~1", "to": "HEAD"})
	require.False(t, refused, out)
	h.never(t, "git_diff of two commits", out)
	require.NoError(t, stop())
}

// What a restore put back counts the hidden paths and names none: a file the
// owner hides that is in the tree and in no snapshot is removed, and counted.
func TestARestoreCountsHiddenPathsAndNamesNone(t *testing.T) {
	h := newHiddenWork(t)
	session, stop := h.connect(t)
	out, refused := called(t, session, "shell", map[string]any{"command": "echo ok > made-by-command.txt"})
	require.False(t, refused, out)
	// something that is not a command writes a hidden file into the tree
	require.NoError(t, os.WriteFile(filepath.Join(h.root, "outside-customers.pem"), []byte("MADE-UP-CONTENT-OF-A-HIDDEN-FILE\n"), 0o644))
	h.names = append(h.names, "outside-customers")
	out, refused = called(t, session, "shell", map[string]any{"command": "echo more > more.txt"})
	require.False(t, refused, out)
	h.never(t, "shell", out)

	out, refused = called(t, session, "restore_files", map[string]any{"snapshot": "s2"})
	require.False(t, refused, out)
	h.never(t, "restore_files", out)
	assert.Contains(t, out, `"hidden":1`)
	require.NoError(t, stop())
}
