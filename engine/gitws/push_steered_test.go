package gitws_test

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/engine/enginetest"
	"github.com/loaapp/workspace/engine/fault"
	"github.com/loaapp/workspace/engine/gitws"
)

// A repository whose own configuration steers where a push goes is not
// pushed from, and is not read from either: the remote's refs are read with
// the push's credential, so a steered read is a steered credential. Neither
// the push nor its plan runs a git that talks to anyone, and the other
// repository is sent nothing.
func TestAPushOfASteeredRepositoryIsRefusedBeforeAnyGitTalks(t *testing.T) {
	ctx := context.Background()
	cred := gitws.Credential{Secret: enginetest.MadeUpCredential}
	for _, c := range []struct {
		name, key string
		set       func(elsewhere, origin string) (key, value string)
	}{
		{"a push URL of its own", "remote.origin.pushurl", func(elsewhere, _ string) (string, string) { return "remote.origin.pushurl", elsewhere }},
		{"a rewritten URL", ".insteadof", func(elsewhere, origin string) (string, string) { return "url." + elsewhere + ".insteadOf", origin }},
		{"a rewritten push URL", ".pushinsteadof", func(elsewhere, origin string) (string, string) { return "url." + elsewhere + ".pushInsteadOf", origin }},
		{"an ssh command", "core.sshcommand", func(string, string) (string, string) { return "core.sshCommand", "false" }},
	} {
		t.Run(c.name, func(t *testing.T) {
			bare := enginetest.BareRemote(t)
			origin := enginetest.ServeGit(t, bare, enginetest.GitServerOptions{Credential: enginetest.MadeUpCredential})
			otherBare := enginetest.BareRemote(t)
			other := enginetest.ServeGit(t, otherBare, enginetest.GitServerOptions{})
			home := filepath.Join(enginetest.RealDir(t), "home")
			g, err := gitws.New(gitws.Options{Hidden: gitws.HidesNothing, Runner: gitws.Exec{Path: enginetest.GitBin(t)}, Home: home, Clock: &clock{t: t0}, PATH: "/usr/bin:/bin"})
			require.NoError(t, err)
			mirror, err := g.Mirror(ctx, origin.URL, cred)
			require.NoError(t, err)
			clone := filepath.Join(home, "clones", "w")
			_, err = g.AddWorktree(ctx, mirror, clone, "work/w", "origin/main")
			require.NoError(t, err)
			putIn(t, clone, "mine.go", "package calc\n")
			_, _, err = g.Commit(ctx, clone, gitws.Identity{Name: "t", Email: "t@t.invalid"}, "Add mine", nil)
			require.NoError(t, err)

			key, value := c.set(other.URL, origin.URL)
			enginetest.Git(t, clone, "config", key, value)
			offered, before := origin.Credentialed(), len(origin.Sent())
			otherRefs := enginetest.Git(t, otherBare, "for-each-ref")
			originRefs := enginetest.Git(t, bare, "for-each-ref")

			_, err = g.PlanPush(ctx, clone, "work/w", cred)
			require.Error(t, err, "the plan was made")
			assert.True(t, fault.HasCode(err, gitws.CodeSteered), "%v", err)
			assert.Contains(t, err.Error(), c.key)
			_, err = g.Push(ctx, clone, "work/w", cred)
			require.Error(t, err, "the push was made")
			assert.True(t, fault.HasCode(err, gitws.CodeSteered), "%v", err)
			assert.Contains(t, err.Error(), c.key)

			assert.Equal(t, offered, origin.Credentialed(), "the credential was offered")
			assert.Len(t, origin.Sent(), before, "the origin was asked something")
			assert.Empty(t, other.Sent(), "the other repository was asked something")
			assert.Equal(t, otherRefs, enginetest.Git(t, otherBare, "for-each-ref"), "the other repository changed")
			assert.Equal(t, originRefs, enginetest.Git(t, bare, "for-each-ref"), "the origin changed")
		})
	}
}

