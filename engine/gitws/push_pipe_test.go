package gitws_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/engine/enginetest"
	"github.com/loaapp/workspace/engine/fault"
	"github.com/loaapp/workspace/engine/gitws"
)

// The mirror and the push of a placed workspace (an embedder's own
// operations) carry a token as the gated operations do: down the pipe,
// when git asks, to the remote's host alone, and in no environment.
func TestTheMirrorAndThePushCarryATokenDownThePipe(t *testing.T) {
	ctx := context.Background()
	bare := enginetest.BareRemote(t)
	s := enginetest.ServeGit(t, bare, enginetest.GitServerOptions{Credential: enginetest.MadeUpCredential})
	run := &kept{next: gitws.Exec{Path: enginetest.GitBin(t)}}
	home := filepath.Join(enginetest.RealDir(t), "home")
	g, err := gitws.New(gitws.Options{Hidden: gitws.HidesNothing, Runner: run, Home: home, Clock: &clock{t: t0}, PATH: "/usr/bin:/bin"})
	require.NoError(t, err)
	cred := gitws.Credential{Secret: enginetest.MadeUpCredential}

	// with none, the remote refuses, and nothing was offered
	_, err = g.Mirror(ctx, s.URL, gitws.Credential{})
	require.True(t, fault.HasCode(err, gitws.CodeFetch), "%v", err)
	assert.Zero(t, s.Credentialed())

	mirror, err := g.Mirror(ctx, s.URL, cred)
	require.NoError(t, err)
	ref, err := g.DefaultBranch(ctx, mirror)
	require.NoError(t, err)
	assert.Equal(t, "main", ref, "the remote's default branch was asked for with the credential too")
	clone := filepath.Join(home, "clones", "w")
	_, err = g.AddWorktree(ctx, mirror, clone, "work/w", "origin/main")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(clone, "mine.go"), []byte("package calc\n"), 0o644))
	head, _, err := g.Commit(ctx, clone, gitws.Identity{Name: "t", Email: "t@t.invalid"}, "Add mine", nil)
	require.NoError(t, err)
	res, err := g.Push(ctx, clone, "work/w", cred)
	require.NoError(t, err)
	assert.Equal(t, head, res.Head)
	assert.Equal(t, s.URL, res.Remote)
	assert.Equal(t, head, enginetest.Git(t, bare, "rev-parse", "refs/heads/work/w"))

	// the server was given it; nothing git was run with, or printed, holds
	// it, and no file of the home does
	assert.Positive(t, s.Credentialed())
	assertNoSecret(t, "what git was run with, or printed", run.everything())
	assertNoSecret(t, "a file of git's home", under(t, home))
	_, err = os.Stat(filepath.Join(home, "bin"))
	assert.True(t, os.IsNotExist(err), "no helper that reads a token from the environment is left in the home")

	// a wrong one is refused, and what is said holds none of it
	_, err = g.Push(ctx, clone, "work/w", gitws.Credential{Secret: "x-access-token:not-the-credential-9911"})
	_ = err // the branch is already there: git may not be asked for a credential at all
	_, err = g.Mirror(ctx, s.URL, gitws.Credential{Secret: "x-access-token:not-the-credential-9911"})
	require.True(t, fault.HasCode(err, gitws.CodeFetch), "%v", err)
	assert.NotContains(t, err.Error(), "not-the-credential-9911")
	assert.NotContains(t, run.everything(), "not-the-credential-9911")
}

// The token is answered for the remote's own host and no other: a remote
// that sends git elsewhere gets it there no credential.
func TestTheMirrorsTokenGoesToItsHostAlone(t *testing.T) {
	ctx := context.Background()
	bare := enginetest.BareRemote(t)
	other := enginetest.ServeGit(t, bare, enginetest.GitServerOptions{Credential: enginetest.MadeUpCredential})
	away := enginetest.ServeGit(t, bare, enginetest.GitServerOptions{RedirectTo: other.Base})
	g, err := gitws.New(gitws.Options{Hidden: gitws.HidesNothing, Runner: gitws.Exec{Path: enginetest.GitBin(t)}, Home: filepath.Join(enginetest.RealDir(t), "home"), Clock: &clock{t: t0}, PATH: "/usr/bin:/bin"})
	require.NoError(t, err)

	_, err = g.Mirror(ctx, away.URL, gitws.Credential{Secret: enginetest.MadeUpCredential})
	require.Error(t, err)
	require.NotEmpty(t, other.Sent(), "the mirror follows a redirect, as git does")
	assert.Zero(t, other.Credentialed(), "and the host it was sent to was given no credential: %+v", other.Sent())
}
