package engine_test

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/engine"
	"github.com/loaapp/workspace/engine/enginetest"
	"github.com/loaapp/workspace/engine/gitws"
)

// A path the owner hides from reading (deny_read, the built-in list and the
// policy's) is never committed by the workspace and never pushed by it
// (docs/decisions/2026-12-15-decision-deny-read-git.md).

// hiddenFixture opens workspaces under a policy that hides secrets/**, over a
// remote that tracks secrets/keep.txt already.
func hiddenFixture(t *testing.T) *gitFixture {
	t.Helper()
	f := newGitFixture(t)
	f.Policy = engine.Policy{DenyRead: []string{"secrets/**"}}
	seedFile(t, f.Remote, "secrets/keep.txt", "made up\n")
	return f
}

// seedFile puts a file on the remote's main.
func seedFile(t *testing.T, remote, rel, content string) {
	t.Helper()
	scratch := filepath.Join(enginetest.RealDir(t), "scratch")
	enginetest.Git(t, filepath.Dir(scratch), "clone", "-q", remote, scratch)
	putFile(t, scratch, rel, content)
	enginetest.Git(t, scratch, "add", "-A")
	enginetest.Git(t, scratch, "commit", "-q", "-m", "seed "+rel)
	enginetest.Git(t, scratch, "push", "-q", "origin", "HEAD:main")
}

func tree(t *testing.T, root string) string {
	return enginetest.Git(t, root, "ls-tree", "-r", "--name-only", "HEAD")
}

// everywhere is every byte a reply says: its result, its fact, its refusal.
func everywhere(t *testing.T, r reply) string {
	t.Helper()
	raw, err := json.Marshal(r)
	require.NoError(t, err)
	return string(raw)
}

// neverNamed fails where a reply says a hidden path or a pattern that hides
// one: a hidden path is counted, and never named, to anyone.
func neverNamed(t *testing.T, r reply, leaks ...string) {
	t.Helper()
	all := everywhere(t, r)
	for _, leak := range append(leaks, "deny_read") {
		assert.NotContains(t, all, leak)
	}
}

// A checkpoint leaves a hidden path out of the commit and counts it, every
// time; it names a protected one, and a hidden one nowhere.
func TestACheckpointLeavesAHiddenPathOutAndCountsIt(t *testing.T) {
	f := hiddenFixture(t)
	sp, err := f.open(t, "h.a1", openInput{})
	require.NoError(t, err)
	fixCalc(t, sp.Root)
	putFile(t, sp.Root, "server.pem", "made up\n")
	putFile(t, sp.Root, "secrets/db.txt", "made up\n")

	cp := f.do(t, "h.a1", "c1", "checkpoint", map[string]any{"reason": "a turn"})
	require.Nil(t, cp.Error, "%+v", cp.Error)
	assert.JSONEq(t, `2`, string(cp.Result["left_out_total"]))
	assert.JSONEq(t, `[]`, string(cp.Result["left_out"]), "a hidden path is in no list")
	assert.JSONEq(t, `2`, string(cp.Result["left_out_hidden"]))
	assert.Contains(t, string(cp.Result["text"]), "2 hidden path(s)")
	neverNamed(t, cp, "secrets/db.txt", "server.pem", "secrets/**", "*.pem")
	assert.JSONEq(t, `true`, string(cp.Result["only_left_out"]), "after the commit the tree is dirty only by them")
	assert.Equal(t, "calc.go", enginetest.Git(t, sp.Root, "show", "--name-only", "--format=", "HEAD"))
	assert.FileExists(t, filepath.Join(sp.Root, "server.pem"))
}

// A file staged by an earlier operation that stopped half way is judged where
// it is, in the index, and not carried.
func TestACheckpointDoesNotCarryAHiddenPathAnEarlierOperationStaged(t *testing.T) {
	f := hiddenFixture(t)
	sp, err := f.open(t, "h.b1", openInput{})
	require.NoError(t, err)
	fixCalc(t, sp.Root)
	putFile(t, sp.Root, "server.pem", "made up\n")
	enginetest.Git(t, sp.Root, "add", "server.pem")

	cp := f.do(t, "h.b1", "c1", "checkpoint", map[string]any{"reason": "a turn"})
	require.Nil(t, cp.Error, "%+v", cp.Error)
	assert.NotContains(t, tree(t, sp.Root), "server.pem")
	assert.JSONEq(t, `1`, string(cp.Result["left_out_hidden"]))
	neverNamed(t, cp, "server.pem")
}

