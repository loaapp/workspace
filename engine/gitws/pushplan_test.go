package gitws_test

import (
	"context"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/engine/enginetest"
	"github.com/loaapp/workspace/engine/fault"
	"github.com/loaapp/workspace/engine/gitws"
)

// A push's plan says what the push would send, by the code the push is
// guarded by, and changes nothing: no ref moves and no object comes in.
func TestAPushsPlanIsThePushsOwnJudgement(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	mirror, clone, base := f.open(t, "repo")
	branch := "arbor/s1/repo"
	putIn(t, clone, "a.txt", "a\n")
	_, _, err := f.g.Commit(ctx, clone, f.id, "a", nil)
	require.NoError(t, err)
	head := sh(t, clone, "rev-parse", "HEAD")
	refs, objects := sh(t, clone, "for-each-ref"), sh(t, mirror, "count-objects", "-v")

	p, err := f.g.PlanPush(ctx, clone, branch, gitws.Credential{})
	require.NoError(t, err)
	assert.Equal(t, f.remote, p.Remote)
	assert.Equal(t, branch, p.Branch)
	assert.Equal(t, head, p.Head)
	assert.Empty(t, p.RemoteHead, "the remote has no such branch")
	assert.Equal(t, base, p.Base, "a new branch is judged against the nearest commit the remote has")
	assert.Equal(t, []string{head}, p.Commits)
	assert.Equal(t, 1, p.CommitCount)
	assert.Equal(t, []gitws.PlannedFile{{Path: "a.txt", Change: "added"}}, p.Files)
	assert.Equal(t, 1, p.FileCount)
	assert.NoError(t, p.Refused)
	assert.Equal(t, refs, sh(t, clone, "for-each-ref"), "planning moved no ref")
	assert.Equal(t, objects, sh(t, mirror, "count-objects", "-v"), "and brought in no object")

	_, err = f.g.Push(ctx, clone, branch, gitws.Credential{})
	require.NoError(t, err)
	up, err := f.g.PlanPush(ctx, clone, branch, gitws.Credential{})
	require.NoError(t, err)
	assert.True(t, up.UpToDate)
	assert.Equal(t, head, up.RemoteHead)

	// a merge's commits are all counted; a protected path is flagged first,
	// and the plan's refusal is the push's
	sh(t, clone, "checkout", "-q", "-b", "side", base)
	putIn(t, clone, "s1.txt", "1\n")
	sh(t, clone, "add", "-A")
	sh(t, clone, "commit", "-q", "-m", "s1")
	putIn(t, clone, "s2.txt", "2\n")
	sh(t, clone, "add", "-A")
	sh(t, clone, "commit", "-q", "-m", "s2")
	sh(t, clone, "checkout", "-q", branch)
	putIn(t, clone, ".npmrc", "registry=http://x\n")
	sh(t, clone, "add", "-A")
	sh(t, clone, "commit", "-q", "-m", "npmrc")
	sh(t, clone, "merge", "-q", "--no-edit", "side")
	p, err = f.g.PlanPush(ctx, clone, branch, gitws.Credential{})
	require.NoError(t, err)
	assert.Equal(t, head, p.RemoteHead)
	assert.Equal(t, head, p.Base)
	assert.Equal(t, 4, p.CommitCount, "the .npmrc commit, s1, s2 and the merge")
	assert.Len(t, p.Commits, 4)
	assert.Equal(t, []gitws.PlannedFile{
		{Path: ".npmrc", Change: "added", Protected: true, Why: "`.npmrc` configures a package manager (registries and their tokens)"},
		{Path: "s1.txt", Change: "added"}, {Path: "s2.txt", Change: "added"}}, p.Files)
	require.Error(t, p.Refused)
	_, err = f.g.Push(ctx, clone, branch, gitws.Credential{})
	assert.Equal(t, p.Refused.Error(), err.Error(), "the push is refused with the plan's own fault")
	assert.Equal(t, head, sh(t, f.remote, "rev-parse", "refs/heads/"+branch))

	// a remote that cannot be read has no plan
	// the remote goes away, its URL stays: a rewritten URL is refused before the remote is read
	require.NoError(t, os.Rename(f.remote, f.remote+".gone"))
	_, err = f.g.PlanPush(ctx, clone, branch, gitws.Credential{})
	assert.True(t, fault.HasCode(err, gitws.CodePush), "%v", err)
	assert.Contains(t, err.Error(), "what the remote holds could not be read")
}

