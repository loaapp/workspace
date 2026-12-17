package gitws_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/engine/fault"
	"github.com/loaapp/workspace/engine/gitws"
)

const longDir = ".conformance-df9f1ced-with-a-long-name-of-forty-plus/commit"

// A commit that names a long directory carries the files in it and never the
// engine's temporary files beside them. git 2.43.0 once staged nothing for
// such a name when the add carried exclude pathspecs; the temporary files are
// now an ignore file's (changing.go).
func TestACommitOfALongNamedDirectoryCarriesItsFiles(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	_, clone, _ := f.open(t, "repo")
	put(t, clone, longDir+"/file.txt", "real\n")
	put(t, clone, longDir+"/.file.txt"+gitws.WriteTemporaryInfix+"x", "in flight\n")
	put(t, clone, longDir+"/"+gitws.CheckTemporaryPrefix+"y.txt", "candidate\n")

	_, changed, err := f.g.Commit(ctx, clone, f.id, "the directory", []string{longDir})
	require.NoError(t, err)
	assert.True(t, changed)
	assert.Equal(t, longDir+"/file.txt", sh(t, clone, "show", "--name-only", "--format=", "HEAD"))
}

// skipsNamedAdds runs an add that names paths as a no-op that exits 0, as
// git 2.43.0 does for a long directory name.
type skipsNamedAdds struct{ next gitws.Runner }

func (s skipsNamedAdds) Run(ctx context.Context, c gitws.Cmd) (gitws.Result, error) {
	// an add of named paths (their pathspecs are on its input), not the whole tree
	if i := slices.Index(c.Args, "add"); i >= 0 && len(c.Stdin) > 0 && string(c.Stdin) != ".\x00" {
		return gitws.Result{}, nil
	}
	return s.next.Run(ctx, c)
}

// A git that exits 0 and stages nothing of the named paths is not believed:
// the commit is refused, naming the files, and the index is as it was.
func TestACommitThatGitDidNotStageIsRefusedNotEmpty(t *testing.T) {
	ctx := context.Background()
	f := newFx(t)
	g, err := gitws.New(gitws.Options{Hidden: gitws.HidesNothing, Runner: skipsNamedAdds{next: gitws.Exec{Path: gitPath(t)}}, Home: dir(t), Clock: f.clock, PATH: "/usr/bin:/bin"})
	require.NoError(t, err)
	mirror, err := g.Mirror(ctx, f.remote, gitws.Credential{})
	require.NoError(t, err)
	clone := dir(t) + "/clone"
	_, err = g.AddWorktree(ctx, mirror, clone, "arbor/s1/skip", "origin/main")
	require.NoError(t, err)
	put(t, clone, longDir+"/file.txt", "real\n")
	before := repository(t, clone)
	head := strings.TrimSpace(sh(t, clone, "rev-parse", "HEAD"))

	_, changed, err := g.Commit(ctx, clone, f.id, "the directory", []string{longDir})
	require.Error(t, err)
	assert.False(t, changed)
	assert.Equal(t, gitws.CodeNotStaged, fault.CodeOf(err), "%v", err)
	assert.Contains(t, err.Error(), longDir+"/file.txt")
	assert.Contains(t, err.Error(), "nothing was committed")
	assert.Equal(t, before, repository(t, clone), "the index is as it was")
	assert.Equal(t, head, strings.TrimSpace(sh(t, clone, "rev-parse", "HEAD")))
}