// The model's own commit is refused for a hidden path, naming it, as it is
// for a protected one; paths that leave it out commit what is left.
func TestACommitIsRefusedForAHiddenPathAndPathsLeaveItOut(t *testing.T) {
	f := hiddenFixture(t)
	sp, err := f.open(t, "h.c1", openInput{})
	require.NoError(t, err)
	fixCalc(t, sp.Root)
	putFile(t, sp.Root, "secrets/db.txt", "made up\n")
	before := enginetest.Git(t, sp.Root, "rev-parse", "HEAD")

	c := f.do(t, "h.c1", "c1", "commit", map[string]any{"message": "all"})
	require.NotNil(t, c.Error, "the commit was made")
	assert.Equal(t, codeProtected, c.Error.Code)
	neverNamed(t, c, "secrets/db.txt", "secrets/**")
	assert.Equal(t, 1, hiddenTotal(c))
	assert.NotContains(t, c.Error.Reason, "made up", "never content")
	assert.Equal(t, before, enginetest.Git(t, sp.Root, "rev-parse", "HEAD"))

	ok := f.do(t, "h.c1", "c2", "commit", map[string]any{"message": "calc", "paths": []string{"calc.go"}})
	require.Nil(t, ok.Error, "%+v", ok.Error)
	assert.NotContains(t, tree(t, sp.Root), "secrets/db.txt")

	// staged by hand: judged in the index
	enginetest.Git(t, sp.Root, "add", "secrets/db.txt")
	again := f.do(t, "h.c1", "c3", "commit", map[string]any{"message": "again", "paths": []string{"secrets/db.txt"}})
	require.NotNil(t, again.Error)
	assert.Equal(t, "auth.forbidden.deny_read", again.Error.Code, "a path the owner hides is refused as a file tool refuses it")
}

// A hidden file that is tracked already and changed or deleted in the tree is
// left out of a checkpoint: the commit records neither its new content nor
// its deletion.
func TestACheckpointRecordsNothingOfATrackedHiddenPathChangedOrDeleted(t *testing.T) {
	f := hiddenFixture(t)
	sp, err := f.open(t, "h.d1", openInput{})
	require.NoError(t, err)
	require.Equal(t, "made up", enginetest.Git(t, sp.Root, "show", "HEAD:secrets/keep.txt"))
	putFile(t, sp.Root, "secrets/keep.txt", "changed in the tree\n")
	fixCalc(t, sp.Root)

	cp := f.do(t, "h.d1", "c1", "checkpoint", map[string]any{"reason": "a turn"})
	require.Nil(t, cp.Error, "%+v", cp.Error)
	assert.JSONEq(t, `[]`, string(cp.Result["left_out"]))
	assert.JSONEq(t, `1`, string(cp.Result["left_out_hidden"]))
	neverNamed(t, cp, "secrets/keep.txt")
	assert.Equal(t, "made up", enginetest.Git(t, sp.Root, "show", "HEAD:secrets/keep.txt"), "the commit records the old content")

	require.NoError(t, os.Remove(filepath.Join(sp.Root, "secrets/keep.txt")))
	putFile(t, sp.Root, "calc2.go", "package calc\n")
	cp = f.do(t, "h.d1", "c2", "checkpoint", map[string]any{"reason": "again"})
	require.Nil(t, cp.Error, "%+v", cp.Error)
	assert.JSONEq(t, `1`, string(cp.Result["left_out_hidden"]))
	neverNamed(t, cp, "secrets/keep.txt")
	assert.Contains(t, tree(t, sp.Root), "secrets/keep.txt", "no deletion is recorded")
	assert.Contains(t, tree(t, sp.Root), "calc2.go")
}