// The gated push's plan reads the remote through the gated path, and the
// push asks for the credential once though it reads and then pushes.
func TestAGatedPushsPlan(t *testing.T) {
	ctx := context.Background()
	f := newGated(t)
	s := enginetest.ServeGit(t, f.bare, enginetest.GitServerOptions{Credential: enginetest.MadeUpCredential})
	head := commit(t, f.clone, ".env.example")
	p, err := f.g.PlanPushTo(ctx, f.clone, f.remote(s, enginetest.MadeUpCredential))
	require.NoError(t, err)
	assert.Equal(t, head, p.Head)
	require.Error(t, p.Refused, ".env.example is of the .env family")
	assert.Equal(t, []gitws.PlannedFile{{Path: ".env.example", Change: "added", Protected: true, Why: "`.env*` files hold environment secrets"}}, p.Files)
	f.asked = 0
	_, err = f.g.PushTo(ctx, f.clone, f.remote(s, enginetest.MadeUpCredential))
	assert.True(t, fault.HasCode(err, gitws.CodeProtected), "%v", err)
	assert.Equal(t, 1, f.asked, "asked for once in the operation")
	assert.NotEqual(t, head, sh(t, f.bare, "rev-parse", "refs/heads/main"))
	assertNoSecret(t, "the refusal", err.Error())

	// a commit that takes it out, and the push goes: the remote read and
	// pushed to with one asking
	sh(t, f.clone, "rm", "-q", ".env.example")
	sh(t, f.clone, "commit", "-q", "-m", "take it out")
	f.asked = 0
	got, err := f.g.PushTo(ctx, f.clone, f.remote(s, enginetest.MadeUpCredential))
	require.NoError(t, err)
	assert.Equal(t, got.Head, sh(t, f.bare, "rev-parse", "refs/heads/main"))
	assert.Equal(t, 1, f.asked, "asked for once though the remote was read and then pushed to")
}

// countGarbled answers rev-list --count with what is not a number, and
// runs every other git as it is.
type countGarbled struct{ next gitws.Runner }

func (r countGarbled) Run(ctx context.Context, c gitws.Cmd) (gitws.Result, error) {
	for i, a := range c.Args {
		if a == "rev-list" && i+1 < len(c.Args) && c.Args[i+1] == "--count" {
			return gitws.Result{Stdout: []byte("not a number\n")}, nil
		}
	}
	return r.next.Run(ctx, c)
}

// A count of the commits that git printed and that cannot be read is an
// error, never a plan of zero commits that a person approving the push
// would read.
func TestAPlanWhoseCountCannotBeReadIsAnError(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	_, clone, _ := f.open(t, "repo")
	putIn(t, clone, "a.txt", "a\n")
	_, _, err := f.g.Commit(ctx, clone, f.id, "a", nil)
	require.NoError(t, err)
	g, err := gitws.New(gitws.Options{Hidden: gitws.HidesNothing, Runner: countGarbled{next: gitws.Exec{Path: gitPath(t)}}, Home: f.home, Clock: f.clock, PATH: "/usr/bin:/bin"})
	require.NoError(t, err)

	_, err = g.PlanPush(ctx, clone, "arbor/s1/repo", gitws.Credential{})
	require.Error(t, err, "a count that is not a number made a plan")
	assert.True(t, fault.HasCode(err, fault.CodeInternal), "%v", err)
	assert.Contains(t, err.Error(), "the number of commits")
	_, err = g.Push(ctx, clone, "arbor/s1/repo", gitws.Credential{})
	assert.Error(t, err, "the push went on a count it could not read")
}

// What the push guard judges is the tree at the head against the base, not
// each commit between: a protected path that one commit added and a later
// one removed is in the history that is sent, and is not refused, since
// the files a remote's CI runs are the head's.
func TestThePushJudgesTheHeadsTreeNotEachCommit(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	_, clone, _ := f.open(t, "repo")
	branch := "arbor/s1/repo"
	putIn(t, clone, ".github/workflows/x.yml", "on: push\n")
	sh(t, clone, "add", "-A")
	sh(t, clone, "commit", "-q", "-m", "add a workflow")
	sh(t, clone, "rm", "-q", ".github/workflows/x.yml")
	sh(t, clone, "commit", "-q", "-m", "take it out")

	p, err := f.g.PlanPush(ctx, clone, branch, gitws.Credential{})
	require.NoError(t, err)
	assert.NoError(t, p.Refused)
	assert.Equal(t, 2, p.CommitCount)
	for _, file := range p.Files {
		assert.NotEqual(t, ".github/workflows/x.yml", file.Path, "the plan lists a path the head does not change")
	}
	_, err = f.g.Push(ctx, clone, branch, gitws.Credential{})
	require.NoError(t, err)
	assert.Equal(t, sh(t, clone, "rev-parse", "HEAD"), sh(t, f.remote, "rev-parse", "refs/heads/"+branch))
}
