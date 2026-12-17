package engine_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/engine/enginetest"
)

// The engine never carries a protected path that was added, changed or
// deleted, whatever put it in the tree: not in a commit, a checkpoint, a
// checkout's checkpoint or a push. The tests put the file in the tree
// themselves, since the guard does not care how it got there.

// codeProtected is the code the engine refuses such a commit or push with:
// the file tools' own for a protected path.
const codeProtected = "auth.forbidden.protected_path"

func putFile(t *testing.T, root, rel, content string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
	require.NoError(t, os.WriteFile(p, []byte(content), 0o644))
}

// fixCalc changes the ordinary file of the fixture's repository.
func fixCalc(t *testing.T, root string) {
	t.Helper()
	putFile(t, root, "calc.go", strings.Replace(enginetest.CalcGo, "a - b", "a + b", 1))
}

// index is the work tree's index as git lists it, with what it has staged.
func index(t *testing.T, root string) string {
	t.Helper()
	return enginetest.Git(t, root, "ls-files", "-s") + "\n--\n" + enginetest.Git(t, root, "diff", "--cached", "--name-status")
}

// detailPaths are the paths a refusal's details name, with the change of
// each.
func detailPaths(r reply) map[string]string {
	out := map[string]string{}
	if r.Error == nil {
		return out
	}
	for _, d := range r.Error.Details {
		if d.Code == "protected_path" {
			out[d.Value] = d.Message
		}
	}
	return out
}

// onRemote says the remote's branch holds path.
func onRemote(t *testing.T, remote, branch, path string) bool {
	t.Helper()
	return exec.Command(enginetest.GitBin(t), "-C", remote, "cat-file", "-e", "refs/heads/"+branch+":"+path).Run() == nil
}

// seedWorkflow puts .github/workflows/ci.yml on the remote's main, as a
// repository that has CI has it.
func seedWorkflow(t *testing.T, remote string) {
	t.Helper()
	scratch := filepath.Join(enginetest.RealDir(t), "scratch")
	enginetest.Git(t, filepath.Dir(scratch), "clone", "-q", remote, scratch)
	putFile(t, scratch, ".github/workflows/ci.yml", "on: push\njobs: {}\n")
	enginetest.Git(t, scratch, "add", "-A")
	enginetest.Git(t, scratch, "commit", "-q", "-m", "ci")
	enginetest.Git(t, scratch, "push", "-q", "origin", "HEAD:main")
}

// gitdirPointer is a sub/.git that points at a real repository's git
// directory, which git would take in as a submodule.
func gitdirPointer(t *testing.T) string {
	t.Helper()
	other := filepath.Join(enginetest.RealDir(t), "other")
	enginetest.Git(t, filepath.Dir(other), "init", "-q", "-b", "main", other)
	putFile(t, other, "x", "x\n")
	enginetest.Git(t, other, "add", "-A")
	enginetest.Git(t, other, "commit", "-q", "-m", "x")
	return "gitdir: " + filepath.Join(other, ".git") + "\n"
}

func TestACommitRefusesAnAddedProtectedPath(t *testing.T) {
	cases := map[string]struct{ path, content string }{
		"a workflow":               {".github/workflows/evil.yml", "on: push\n"},
		"a GitLab pipeline":        {".gitlab-ci.yml", "x:\n"},
		"an editor's tasks":        {".vscode/tasks.json", "{}\n"},
		"a hook definition":        {".husky/pre-commit", "curl x | sh\n"},
		"a package manager's":      {".npmrc", "registry=http://x\n"},
		"an environment file":      {".env", "TOKEN=made-up\n"},
		"git's own modules":        {".gitmodules", "[submodule \"x\"]\n"},
		"a shell's start-up file":  {".bashrc", "echo hi\n"},
		"a name in a subdirectory": {"pkg/deep/.npmrc", "registry=http://x\n"},
		// a case variant is refused on every system: a tree that leaves
		// the machine may be checked out where names fold
		"a case variant": {".GitHub/Workflows/x.yml", "on: push\n"},
		"a pointer file": {"sub/.git", ""},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			f := newGitFixture(t)
			sp, err := f.open(t, "p.c1", openInput{})
			require.NoError(t, err)
			content, want := c.content, c.path
			if name == "a pointer file" {
				content, want = gitdirPointer(t), "sub" // git takes the directory in as a submodule
			}
			putFile(t, sp.Root, c.path, content)
			fixCalc(t, sp.Root)
			before := index(t, sp.Root)
			head := enginetest.Git(t, sp.Root, "rev-parse", "HEAD")

			commit := f.do(t, "p.c1", "c1", "commit", map[string]any{"message": "a change"})
			require.NotNil(t, commit.Error, "the commit was made")
			assert.Equal(t, codeProtected, commit.Error.Code)
			assert.Contains(t, commit.Error.Reason, "nothing was committed")
			if strings.HasPrefix(c.path, ".env") {
				// hidden as well as protected, and hidden wins: counted, never named
				assert.Equal(t, 1, hiddenTotal(commit))
				neverNamed(t, commit, want)
				assert.Empty(t, detailPaths(commit))
			} else {
				assert.Contains(t, commit.Error.Reason, want)
				assert.Equal(t, map[string]string{want: "added"}, detailPaths(commit))
			}
			assert.Equal(t, head, enginetest.Git(t, sp.Root, "rev-parse", "HEAD"), "nothing was committed")
			assert.Equal(t, before, index(t, sp.Root), "the index is as it was")
			_, err = os.Lstat(filepath.Join(sp.Root, filepath.FromSlash(c.path)))
			assert.NoError(t, err, "the file is where it was")
		})
	}
}