// Workspaces share a bare mirror, and a clone is a worktree of it: a key
// written in the mirror's own configuration steers every clone of it, and
// is refused as one in the clone's.
func TestAPushOfAWorktreeWhoseMirrorIsSteeredIsRefused(t *testing.T) {
	ctx := context.Background()
	cred := gitws.Credential{Secret: enginetest.MadeUpCredential}
	bare := enginetest.BareRemote(t)
	origin := enginetest.ServeGit(t, bare, enginetest.GitServerOptions{Credential: enginetest.MadeUpCredential})
	otherBare := enginetest.BareRemote(t)
	other := enginetest.ServeGit(t, otherBare, enginetest.GitServerOptions{})
	home := filepath.Join(enginetest.RealDir(t), "home")
	g, err := gitws.New(gitws.Options{Hidden: gitws.HidesNothing, Runner: gitws.Exec{Path: enginetest.GitBin(t)}, Home: home, Clock: &clock{t: t0}, PATH: "/usr/bin:/bin"})
	require.NoError(t, err)
	mirror, err := g.Mirror(ctx, origin.URL, cred)
	require.NoError(t, err)
	clone := filepath.Join(home, "clones", "w")
	_, err = g.AddWorktree(ctx, mirror, clone, "work/w", "origin/main")
	require.NoError(t, err)
	putIn(t, clone, "mine.go", "package calc\n")
	_, _, err = g.Commit(ctx, clone, gitws.Identity{Name: "t", Email: "t@t.invalid"}, "Add mine", nil)
	require.NoError(t, err)

	enginetest.Git(t, mirror, "config", "url."+other.URL+".insteadOf", origin.URL)
	offered, before := origin.Credentialed(), len(origin.Sent())
	otherRefs := enginetest.Git(t, otherBare, "for-each-ref")

	_, err = g.PlanPush(ctx, clone, "work/w", cred)
	require.Error(t, err, "the plan was made")
	assert.True(t, fault.HasCode(err, gitws.CodeSteered), "%v", err)
	_, err = g.Push(ctx, clone, "work/w", cred)
	require.Error(t, err, "the push was made")
	assert.True(t, fault.HasCode(err, gitws.CodeSteered), "%v", err)
	assert.Contains(t, err.Error(), ".insteadof")

	assert.Equal(t, offered, origin.Credentialed(), "the credential was offered")
	assert.Len(t, origin.Sent(), before)
	assert.Empty(t, other.Sent())
	assert.Equal(t, otherRefs, enginetest.Git(t, otherBare, "for-each-ref"))
}

