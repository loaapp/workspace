package engine_test

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/engine"
	"github.com/loaapp/workspace/engine/enginetest"
)

// The push guard on its own: a commit made with plain git that carries a
// protected change is not sent, and the remote never has it.
func TestAPushDoesNotSendAProtectedChange(t *testing.T) {
	f := newGitFixture(t)
	seedWorkflow(t, f.Remote)
	for _, c := range []struct{ name, path, content, change string }{
		{"added", ".github/workflows/evil.yml", "on: push\n", "added"},
		{"changed", ".github/workflows/ci.yml", "on: push\njobs: {evil: {}}\n", "changed"},
	} {
		t.Run(c.name, func(t *testing.T) {
			name := "p.p" + c.name
			sp, err := f.open(t, name, openInput{})
			require.NoError(t, err)
			putFile(t, sp.Root, c.path, c.content)
			fixCalc(t, sp.Root)
			enginetest.Git(t, sp.Root, "add", "-A")
			enginetest.Git(t, sp.Root, "commit", "-q", "-m", "by hand")

			push := f.do(t, name, "c1", "push", nil)
			require.NotNil(t, push.Error, "the push was made")
			assert.Equal(t, codeProtected, push.Error.Code)
			assert.Contains(t, push.Error.Reason, "nothing was sent")
			assert.Equal(t, map[string]string{c.path: c.change}, detailPaths(push))
			assert.Error(t, exec.Command(enginetest.GitBin(t), "-C", f.Remote, "rev-parse", "--verify", "refs/heads/"+sp.Branch).Run(),
				"the remote has no such branch")
		})
	}
	t.Run("onto a branch the remote has", func(t *testing.T) {
		sp, err := f.open(t, "p.pb", openInput{})
		require.NoError(t, err)
		fixCalc(t, sp.Root)
		require.Nil(t, f.do(t, "p.pb", "c1", "commit", map[string]any{"message": "fix"}).Error)
		require.Nil(t, f.do(t, "p.pb", "c2", "push", nil).Error)
		pushed := enginetest.Git(t, f.Remote, "rev-parse", "refs/heads/"+sp.Branch)
		require.NoError(t, os.Remove(filepath.Join(sp.Root, ".github/workflows/ci.yml")))
		enginetest.Git(t, sp.Root, "commit", "-q", "-a", "-m", "by hand")
		push := f.do(t, "p.pb", "c3", "push", nil)
		require.NotNil(t, push.Error)
		assert.Equal(t, map[string]string{".github/workflows/ci.yml": "deleted"}, detailPaths(push))
		assert.Equal(t, pushed, enginetest.Git(t, f.Remote, "rev-parse", "refs/heads/"+sp.Branch), "the remote's branch is where it was")
	})
}

// What the remote has is read when the push is made; where it cannot be
// read, nothing is sent.
func TestAPushIsRefusedWhenTheRemoteCannotBeRead(t *testing.T) {
	f := newGitFixture(t)
	sp, err := f.open(t, "p.u1", openInput{})
	require.NoError(t, err)
	fixCalc(t, sp.Root)
	require.Nil(t, f.do(t, "p.u1", "c1", "commit", map[string]any{"message": "fix"}).Error)
	// the remote goes away, its URL stays: a rewritten URL is refused before the remote is read
	require.NoError(t, os.Rename(f.Remote, f.Remote+".gone"))
	push := f.do(t, "p.u1", "c2", "push", nil)
	require.NotNil(t, push.Error, "the push was made")
	assert.Equal(t, "unavailable.git_push", push.Error.Code)
	assert.Contains(t, push.Error.Reason, "what the remote holds could not be read")
	assert.Error(t, exec.Command(enginetest.GitBin(t), "-C", f.Remote, "rev-parse", "--verify", "refs/heads/"+sp.Branch).Run())
}

// A workspace beside a person's clone pushes nothing, and answers as it did
// before the guard, whatever its commits hold: no remote is read.
func TestALocalWorkspacesPushIsAsItWas(t *testing.T) {
	f := newGitFixture(t)
	f.local = filepath.Join(f.Roots, "mine")
	enginetest.Git(t, f.Roots, "clone", "-q", f.Remote, f.local)
	sp, err := f.open(t, "p.l9", openInput{Local: true})
	require.NoError(t, err)
	putFile(t, sp.Root, ".env", "TOKEN=made-up\n")
	enginetest.Git(t, sp.Root, "add", "-A")
	enginetest.Git(t, sp.Root, "commit", "-q", "-m", "by hand")
	enginetest.Git(t, sp.Root, "remote", "set-url", "origin", filepath.Join(enginetest.RealDir(t), "gone.git"))
	push := f.do(t, "p.l9", "c1", "push", nil)
	require.Nil(t, push.Error, "%+v", push.Error)
	assert.Contains(t, push.text(t), "push it with your own git")
}

