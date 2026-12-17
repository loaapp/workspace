package gitws_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/engine/fault"
	"github.com/loaapp/workspace/engine/gitws"
)

// A Git that was given no rule for the paths its owner hides commits and
// pushes nothing: it fails closed. A caller that means to hide nothing says
// so (gitws.HidesNothing).
func TestAGitWithNoRuleForHiddenPathsCommitsNothing(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	_, repo, _ := f.open(t, "repo")
	put(t, repo, "x.txt", "x\n")

	bare, err := gitws.New(gitws.Options{Runner: gitws.Exec{Path: gitPath(t)}, Home: dir(t), Clock: f.clock})
	require.NoError(t, err)
	_, _, err = bare.Commit(ctx, repo, gitws.Identity{Name: "t", Email: "t@t"}, "x", nil)
	require.Error(t, err)
	assert.True(t, fault.HasCode(err, gitws.CodeNoHiddenRule), "%v", err)
	_, err = bare.Checkpoint(ctx, repo, gitws.Identity{Name: "t", Email: "t@t"}, "x")
	assert.True(t, fault.HasCode(err, gitws.CodeNoHiddenRule), "%v", err)

	explicit, err := gitws.New(gitws.Options{Hidden: gitws.HidesNothing, Runner: gitws.Exec{Path: gitPath(t)}, Home: dir(t), Clock: f.clock})
	require.NoError(t, err)
	_, changed, err := explicit.Commit(ctx, repo, gitws.Identity{Name: "t", Email: "t@t"}, "x", nil)
	require.NoError(t, err)
	assert.True(t, changed)
}
