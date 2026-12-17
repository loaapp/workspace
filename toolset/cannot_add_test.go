package toolset_test

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/contract"
	"github.com/loaapp/workspace/engine"
	"github.com/loaapp/workspace/engine/enginetest"
	"github.com/loaapp/workspace/engine/gitws"
	"github.com/loaapp/workspace/internal/testenv"
)

// What a command can leave in the tree that `git add` cannot take, said to
// a model: each refused by name, with the call that works next, and
// nothing that says a file was moved, since nothing moves it.

// A whole-tree commit that meets a repository inside the tree is refused
// naming it: the way on is to commit the other files by name, and a
// person removes it or commits it; no command is sent to delete it.
func TestACommitThatMeetsARepositoryInsideTheTreeIsRefusedByName(t *testing.T) {
	f := newFixture(t, nil)
	enginetest.Git(t, f.sp.Root, "init", "-q", "sub")
	f.write(t, "sub/a.txt", "x\n")
	ref := f.refused(t, "git_commit", map[string]any{"message": "all"}, contract.CodeForbiddenWrite)
	assert.Contains(t, ref.Reason, "sub (added: it is a repository of its own inside the tree")
	assert.Equal(t, "nothing was committed: the index and the files are as they were", ref.Now)
	assert.Equal(t, "commit the other files by calling git_commit with `paths` naming them, leaving these out; or "+
		"ask a person to remove sub or commit it himself: a repository inside the workspace is not committed with it, and it stays in the tree as it is until then", ref.Next)
	assert.NotContains(t, ref.Next, "rm -r", "a command is sent to delete a repository that may be the owner's")
	assert.Equal(t, map[string]any{"protected_paths": []any{map[string]any{"path": "sub", "change": "added"}}, "protected_total": 1}, ref.Details)
}

// A file git cannot read is refused naming it, with the command that makes
// it readable; a lock on the index names the lock and the way to remove it.
func TestACommitThatMeetsAnUnreadableFileOrALockIsRefusedByName(t *testing.T) {
	if os.Geteuid() == 0 {
		testenv.Skip(t, "the test runs as root, who reads a file of mode 000")
	}
	f := newFixture(t, nil)
	locked := filepath.Join(f.sp.Root, "locked")
	require.NoError(t, os.WriteFile(locked, []byte("x"), 0o000))
	t.Cleanup(func() { _ = os.Chmod(locked, 0o600) })
	ref := f.refused(t, "git_commit", map[string]any{"message": "all"}, contract.CodeGit)
	assert.Contains(t, ref.Reason, "git cannot read files the commit would carry: locked")
	assert.Equal(t, "nothing was committed: the index and the files are as they were", ref.Now)
	assert.Equal(t, "make each readable with shell (`chmod u+r <path>`) or remove it (locked), then call git_commit again; or commit the other files by calling git_commit with `paths` naming them", ref.Next)
	assert.Equal(t, "no", ref.Retry)
	require.NoError(t, os.Chmod(locked, 0o600))

	lock := strings.TrimSpace(enginetest.Git(t, f.sp.Root, "rev-parse", "--path-format=absolute", "--git-path", "index.lock"))
	require.NoError(t, os.WriteFile(lock, nil, 0o644))
	ref = f.refused(t, "git_commit", map[string]any{"message": "all"}, contract.CodeGit)
	assert.Contains(t, ref.Reason, "index.lock")
	assert.NotContains(t, ref.Reason, lock, "a path of this machine")
	assert.Equal(t, "if no command running git is left (process_list), remove the lock with shell (`rm \"$(git rev-parse --git-path index.lock)\"`), then call git_commit again", ref.Next)
}

// A clone into $TMPDIR named by its variable is held, as any git argument
// that expands at run time is; the refusal gives the form that works.
func TestACloneIntoTheTemporaryDirectoryByItsVariableSaysTheFormThatWorks(t *testing.T) {
	held, _ := cmdFixture(t, nil)
	ref := held.refused(t, "shell", map[string]any{"command": `git clone https://example.invalid/thing.git "$TMPDIR/thing"`}, contract.CodeNeedsApproval)
	assert.Contains(t, ref.Next, "run it as `cd \"$TMPDIR\" && git clone https://example.invalid/thing.git thing`, the same command with no argument that expands at run time, which needs no approval")
}

// failingAdd runs git, but answers each `git add -A` as a git that failed
// with stderr, while on is set.
type failingAdd struct {
	exec   gitws.Exec
	on     atomic.Bool
	stderr string
}

func (r *failingAdd) Run(ctx context.Context, c gitws.Cmd) (gitws.Result, error) {
	if r.on.Load() && slices.Contains(c.Args, "add") && slices.Contains(c.Args, "-A") {
		return gitws.Result{Exit: 128, Stderr: []byte(r.stderr)}, nil
	}
	return r.exec.Run(ctx, c)
}