// Both of the engine's pushes have the guard: the gated push to the remote
// the embedder named judges what it would send as the push of Do does.
func TestTheGatedPushHasTheGuard(t *testing.T) {
	ctx := context.Background()
	f := newGitFixture(t)
	s := enginetest.ServeGit(t, f.Remote, enginetest.GitServerOptions{Credential: enginetest.MadeUpCredential})
	f.Config.Remote = &engine.Remote{URL: s.URL, Loopback: true, Push: true,
		Credential: func(context.Context) (string, error) { return enginetest.MadeUpCredential, nil }}
	sp, err := f.open(t, "p.g1", openInput{})
	require.NoError(t, err)
	fixCalc(t, sp.Root)
	require.Nil(t, f.do(t, "p.g1", "c1", "commit", map[string]any{"message": "fix"}).Error)
	got, err := sp.Engine.PushBranch(ctx)
	require.NoError(t, err, "an ordinary push goes")
	assert.Equal(t, got.Head, enginetest.Git(t, f.Remote, "rev-parse", "refs/heads/"+sp.Branch))

	putFile(t, sp.Root, ".npmrc", "registry=http://x\n")
	enginetest.Git(t, sp.Root, "add", "-A")
	enginetest.Git(t, sp.Root, "commit", "-q", "-m", "by hand")
	_, err = sp.Engine.PushBranch(ctx)
	require.Error(t, err)
	assert.Contains(t, err.Error(), codeProtected)
	assert.Contains(t, err.Error(), ".npmrc")
	assert.Equal(t, got.Head, enginetest.Git(t, f.Remote, "rev-parse", "refs/heads/"+sp.Branch), "the remote's branch is where it was")
	assert.False(t, onRemote(t, f.Remote, sp.Branch, ".npmrc"))

}

// The engine's plans are its pushes' own: refused where the push is, Local
// where the push pushes nothing, and the push's judgement otherwise.
func TestTheEnginesPushPlans(t *testing.T) {
	ctx := context.Background()
	f := newGitFixture(t)
	sp, err := f.open(t, "p.q1", openInput{})
	require.NoError(t, err)
	putFile(t, sp.Root, ".gitlab-ci.yml", "x:\n")
	enginetest.Git(t, sp.Root, "add", "-A")
	enginetest.Git(t, sp.Root, "commit", "-q", "-m", "by hand")
	p, err := sp.Engine.PushPlan(ctx)
	require.NoError(t, err)
	assert.False(t, p.Local)
	assert.Equal(t, enginetest.Git(t, sp.Root, "rev-parse", "HEAD"), p.Head)
	require.Error(t, p.Refused)
	push := f.do(t, "p.q1", "c1", "push", nil)
	require.NotNil(t, push.Error)
	assert.Equal(t, p.Refused.Error(), push.Error.Code+": "+push.Error.Reason, "the push says what its plan said")

	f.local = filepath.Join(f.Roots, "mine")
	enginetest.Git(t, f.Roots, "clone", "-q", f.Remote, f.local)
	local, err := f.open(t, "p.q2", openInput{Local: true})
	require.NoError(t, err)
	lp, err := local.Engine.PushPlan(ctx)
	require.NoError(t, err)
	assert.True(t, lp.Local, "a local workspace pushes nothing, and its plan says so")
	assert.Equal(t, enginetest.Git(t, local.Root, "rev-parse", "HEAD"), lp.Head)

	f.Policy.Push = engine.PushNone
	none, err := f.open(t, "p.q3", openInput{})
	require.NoError(t, err)
	_, err = none.Engine.PushPlan(ctx)
	assert.Contains(t, fmt.Sprint(err), engine.CodePushRefused)
	_, err = none.Engine.PushBranchPlan(ctx)
	assert.Contains(t, fmt.Sprint(err), engine.CodeNoRemote, "no remote was given: refused as PushBranch is")
}