// A push is refused for a commit that adds, changes or deletes a hidden path,
// whoever made the commit, and sends nothing; a tracked hidden file the
// commits do not touch is no finding.
func TestAPushIsRefusedForACommitCarryingAHiddenPath(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		name, change string
		do           func(t *testing.T, root string)
	}{
		{"added", "added", func(t *testing.T, root string) { putFile(t, root, "secrets/new.txt", "made up\n") }},
		{"changed", "changed", func(t *testing.T, root string) { putFile(t, root, "secrets/keep.txt", "changed\n") }},
		{"deleted", "deleted", func(t *testing.T, root string) {
			require.NoError(t, os.Remove(filepath.Join(root, "secrets/keep.txt")))
		}},
		{"a built-in name", "added", func(t *testing.T, root string) { putFile(t, root, "deploy.pem", "made up\n") }},
	} {
		t.Run(c.name, func(t *testing.T) {
			f, _ := saveFixtureFor(t)
			sp, err := f.open(t, "h.e-"+strings.ReplaceAll(c.name, " ", "_"), openInput{})
			require.NoError(t, err)
			c.do(t, sp.Root)
			enginetest.Git(t, sp.Root, "add", "-A")
			enginetest.Git(t, sp.Root, "commit", "-q", "-m", "by hand")

			push := f.do(t, "h.e-"+strings.ReplaceAll(c.name, " ", "_"), "c1", "push", nil)
			require.NotNil(t, push.Error, "the push was made")
			assert.Equal(t, codeProtected, push.Error.Code)
			assert.Contains(t, push.Error.Reason, "nothing was sent")
			assert.Equal(t, 1, hiddenTotal(push), "a count, and the change %s is no name", c.change)
			neverNamed(t, push, "secrets/new.txt", "secrets/keep.txt", "deploy.pem", "secrets/**", "*.pem")
			_, perr := sp.Engine.PushBranch(ctx)
			require.Error(t, perr)
			assert.Contains(t, perr.Error(), codeProtected)
			assert.Empty(t, remoteBranch(t, f.Remote, sp.Branch), "the remote has no such branch")
		})
	}
	t.Run("an unchanged tracked one", func(t *testing.T) {
		f, _ := saveFixtureFor(t)
		sp, err := f.open(t, "h.e9", openInput{})
		require.NoError(t, err)
		fixCalc(t, sp.Root)
		enginetest.Git(t, sp.Root, "add", "-A")
		enginetest.Git(t, sp.Root, "commit", "-q", "-m", "calc")
		_, err = sp.Engine.PushBranch(ctx)
		require.NoError(t, err)
	})
}

// saveFixtureFor is the hidden fixture over a git server the engine pushes to.
func saveFixtureFor(t *testing.T) (*gitFixture, *enginetest.GitServer) {
	t.Helper()
	f := hiddenFixture(t)
	s := enginetest.ServeGit(t, f.Remote, enginetest.GitServerOptions{Credential: enginetest.MadeUpCredential})
	f.Config.Remote = &engine.Remote{URL: s.URL, Loopback: true, Push: true,
		Credential: func(context.Context) (string, error) { return enginetest.MadeUpCredential, nil }}
	return f, s
}