// A file that vanishes as a commit's add reads it: the refusal is git's,
// and says that nothing was changed and the same call may be made again.
func TestACommitOverAVanishingFileSaysItCanBeTriedAgain(t *testing.T) {
	r := &failingAdd{stderr: "error: open(\"gone.txt\"): No such file or directory\nerror: unable to index file 'gone.txt'\nfatal: adding files failed\n"}
	f := newFixture(t, func(f *enginetest.Fixture) {
		r.exec = gitws.Exec{Path: enginetest.GitBin(t)}
		g, err := gitws.New(gitws.Options{Hidden: gitws.HidesNothing, Runner: r, Home: f.Home, Clock: f.Clock})
		require.NoError(t, err)
		f.Git = g
	})
	f.write(t, "notes.txt", "x\n")
	r.on.Store(true)
	ref := f.refused(t, "git_commit", map[string]any{"message": "all"}, contract.CodeGit)
	assert.Equal(t, "call git_commit again, the same call: a file vanished or was being written as git read it, and nothing was changed", ref.Next)
	assert.Equal(t, "yes", ref.Retry)
}

// skipsNamedAdds runs an add that names paths as a no-op that exits 0, as
// git 2.43.0 does for a long directory name, while on is set.
type skipsNamedAdds struct {
	exec gitws.Exec
	on   atomic.Bool
}

func (r *skipsNamedAdds) Run(ctx context.Context, c gitws.Cmd) (gitws.Result, error) {
	// an add of named paths (their pathspecs are on its input), not the whole tree
	if i := slices.Index(c.Args, "add"); r.on.Load() && i >= 0 && len(c.Stdin) > 0 && string(c.Stdin) != ".\x00" {
		return gitws.Result{}, nil
	}
	return r.exec.Run(ctx, c)
}

// A commit of named paths that git answered without staging is refused as a
// fault of that git, naming the files: never as unreadable, which would send
// the caller to chmod files that are fine.
func TestACommitThatGitDidNotStageSaysToNameEachFile(t *testing.T) {
	r := &skipsNamedAdds{}
	f := newFixture(t, func(f *enginetest.Fixture) {
		r.exec = gitws.Exec{Path: enginetest.GitBin(t)}
		g, err := gitws.New(gitws.Options{Hidden: gitws.HidesNothing, Runner: r, Home: f.Home, Clock: f.Clock})
		require.NoError(t, err)
		f.Git = g
	})
	f.write(t, "dir/a.txt", "x\n")
	r.on.Store(true)
	ref := f.refused(t, "git_commit", map[string]any{"message": "dir", "paths": []any{"dir"}}, contract.CodeGit)
	assert.Contains(t, ref.Reason, "git did not stage these files")
	assert.Equal(t, "nothing was committed: the index and the files are as they were", ref.Now)
	assert.Equal(t, "the git on this machine did not stage the named files (dir/a.txt): call git_commit again naming each file itself in `paths`, or without `paths` to commit every change", ref.Next)
	assert.NotContains(t, ref.Next, "chmod")
	assert.Equal(t, "no", ref.Retry)
}

// A diff of a tree whose files kept changing as git read them may be made
// again shortly, and the refusal says so in its retry too.
func TestATreeThatKeptChangingMayBeTriedAgain(t *testing.T) {
	f, r := changingFixture(t, engine.Snapshots{})
	f.write(t, "calc.go", "package calc\n\n// changed\n")
	r.on.Store(true)
	ref := f.refused(t, "git_diff", nil, contract.CodeGit)
	assert.Equal(t, "yes", ref.Retry)
}

// After a repository with no commit is made inside the tree, on a
// workspace that takes snapshots, shell runs; its result has its snapshot
// and says, beside it, what the snapshot holds nothing of and what that
// loses, in the header a model reads; and the next call says so again.
func TestShellSaysWhatItsSnapshotLeftOutEveryTime(t *testing.T) {
	f := snapFixture(t, engine.Snapshots{})
	f.ok(t, "shell", map[string]any{"command": "git init -q sub && echo x > sub/a.txt"})
	for _, command := range []string{"echo y > notes.txt", "echo z >> notes.txt"} {
		r := f.ok(t, "shell", map[string]any{"command": command})
		assert.NotEmpty(t, r["snapshot"], "%v", r)
		note, _ := r["no_snapshot"].(string)
		assert.Contains(t, note, "the snapshot holds nothing of sub", command)
		assert.Contains(t, note, "restore_files cannot put it back to before this command", command)
		head, _, _ := strings.Cut(contract.TextForm(contract.ToolShell).Render(r), "\n---\n")
		assert.Contains(t, head, "\nno_snapshot: \"the snapshot holds nothing of sub", "the sentence is in the header a model reads")
	}
}