// A mirror's origin is the remote it was made for, and a work tree of it is
// pushed to that remote alone: where a command rewrote the mirror's
// remote.origin.url, the push and its plan are refused before anything is
// read, and no credential is offered to either server.
func TestAPushOfAWorktreeWhoseMirrorsOriginWasRewrittenIsRefused(t *testing.T) {
	ctx := context.Background()
	cred := gitws.Credential{Secret: enginetest.MadeUpCredential}
	bare := enginetest.BareRemote(t)
	origin := enginetest.ServeGit(t, bare, enginetest.GitServerOptions{Credential: enginetest.MadeUpCredential})
	otherBare := enginetest.BareRemote(t)
	other := enginetest.ServeGit(t, otherBare, enginetest.GitServerOptions{Credential: enginetest.MadeUpCredential})
	home := filepath.Join(enginetest.RealDir(t), "home")
	g, err := gitws.New(gitws.Options{Hidden: gitws.HidesNothing, Runner: gitws.Exec{Path: enginetest.GitBin(t)}, Home: home, Clock: &clock{t: t0}, PATH: "/usr/bin:/bin"})
	require.NoError(t, err)
	mirror, err := g.Mirror(ctx, origin.URL, cred)
	require.NoError(t, err)
	clone := filepath.Join(home, "clones", "w")
	_, err = g.AddWorktree(ctx, mirror, clone, "work/w", "origin/main")
	require.NoError(t, err)
	putIn(t, clone, "mine.go", "package calc\n")
	_, _, err = g.Commit(ctx, clone, gitws.Identity{Name: "t", Email: "t@t.invalid"}, "Add mine", nil)
	require.NoError(t, err)

	// as it is, the push goes
	_, err = g.PlanPush(ctx, clone, "work/w", cred)
	require.NoError(t, err)

	enginetest.Git(t, mirror, "config", "remote.origin.url", other.URL)
	offered, before := origin.Credentialed(), len(origin.Sent())
	otherRefs, originRefs := enginetest.Git(t, otherBare, "for-each-ref"), enginetest.Git(t, bare, "for-each-ref")

	_, err = g.PlanPush(ctx, clone, "work/w", cred)
	require.Error(t, err, "the plan was made")
	assert.True(t, fault.HasCode(err, gitws.CodeSteered), "%v", err)
	assert.Contains(t, err.Error(), "remote.origin.url")
	_, err = g.Push(ctx, clone, "work/w", cred)
	require.Error(t, err, "the push was made")
	assert.True(t, fault.HasCode(err, gitws.CodeSteered), "%v", err)

	assert.Equal(t, offered, origin.Credentialed())
	assert.Len(t, origin.Sent(), before)
	assert.Empty(t, other.Sent(), "the other server was asked something")
	assert.Zero(t, other.Credentialed())
	assert.Equal(t, otherRefs, enginetest.Git(t, otherBare, "for-each-ref"))
	assert.Equal(t, originRefs, enginetest.Git(t, bare, "for-each-ref"))
}

// A mirror whose configuration steers its fetch, or whose origin is not the
// remote it is asked for, is not fetched, and the credential goes nowhere.
func TestAMirrorThatIsSteeredIsNotFetched(t *testing.T) {
	ctx := context.Background()
	cred := gitws.Credential{Secret: enginetest.MadeUpCredential}
	for _, c := range []struct {
		name string
		set  func(elsewhere, origin string) (key, value string)
		key  string
	}{
		{"a rewritten URL", func(elsewhere, origin string) (string, string) { return "url." + elsewhere + ".insteadOf", origin }, ".insteadof"},
		{"a rewritten origin", func(elsewhere, _ string) (string, string) { return "remote.origin.url", elsewhere }, "remote.origin.url"},
	} {
		t.Run(c.name, func(t *testing.T) {
			bare := enginetest.BareRemote(t)
			origin := enginetest.ServeGit(t, bare, enginetest.GitServerOptions{Credential: enginetest.MadeUpCredential})
			other := enginetest.ServeGit(t, enginetest.BareRemote(t), enginetest.GitServerOptions{})
			g, err := gitws.New(gitws.Options{Hidden: gitws.HidesNothing, Runner: gitws.Exec{Path: enginetest.GitBin(t)}, Home: filepath.Join(enginetest.RealDir(t), "home"), Clock: &clock{t: t0}, PATH: "/usr/bin:/bin"})
			require.NoError(t, err)
			mirror, err := g.Mirror(ctx, origin.URL, cred)
			require.NoError(t, err)
			key, value := c.set(other.URL, origin.URL)
			enginetest.Git(t, mirror, "config", key, value)
			offered, before := origin.Credentialed(), len(origin.Sent())

			_, err = g.Mirror(ctx, origin.URL, cred)
			require.Error(t, err, "the mirror was fetched")
			assert.True(t, fault.HasCode(err, gitws.CodeSteered), "%v", err)
			assert.Contains(t, err.Error(), c.key)
			assert.Equal(t, offered, origin.Credentialed())
			assert.Len(t, origin.Sent(), before)
			assert.Empty(t, other.Sent(), "the other server was asked something")
		})
	}
}