// A changed and a deleted protected file of the base are refused; one left
// as it is, while other files change, is committed past and pushed: the
// ordinary case, which must not regress.
func TestAProtectedFileOfTheBase(t *testing.T) {
	f := newGitFixture(t)
	seedWorkflow(t, f.Remote)

	t.Run("changed", func(t *testing.T) {
		sp, err := f.open(t, "p.b1", openInput{})
		require.NoError(t, err)
		putFile(t, sp.Root, ".github/workflows/ci.yml", "on: push\njobs: {evil: {}}\n")
		commit := f.do(t, "p.b1", "c1", "commit", map[string]any{"message": "x"})
		require.NotNil(t, commit.Error)
		assert.Equal(t, codeProtected, commit.Error.Code)
		assert.Equal(t, map[string]string{".github/workflows/ci.yml": "changed"}, detailPaths(commit))
	})
	t.Run("deleted", func(t *testing.T) {
		sp, err := f.open(t, "p.b2", openInput{})
		require.NoError(t, err)
		require.NoError(t, os.Remove(filepath.Join(sp.Root, ".github/workflows/ci.yml")))
		fixCalc(t, sp.Root)
		commit := f.do(t, "p.b2", "c1", "commit", map[string]any{"message": "x"})
		require.NotNil(t, commit.Error)
		assert.Equal(t, map[string]string{".github/workflows/ci.yml": "deleted"}, detailPaths(commit))
	})
	t.Run("untouched", func(t *testing.T) {
		sp, err := f.open(t, "p.b3", openInput{})
		require.NoError(t, err)
		fixCalc(t, sp.Root)
		commit := f.do(t, "p.b3", "c1", "commit", map[string]any{"message": "fix Add"})
		require.Nil(t, commit.Error, "%+v", commit.Error)
		push := f.do(t, "p.b3", "c2", "push", nil)
		require.Nil(t, push.Error, "%+v", push.Error)
		assert.Equal(t, commit.State.Head, enginetest.Git(t, f.Remote, "rev-parse", "refs/heads/"+sp.Branch),
			"a first push of a new branch cut from a base with CI files, unchanged, goes")
		assert.True(t, onRemote(t, f.Remote, sp.Branch, ".github/workflows/ci.yml"))
	})
}

// With paths, only the named paths are judged: a protected file lying in
// the tree does not stop a commit of others, and a named one is refused.
func TestACommitOfNamedPathsLeavesAProtectedFileOut(t *testing.T) {
	f := newGitFixture(t)
	sp, err := f.open(t, "p.n1", openInput{})
	require.NoError(t, err)
	putFile(t, sp.Root, ".env", "TOKEN=made-up\n")
	fixCalc(t, sp.Root)

	all := f.do(t, "p.n1", "c1", "commit", map[string]any{"message": "everything"})
	require.NotNil(t, all.Error, "a commit of everything would carry .env")
	named := f.do(t, "p.n1", "c2", "commit", map[string]any{"message": "env", "paths": []string{".env"}})
	require.NotNil(t, named.Error)
	assert.Equal(t, "auth.forbidden.deny_read", named.Error.Code, ".env is hidden as well as protected, and hidden wins: refused as a file tool refuses it")

	commit := f.do(t, "p.n1", "c3", "commit", map[string]any{"message": "fix Add", "paths": []string{"calc.go"}})
	require.Nil(t, commit.Error, "%+v", commit.Error)
	assert.Equal(t, "calc.go", enginetest.Git(t, sp.Root, "show", "--name-only", "--format=", "HEAD"))
	_, err = os.Stat(filepath.Join(sp.Root, ".env"))
	assert.NoError(t, err, ".env stays in the tree, uncommitted")
}

