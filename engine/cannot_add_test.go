package engine_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/engine"
	"github.com/loaapp/workspace/engine/enginetest"
	"github.com/loaapp/workspace/engine/sandbox"
	"github.com/loaapp/workspace/internal/testenv"
)

// One command can leave in the tree what `git add` cannot take: a
// repository made inside it, a file no one may read, a lock on the index.
// None of them may leave the engine stuck: a whole-tree commit is refused
// by name, other files are committed by naming them, a push is not stopped,
// and every later command runs.

// makesRepository is a command that makes a repository with no commit
// inside the tree, and a file in it.
const makesRepository = "git init -q sub && echo x > sub/a.txt"

func inTree(root, rel string) bool {
	_, err := os.Lstat(filepath.Join(root, filepath.FromSlash(rel)))
	return err == nil
}

// Under each confinement this machine has: with none, and under
// bubblewrap, a command can make the repository, and a whole-tree commit is
// then refused naming it, as a repository inside the tree is, never as
// git's own failure; nothing moves it, and under bubblewrap a later
// command cannot remove it; a commit of other paths goes, and so does the
// push.
// Under Seatbelt the write of `.git` is refused, so there is no repository,
// and the whole-tree commit goes.
func TestARepositoryACommandMadeInTheTreeIsRefusedByName(t *testing.T) {
	for i, strategy := range strategies(t) {
		t.Run(strategy, func(t *testing.T) {
			f := newShellFixture(t, nil, nil)
			name := fmt.Sprintf("p.r%d", i)
			openShell(t, f, name, strategy)
			root := f.Space(name).Root
			r := f.do(t, name, "c0", "shell", map[string]any{"command": makesRepository})
			require.Nil(t, r.Error, "%+v", r.Error)
			t.Logf("the command: %s", r.text(t))
			fixCalc(t, root)

			if strategy == sandbox.Seatbelt {
				assert.False(t, inTree(root, "sub/.git"), "Seatbelt let a command write a .git")
				mk := f.do(t, name, "c0b", "shell", map[string]any{"command": "mkdir -p sub/.git"})
				require.Nil(t, mk.Error, "%+v", mk.Error)
				assert.NotEqual(t, 0, mk.num(t, "exit"), "Seatbelt let a command make a .git: %s", mk.text(t))
				assert.False(t, inTree(root, "sub/.git"), "Seatbelt let a command make a .git")
				commit := f.do(t, name, "c1", "commit", map[string]any{"message": "all"})
				require.Nil(t, commit.Error, "%+v", commit.Error)
				return
			}
			require.True(t, inTree(root, "sub/.git"), "the command made no repository")
			commit := f.do(t, name, "c1", "commit", map[string]any{"message": "all"})
			require.NotNil(t, commit.Error, "the commit carried a repository inside the tree")
			assert.Equal(t, codeProtected, commit.Error.Code, "%+v", commit.Error)
			assert.Equal(t, map[string]string{"sub": "added"}, detailPaths(commit))
			assert.Contains(t, commit.Error.Reason, "sub (added: it is a repository of its own inside the tree")
			assert.True(t, inTree(root, "sub/.git"), "the repository stays where it is")
			if strategy == sandbox.Bubblewrap {
				// it exists now, so the confinement closes it to later commands
				rm := f.do(t, name, "c1b", "shell", map[string]any{"command": "rm -f sub/.git/HEAD"})
				require.Nil(t, rm.Error, "%+v", rm.Error)
				assert.True(t, inTree(root, "sub/.git/HEAD"), "a later command under bubblewrap changed the repository's .git: %s", rm.text(t))
			}

			named := f.do(t, name, "c2", "commit", map[string]any{"message": "fix Add", "paths": []string{"calc.go"}})
			require.Nil(t, named.Error, "%+v", named.Error)
			push := f.do(t, name, "c3", "push", nil)
			require.Nil(t, push.Error, "the push was stopped by a repository in the tree: %+v", push.Error)
			assert.True(t, onRemote(t, f.Remote, enginetest.BranchOf(name), "calc.go"))
			assert.False(t, onRemote(t, f.Remote, enginetest.BranchOf(name), "sub/a.txt"))
		})
	}
}

// A file git cannot read, left in the tree by a command, refuses a
// whole-tree commit naming it, never as the engine's own failure.
func TestAFileGitCannotReadRefusesTheCommitByName(t *testing.T) {
	if os.Geteuid() == 0 {
		testenv.Skip(t, "the test runs as root, who reads a file of mode 000")
	}
	f := newShellFixture(t, nil, nil)
	openShell(t, f, "p.ur", sandbox.None)
	root := f.Space("p.ur").Root
	r := f.do(t, "p.ur", "c0", "shell", map[string]any{"command": "printf x > locked && chmod 000 locked"})
	require.Nil(t, r.Error, "%+v", r.Error)
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(root, "locked"), 0o600) })
	commit := f.do(t, "p.ur", "c1", "commit", map[string]any{"message": "all"})
	require.NotNil(t, commit.Error)
	assert.Equal(t, "conflict.git_unreadable", commit.Error.Code, "%+v", commit.Error)
	assert.Contains(t, commit.Error.Reason, "locked")
}