// remoteBranch is the commit the remote's branch is at, "" where it has none.
func remoteBranch(t *testing.T, remote, branch string) string {
	t.Helper()
	out, err := exec.Command(enginetest.GitBin(t), "-C", remote, "rev-parse", "--verify", "-q", "refs/heads/"+branch).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// ---- the review's holes -------------------------------------------------------------------------

// A hidden file that one commit adds and a later one deletes is in the
// history that is sent, with its content in the pack: a hidden path is about
// what may leave the machine, so every commit sent is judged, not only the
// head's tree (a protected path is about what may be changed on the remote,
// which the head decides).
func TestAPushIsRefusedForAHiddenPathAddedAndLaterDeleted(t *testing.T) {
	ctx := context.Background()
	f, _ := saveFixtureFor(t)
	sp, err := f.open(t, "h.f1", openInput{})
	require.NoError(t, err)
	putFile(t, sp.Root, "secrets/new.txt", "made up\n")
	enginetest.Git(t, sp.Root, "add", "-A")
	enginetest.Git(t, sp.Root, "commit", "-q", "-m", "add it")
	added := enginetest.Git(t, sp.Root, "rev-parse", "--short", "HEAD")
	require.NoError(t, os.Remove(filepath.Join(sp.Root, "secrets/new.txt")))
	enginetest.Git(t, sp.Root, "add", "-A")
	enginetest.Git(t, sp.Root, "commit", "-q", "-m", "delete it")

	_, err = sp.Engine.PushBranch(ctx)
	require.Error(t, err, "its blob would be in the pack")
	assert.Contains(t, err.Error(), codeProtected)
	assert.Contains(t, err.Error(), added, "the commit is named")
	assert.NotContains(t, err.Error(), "secrets/new.txt", "the reason to a model names no hidden path")
	assert.Empty(t, remoteBranch(t, f.Remote, sp.Branch), "nothing was sent")
}

// A merge brings a side's history: each of its commits is judged.
func TestAPushIsRefusedForAHiddenPathInAMergedSideHistory(t *testing.T) {
	ctx := context.Background()
	f, _ := saveFixtureFor(t)
	sp, err := f.open(t, "h.f2", openInput{})
	require.NoError(t, err)
	base := enginetest.Git(t, sp.Root, "rev-parse", "HEAD")
	enginetest.Git(t, sp.Root, "checkout", "-q", "-b", "side")
	putFile(t, sp.Root, "secrets/side.txt", "made up\n")
	enginetest.Git(t, sp.Root, "add", "-A")
	enginetest.Git(t, sp.Root, "commit", "-q", "-m", "side adds")
	require.NoError(t, os.Remove(filepath.Join(sp.Root, "secrets/side.txt")))
	enginetest.Git(t, sp.Root, "add", "-A")
	enginetest.Git(t, sp.Root, "commit", "-q", "-m", "side removes")
	enginetest.Git(t, sp.Root, "checkout", "-q", sp.Branch)
	fixCalc(t, sp.Root)
	enginetest.Git(t, sp.Root, "commit", "-q", "-a", "-m", "mine")
	enginetest.Git(t, sp.Root, "merge", "-q", "--no-ff", "-m", "merge", "side")
	require.NotEqual(t, base, enginetest.Git(t, sp.Root, "rev-parse", "HEAD"))

	_, err = sp.Engine.PushBranch(ctx)
	require.Error(t, err)
	assert.Contains(t, err.Error(), codeProtected)
	assert.Empty(t, remoteBranch(t, f.Remote, sp.Branch))
}

// What leaves the machine is judged by every spelling the owner's volume
// might fold: case and trailing dots and spaces, on a case-sensitive volume
// too.
func TestHiddenPathsAreJudgedWithCaseFoldedAnywhere(t *testing.T) {
	f := hiddenFixture(t)
	sp, err := f.open(t, "h.g1", openInput{})
	require.NoError(t, err)
	fixCalc(t, sp.Root)
	putFile(t, sp.Root, "Server.PEM", "made up\n")
	putFile(t, sp.Root, "Secrets/x.txt", "made up\n")
	putFile(t, sp.Root, "dotted.pem.", "made up\n")
	cp := f.do(t, "h.g1", "c1", "checkpoint", map[string]any{"reason": "a turn"})
	require.Nil(t, cp.Error, "%+v", cp.Error)
	assert.JSONEq(t, `3`, string(cp.Result["left_out_total"]))
	assert.JSONEq(t, `3`, string(cp.Result["left_out_hidden"]))
	neverNamed(t, cp, "Server.PEM", "Secrets/x.txt", "dotted.pem")
	assert.Equal(t, "calc.go", enginetest.Git(t, sp.Root, "show", "--name-only", "--format=", "HEAD"))
}

// A refusal says how many paths the owner's policy hides and the way on, and
// names no hidden path and no pattern, in its reason or in its details: the
// embedder is told no more than a model.
func TestARefusalToAModelNamesNoHiddenPathAndNoPattern(t *testing.T) {
	f := hiddenFixture(t)
	sp, err := f.open(t, "h.h1", openInput{})
	require.NoError(t, err)
	putFile(t, sp.Root, "secrets/db.txt", "made up\n")
	putFile(t, sp.Root, "server.pem", "made up\n")
	c := f.do(t, "h.h1", "c1", "commit", map[string]any{"message": "all"})
	require.NotNil(t, c.Error)
	for _, leak := range []string{"secrets/db.txt", "server.pem", "secrets/**", "*.pem", "deny_read"} {
		assert.NotContains(t, c.Error.Reason, leak)
	}
	assert.Contains(t, c.Error.Reason, "2 paths")
	assert.Contains(t, c.Error.Reason, "paths", "the way on")
	assert.Equal(t, 2, hiddenTotal(c))
	neverNamed(t, c, "secrets/db.txt", "server.pem", "secrets/**", "*.pem")
	_ = sp
}

// A checkout is refused where it would destroy a hidden file the tree tracks
// and has changed, and not for a stray one, which a reset does not touch.
func TestACheckoutIsRefusedOnlyWhereItWouldDestroyAHiddenFile(t *testing.T) {
	f := hiddenFixture(t)
	sp, err := f.open(t, "h.i1", openInput{})
	require.NoError(t, err)
	base := sp.Placed.Head
	fixCalc(t, sp.Root)
	require.Nil(t, f.do(t, "h.i1", "c1", "commit", map[string]any{"message": "fix"}).Error)

	putFile(t, sp.Root, "stray.pem", "made up\n")
	co := f.do(t, "h.i1", "c2", "checkout", map[string]any{"ref": base})
	require.Nil(t, co.Error, "an untracked hidden file does not block a checkout: %+v", co.Error)
	assert.FileExists(t, filepath.Join(sp.Root, "stray.pem"), "and is not touched")

	putFile(t, sp.Root, "secrets/keep.txt", "changed in the tree\n")
	co = f.do(t, "h.i1", "c3", "checkout", map[string]any{"ref": enginetest.Git(t, sp.Root, "rev-parse", "HEAD")})
	require.NotNil(t, co.Error, "a tracked hidden file changed in the tree would be destroyed")
	assert.Equal(t, codeProtected, co.Error.Code)
	b, _ := os.ReadFile(filepath.Join(sp.Root, "secrets/keep.txt"))
	assert.Equal(t, "changed in the tree\n", string(b))
}

// A snapshot holds the whole tree, hidden files included, and stays local; a
// checkout of one would put them in the branch, so it is refused and says what
// puts a snapshot back.
func TestACheckoutOfASnapshotRefIsRefused(t *testing.T) {
	ctx := context.Background()
	f := hiddenFixture(t)
	f.Config.Snapshots = &engine.Snapshots{}
	sp, err := f.open(t, "h.j1", openInput{})
	require.NoError(t, err)
	putFile(t, sp.Root, "secrets/db.txt", "made up\n")
	taken, err := sp.Engine.SnapshotAtStart(ctx)
	require.NoError(t, err)
	require.NotEmpty(t, taken.Snapshot.ID, taken.None)
	ref := enginetest.Git(t, sp.Root, "for-each-ref", "--format=%(refname)", "refs/workspace/")
	require.NotEmpty(t, ref)
	tip := enginetest.Git(t, sp.Root, "rev-parse", ref)
	for _, r := range []string{ref, tip} {
		co := f.do(t, "h.j1", "c-"+r[:8], "checkout", map[string]any{"ref": r})
		require.NotNil(t, co.Error, "%s", r)
		assert.Contains(t, co.Error.Reason, "restore_files")
	}
}

// A hidden directory of thousands of tracked files does not make the
// commands that name them too long for the machine.
func TestACheckpointOverThousandsOfTrackedHiddenFiles(t *testing.T) {
	f := hiddenFixture(t)
	sp, err := f.open(t, "h.k1", openInput{})
	require.NoError(t, err)
	const n = 30000
	for i := 0; i < n; i++ {
		putFile(t, sp.Root, filepath.Join("secrets", "d", "a-rather-long-directory-name", "file-number-"+strconv.Itoa(i)+".txt"), "one\n")
	}
	enginetest.Git(t, sp.Root, "add", "-A")
	enginetest.Git(t, sp.Root, "commit", "-q", "-m", "by hand")
	for i := 0; i < n; i++ {
		putFile(t, sp.Root, filepath.Join("secrets", "d", "a-rather-long-directory-name", "file-number-"+strconv.Itoa(i)+".txt"), "two\n")
	}
	fixCalc(t, sp.Root)
	cp := f.do(t, "h.k1", "c1", "checkpoint", map[string]any{"reason": "a turn"})
	require.Nil(t, cp.Error, "%+v", cp.Error)
	assert.JSONEq(t, strconv.Itoa(n), string(cp.Result["left_out_total"]))
	assert.Equal(t, "calc.go", enginetest.Git(t, sp.Root, "show", "--name-only", "--format=", "HEAD"))
}

// hiddenTotal is how many hidden paths a refusal counts.
func hiddenTotal(r reply) int {
	if r.Error == nil {
		return 0
	}
	for _, d := range r.Error.Details {
		if d.Code == "hidden_total" {
			n, _ := strconv.Atoi(d.Value)
			return n
		}
	}
	return 0
}

// status and diff list what a tool may name and count the rest: an untracked
// hidden file, a tracked one changed, and a hidden directory's, with no name
// and no line of their content.
func TestStatusAndDiffCountHiddenPathsAndNameNone(t *testing.T) {
	f := hiddenFixture(t)
	sp, err := f.open(t, "h.s1", openInput{})
	require.NoError(t, err)
	fixCalc(t, sp.Root)
	putFile(t, sp.Root, "server.pem", "HIDDEN-CONTENT\n")
	putFile(t, sp.Root, "secrets/db.txt", "HIDDEN-CONTENT\n")
	putFile(t, sp.Root, "secrets/keep.txt", "HIDDEN-CONTENT\n")

	st := f.do(t, "h.s1", "c1", "status", nil)
	require.Nil(t, st.Error, "%+v", st.Error)
	assert.JSONEq(t, `3`, string(st.Result["hidden"]))
	assert.Contains(t, string(st.Result["text"]), "calc.go")
	assert.Contains(t, string(st.Result["text"]), "and 3 hidden path(s)")
	assert.JSONEq(t, `true`, string(st.Result["dirty"]))
	neverNamed(t, st, "server.pem", "secrets", "HIDDEN-CONTENT", "*.pem")

	d := f.do(t, "h.s1", "c2", "diff", nil)
	require.Nil(t, d.Error, "%+v", d.Error)
	assert.JSONEq(t, `3`, string(d.Result["hidden"]))
	assert.Contains(t, string(d.Result["text"]), "calc.go")
	assert.Contains(t, string(d.Result["text"]), "and 3 hidden path(s)")
	neverNamed(t, d, "server.pem", "secrets", "HIDDEN-CONTENT", "*.pem")

	// a diff of the one hidden path says nothing of it but that it is left out
	one := f.do(t, "h.s1", "c3", "diff", map[string]any{"path": "server.pem"})
	require.NotNil(t, one.Error, "a hidden path is refused as a file tool refuses it, not answered with a count")
	assert.Equal(t, "auth.forbidden.deny_read", one.Error.Code)
	assert.NotContains(t, everywhere(t, one), "HIDDEN-CONTENT")

	// and a diff of two commits, one of which holds a hidden file tracked
	enginetest.Git(t, sp.Root, "add", "-A", "-f")
	enginetest.Git(t, sp.Root, "-c", "user.name=t", "-c", "user.email=t@workspace.invalid", "commit", "-q", "-m", "by hand")
	between := f.do(t, "h.s1", "c4", "diff", map[string]any{"ref": "HEAD~1..HEAD"})
	require.Nil(t, between.Error, "%+v", between.Error)
	assert.JSONEq(t, `3`, string(between.Result["hidden"]))
	neverNamed(t, between, "server.pem", "secrets", "HIDDEN-CONTENT")
}

// A checkout refused for a hidden file the tree tracks counts it, as a commit
// does, and names none.
func TestACheckoutRefusalNamesNoHiddenPath(t *testing.T) {
	f := hiddenFixture(t)
	sp, err := f.open(t, "h.s2", openInput{})
	require.NoError(t, err)
	putFile(t, sp.Root, "secrets/keep.txt", "changed in the tree\n")
	co := f.do(t, "h.s2", "c1", "checkout", map[string]any{"ref": "HEAD"})
	require.NotNil(t, co.Error)
	assert.Equal(t, 1, hiddenTotal(co))
	neverNamed(t, co, "secrets", "secrets/**")
}

// What a command changed and what a restore put back count the paths the
// owner hides and name none.
func TestWhatAProcessChangedAndARestoreCountHiddenPathsAndNameNone(t *testing.T) {
	f, e := snapFixture(t, engine.Snapshots{})
	ctx := context.Background()
	p := run(t, e, "echo made > made.txt; echo MADE-UP > made-customers.pem")
	changed, hidden, known, err := e.ChangedBy(ctx, p)
	require.NoError(t, err)
	require.True(t, known)
	assert.Equal(t, []gitws.FileStatus{{Path: "made.txt", State: "added"}}, changed)
	assert.Equal(t, 1, hidden)

	r, err := e.Restore(ctx, p.Snapshot)
	require.NoError(t, err)
	assert.Equal(t, []gitws.FileStatus{{Path: "made.txt", State: "deleted"}}, r.Files)
	assert.Equal(t, 1, r.Hidden)
	_ = f
	raw, err := json.Marshal(r)
	require.NoError(t, err)
	assert.NotContains(t, string(raw), "customers")
}

// A rename from a hidden path to a visible one is left out whole: the old
// name is in the diff's header and in the status, and neither shows it.
func TestARenameFromAHiddenPathIsCountedAndNamesNeitherSide(t *testing.T) {
	f := hiddenFixture(t)
	sp, err := f.open(t, "h.s3", openInput{})
	require.NoError(t, err)
	enginetest.Git(t, sp.Root, "mv", "secrets/keep.txt", "moved.txt")
	fixCalc(t, sp.Root)

	d := f.do(t, "h.s3", "c1", "diff", nil)
	require.Nil(t, d.Error, "%+v", d.Error)
	assert.JSONEq(t, `1`, string(d.Result["hidden"]))
	assert.Contains(t, string(d.Result["text"]), "calc.go")
	neverNamed(t, d, "keep.txt", "secrets", "moved.txt")

	st := f.do(t, "h.s3", "c2", "status", nil)
	require.Nil(t, st.Error, "%+v", st.Error)
	assert.JSONEq(t, `1`, string(st.Result["hidden"]))
	neverNamed(t, st, "keep.txt", "secrets", "moved.txt")
}

// A path that is both hidden and protected (the built-in `.env*` is both) is
// counted as hidden and named nowhere: hidden wins, on every surface.
func TestAHiddenAndProtectedPathIsCountedAsHiddenEverywhere(t *testing.T) {
	f := hiddenFixture(t)
	sp, err := f.open(t, "h.b1x", openInput{})
	require.NoError(t, err)
	fixCalc(t, sp.Root)
	putFile(t, sp.Root, ".env.prod-eu", "HIDDEN-CONTENT\n")

	c := f.do(t, "h.b1x", "c1", "commit", map[string]any{"message": "all"})
	require.NotNil(t, c.Error)
	assert.Equal(t, 1, hiddenTotal(c))
	neverNamed(t, c, ".env", "prod-eu", "HIDDEN-CONTENT")

	cp := f.do(t, "h.b1x", "c2", "checkpoint", map[string]any{"reason": "a turn"})
	require.Nil(t, cp.Error, "%+v", cp.Error)
	assert.JSONEq(t, `[]`, string(cp.Result["left_out"]))
	assert.JSONEq(t, `1`, string(cp.Result["left_out_hidden"]))
	neverNamed(t, cp, ".env", "prod-eu")

	// a hidden-and-protected file already tracked and changed, and a checkout
	putFile(t, sp.Root, "secrets/keep.txt", "changed\n")
	co := f.do(t, "h.b1x", "c3", "checkout", map[string]any{"ref": "HEAD"})
	require.NotNil(t, co.Error)
	neverNamed(t, co, "secrets", ".env", "prod-eu")

	// the push of a commit that carries one
	f2, _ := saveFixtureFor(t)
	sp2, err := f2.open(t, "h.b1y", openInput{})
	require.NoError(t, err)
	putFile(t, sp2.Root, ".env.prod-eu", "HIDDEN-CONTENT\n")
	enginetest.Git(t, sp2.Root, "add", "-A", "-f")
	enginetest.Git(t, sp2.Root, "-c", "user.name=t", "-c", "user.email=t@workspace.invalid", "commit", "-q", "-m", "by hand")
	push := f2.do(t, "h.b1y", "c1", "push", nil)
	require.NotNil(t, push.Error)
	assert.Equal(t, 1, hiddenTotal(push))
	neverNamed(t, push, ".env", "prod-eu")
	plan, perr := sp2.Engine.PushPlan(context.Background())
	require.NoError(t, perr)
	raw, _ := json.Marshal(plan)
	assert.NotContains(t, string(raw), "prod-eu", "the push plan names no hidden path either")
	assert.Equal(t, 1, plan.HiddenCount)
	assert.GreaterOrEqual(t, plan.FileCount, plan.HiddenCount)
}

// One counting rule on every surface: the number of distinct hidden paths
// involved. A rename counts the side or sides that are hidden, and names neither.
func TestEverySurfaceCountsTheSameHiddenPaths(t *testing.T) {
	for name, c := range map[string]struct {
		to   string
		want string
	}{
		"hidden to visible": {"moved.txt", "1"},
		"hidden to hidden":  {"secrets/moved.txt", "2"},
	} {
		t.Run(name, func(t *testing.T) {
			f := hiddenFixture(t)
			id := "h.cnt-" + strings.ReplaceAll(name, " ", "_")
			sp, err := f.open(t, id, openInput{})
			require.NoError(t, err)
			enginetest.Git(t, sp.Root, "mv", "secrets/keep.txt", c.to)
			fixCalc(t, sp.Root)

			st := f.do(t, id, "c1", "status", nil)
			d := f.do(t, id, "c2", "diff", nil)
			com := f.do(t, id, "c3", "commit", map[string]any{"message": "all"})
			require.NotNil(t, com.Error)
			cp := f.do(t, id, "c4", "checkpoint", map[string]any{"reason": "a turn"})
			require.Nil(t, cp.Error, "%+v", cp.Error)
			assert.JSONEq(t, c.want, string(st.Result["hidden"]), "status")
			assert.JSONEq(t, c.want, string(d.Result["hidden"]), "diff")
			assert.Equal(t, c.want, strconv.Itoa(hiddenTotal(com)), "commit")
			assert.JSONEq(t, c.want, string(cp.Result["left_out_hidden"]), "checkpoint")
			for _, r := range []reply{st, d, com, cp} {
				neverNamed(t, r, "keep.txt", "moved.txt", "secrets")
			}
		})
	}
}

// A pattern is never tried against hidden names: git_diff's path and
// git_commit's paths are literal, and a path the owner hides is refused as a
// file tool refuses it, so no sequence of probes changes a count the caller
// sees or answers whether a hidden file is there.
func TestNoPatternProbeChangesAHiddenCount(t *testing.T) {
	f := hiddenFixture(t)
	sp, err := f.open(t, "h.probe", openInput{})
	require.NoError(t, err)
	fixCalc(t, sp.Root)
	putFile(t, sp.Root, "id_rsa_prod", "HIDDEN-CONTENT\n")
	putFile(t, sp.Root, "secrets/db.txt", "HIDDEN-CONTENT\n")

	base := f.do(t, "h.probe", "c0", "diff", nil)
	require.Nil(t, base.Error, "%+v", base.Error)
	before := string(base.Result["hidden"])
	for i, p := range []string{"i*", "id_rs?_prod", "[i]d_rsa_prod", "*", ":(glob)**", ":(top)id_rsa_prod", "id_rsa_prod", "id_rsa_prodX", "nothing-here", "secrets/db.txt", "secrets/*"} {
		d := f.do(t, "h.probe", "p"+strconv.Itoa(i), "diff", map[string]any{"path": p})
		if d.Error != nil {
			// a hidden path, or what is no path: refused with what the caller typed
			assert.NotContains(t, everywhere(t, d), "HIDDEN-CONTENT", p)
			continue
		}
		assert.NotContains(t, string(d.Result["hidden"]), "1", "%q answered a count", p)
		assert.JSONEq(t, `null`, nilIfEmpty(d.Result["hidden"]), "%q: a pattern matched nothing, and says so as a clean diff", p)
		neverNamed(t, d, "id_rsa", "db.txt", "HIDDEN-CONTENT")
	}
	for i, p := range []string{"i*", "id_rsa_prod", "secrets/*", "[i]d_rsa_prod"} {
		c := f.do(t, "h.probe", "k"+strconv.Itoa(i), "commit", map[string]any{"message": "probe", "paths": []string{p}})
		if c.Error != nil {
			// what is said is what the caller typed, and no count
			assert.NotContains(t, everywhere(t, c), "HIDDEN-CONTENT", p)
			assert.Equal(t, 0, hiddenTotal(c), "%q: a refusal that counted", p)
		}
	}
	again := f.do(t, "h.probe", "c9", "diff", nil)
	assert.Equal(t, before, string(again.Result["hidden"]), "the probes changed nothing")
}

func nilIfEmpty(raw json.RawMessage) string {
	if len(raw) == 0 {
		return "null"
	}
	return string(raw)
}