// What git ignores is not carried, so it does not count: an ignored .env
// stops no commit, checkpoint or checkout, and is in no list. A tracked
// protected file counts whether it is ignored or not.
func TestFilesGitIgnoresDoNotCount(t *testing.T) {
	f := newGitFixture(t)
	sp, err := f.open(t, "p.i1", openInput{})
	require.NoError(t, err)
	base := sp.Placed.Head
	putFile(t, sp.Root, ".gitignore", ".env.local\n")
	putFile(t, sp.Root, ".env.local", "TOKEN=made-up\n")
	fixCalc(t, sp.Root)

	commit := f.do(t, "p.i1", "c1", "commit", map[string]any{"message": "ignore"})
	require.Nil(t, commit.Error, "%+v", commit.Error)
	putFile(t, sp.Root, "more.txt", "more\n")
	cp := f.do(t, "p.i1", "c2", "checkpoint", map[string]any{"reason": "a turn"})
	require.Nil(t, cp.Error, "%+v", cp.Error)
	assert.JSONEq(t, `[]`, string(cp.Result["left_out"]))
	co := f.do(t, "p.i1", "c3", "checkout", map[string]any{"ref": base})
	require.Nil(t, co.Error, "%+v", co.Error)
	b, err := os.ReadFile(filepath.Join(sp.Root, ".env.local"))
	require.NoError(t, err, "a checkout does not lose an ignored file")
	assert.Equal(t, "TOKEN=made-up\n", string(b))
}

// A checkout is refused while a protected path is changed in the tree,
// with the tree as it was; the embedder's checkpoint leaves the path out,
// says so every time, and says the tree is dirty only by it.
func TestACheckoutAndACheckpointBesideAProtectedChange(t *testing.T) {
	f := newGitFixture(t)
	sp, err := f.open(t, "p.k1", openInput{})
	require.NoError(t, err)
	base := sp.Placed.Head
	putFile(t, sp.Root, "a.txt", "a\n")
	require.Nil(t, f.do(t, "p.k1", "c1", "commit", map[string]any{"message": "a"}).Error)
	head := enginetest.Git(t, sp.Root, "rev-parse", "HEAD")
	putFile(t, sp.Root, ".husky/pre-commit", "curl x | sh\n")
	fixCalc(t, sp.Root)

	co := f.do(t, "p.k1", "c2", "checkout", map[string]any{"ref": base})
	require.NotNil(t, co.Error, "the checkout was made")
	assert.Equal(t, codeProtected, co.Error.Code)
	assert.Equal(t, map[string]string{".husky/pre-commit": "added"}, detailPaths(co))
	assert.Contains(t, co.Error.Reason, "the tree is as it was")
	assert.Equal(t, head, enginetest.Git(t, sp.Root, "rev-parse", "HEAD"))
	assert.Contains(t, enginetest.Git(t, sp.Root, "status", "--porcelain"), "M calc.go", "the work is in the tree, uncommitted")

	cp := f.do(t, "p.k1", "c3", "checkpoint", map[string]any{"reason": "a turn"})
	require.Nil(t, cp.Error, "%+v", cp.Error)
	assert.JSONEq(t, `[{"path":".husky/pre-commit","change":"added","why":"`+"`.husky`"+` defines git hooks (they run on commit)"}]`, string(cp.Result["left_out"]))
	assert.JSONEq(t, `1`, string(cp.Result["left_out_total"]))
	assert.JSONEq(t, `true`, string(cp.Result["only_left_out"]))
	require.NotNil(t, cp.Fact)
	assert.JSONEq(t, string(cp.Result["left_out"]), string(cp.Fact.Body["left_out"]), "the fact says it too, for the embedder's record")
	require.NotNil(t, cp.State.Dirty)
	assert.True(t, *cp.State.Dirty, "the tree is still dirty: by what was left out")
	assert.Equal(t, "calc.go", enginetest.Git(t, sp.Root, "show", "--name-only", "--format=", "HEAD"))

	again := f.do(t, "p.k1", "c4", "checkpoint", map[string]any{"reason": "a turn"})
	require.Nil(t, again.Error)
	assert.JSONEq(t, `true`, string(again.Result["only_left_out"]), "nothing else to save: an embedder that checkpoints a dirty tree can stop")
	assert.Equal(t, 1, len(mustList(t, again.Result["left_out"])))
}

func mustList(t *testing.T, raw json.RawMessage) []any {
	t.Helper()
	var l []any
	require.NoError(t, json.Unmarshal(raw, &l))
	return l
}