// A lock on git's index that a command left, where commands may write the
// repository, refuses a commit naming it, never as the engine's own
// failure.
func TestALockedIndexRefusesTheCommitByName(t *testing.T) {
	f := newShellFixture(t, nil, nil)
	openShell(t, f, "p.il", sandbox.None)
	r := f.do(t, "p.il", "c0", "shell", map[string]any{"command": `echo x > notes.txt && touch "$(git rev-parse --git-path index.lock)"`})
	require.Nil(t, r.Error, "%+v", r.Error)
	commit := f.do(t, "p.il", "c1", "commit", map[string]any{"message": "all"})
	require.NotNil(t, commit.Error)
	assert.Equal(t, "conflict.git_index_locked", commit.Error.Code, "%+v", commit.Error)
	assert.Contains(t, commit.Error.Reason, "index.lock")
}

// After a command makes a repository with no commit inside the tree, on a
// workspace that takes snapshots, the next command runs, with a snapshot
// that holds nothing of it, and says so; and the one after it says so
// again: every time, not once. Under Seatbelt the repository cannot be
// made, and the next command has its snapshot and nothing to say.
func TestCommandsRunAfterOneMadeARepositoryInTheTree(t *testing.T) {
	for i, strategy := range strategies(t) {
		t.Run(strategy, func(t *testing.T) {
			f := newProcFixture(t)
			f.Config.Snapshots = &engine.Snapshots{Guard: time.Minute}
			name := fmt.Sprintf("p.sr%d", i)
			openShell(t, f.shellFixture, name, strategy)
			e := f.eng(t, name)
			first := run(t, e, makesRepository)
			t.Logf("the command: exit %d, no_snapshot %q", first.Exit, first.NoSnapshot)
			if strategy == sandbox.Seatbelt {
				assert.NotEqual(t, 0, first.Exit, "Seatbelt let a command write a .git")
				assert.False(t, inTree(f.Space(name).Root, "sub/.git"), "Seatbelt let a command write a .git")
				next := run(t, e, "echo y > notes.txt")
				assert.NotEmpty(t, next.Snapshot)
				assert.Empty(t, next.NoSnapshot)
				return
			}
			require.Equal(t, 0, first.Exit)
			for _, command := range []string{"echo y > notes.txt", "echo z >> notes.txt"} {
				p := run(t, e, command)
				assert.Equal(t, 0, p.Exit)
				assert.NotEmpty(t, p.Snapshot, "no snapshot was taken: %s", p.NoSnapshot)
				assert.NotEmpty(t, p.SnapshotAfter)
				assert.Contains(t, p.NoSnapshot, "the snapshot holds nothing of sub", "%s did not say what its snapshot left out", command)
			}
		})
	}
}

// bareWith is a bare repository holding name with content, and a commit.
func bareWith(t *testing.T, name string, content []byte) string {
	t.Helper()
	dir := enginetest.RealDir(t)
	bare := filepath.Join(dir, "thing.git")
	enginetest.Git(t, dir, "init", "-q", "--bare", "-b", "main", bare)
	seed := filepath.Join(dir, "seed")
	enginetest.Git(t, dir, "clone", "-q", bare, seed)
	require.NoError(t, os.WriteFile(filepath.Join(seed, name), content, 0o644))
	enginetest.Git(t, seed, "add", "-A")
	enginetest.Git(t, seed, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "seed")
	enginetest.Git(t, seed, "push", "-q", "origin", "HEAD:main")
	return bare
}

// A command can clone another repository under its temporary directory, in
// the form the refusal of a clone into "$TMPDIR/<name>" gives, and read a
// file of it, under every confinement this machine has; nothing of it is
// in the tree.
func TestACommandClonesUnderItsTemporaryDirectory(t *testing.T) {
	bare := bareWith(t, "README", []byte("read me\n"))
	s := enginetest.ServeGit(t, bare, enginetest.GitServerOptions{})
	url := strings.Replace(s.URL, "127.0.0.1", "git.allowed.test", 1)
	for i, strategy := range strategies(t) {
		t.Run(strategy, func(t *testing.T) {
			f := newShellFixture(t, nil, hosts{"git.allowed.test": "127.0.0.1"})
			f.Policy.Allow = []string{"git.allowed.test"}
			name := fmt.Sprintf("p.t%d", i)
			openShell(t, f, name, strategy)
			r := f.do(t, name, "c0", "shell", map[string]any{"command": fmt.Sprintf(`cd "$TMPDIR" && git clone -q %s thing && cat thing/README`, url)})
			require.Nil(t, r.Error, "%+v", r.Error)
			assert.Equal(t, 0, r.num(t, "exit"), r.text(t))
			assert.Contains(t, r.text(t), "read me", r.text(t))
			assert.False(t, inTree(f.Space(name).Root, "thing"))
		})
	}
}
