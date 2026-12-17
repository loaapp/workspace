package engine_test

import (
	"context"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/engine"
	"github.com/loaapp/workspace/engine/enginetest"
	"github.com/loaapp/workspace/engine/gitws"
	"github.com/loaapp/workspace/engine/sandbox"
)

// A snapshot that cannot be had is said where the call that needed it is
// answered, every time, and the command runs all the same.

// gitThat runs git, but answers as git that failed with stderr each command
// for which when says so, while on is set.
type gitThat struct {
	exec   gitws.Exec
	on     atomic.Bool
	when   func(gitws.Cmd) bool
	stderr string
}

func (r *gitThat) Run(ctx context.Context, c gitws.Cmd) (gitws.Result, error) {
	if r.on.Load() && r.when(c) {
		return gitws.Result{Exit: 128, Stderr: []byte(r.stderr)}, nil
	}
	return r.exec.Run(ctx, c)
}

func snapFixtureWith(t *testing.T, r *gitThat) *engine.Engine {
	t.Helper()
	f := newProcFixture(t)
	r.exec = gitws.Exec{Path: enginetest.GitBin(t)}
	g, err := gitws.New(gitws.Options{Hidden: gitws.HidesNothing, Runner: r, Home: f.Home, Clock: f.Clock})
	require.NoError(t, err)
	f.Git = g
	f.Config.Snapshots = &engine.Snapshots{Guard: time.Minute}
	openShell(t, f.shellFixture, "p.sn", sandbox.None)
	return f.eng(t, "p.sn")
}

// A snapshot git fails at for a reason the engine does not know: the
// command runs, its result says why there is none and what that loses, and
// the next command, which tries again, says so again. git's own words are
// not in it: they may name a path of this machine.
func TestASnapshotGitFailsAtIsSaidInTheResult(t *testing.T) {
	r := &gitThat{when: func(c gitws.Cmd) bool { return slices.Contains(c.Args, "write-tree") }, stderr: "fatal: the test made this fail"}
	e := snapFixtureWith(t, r)
	r.on.Store(true)
	for _, command := range []string{"echo y > notes.txt", "echo z >> notes.txt"} {
		p := run(t, e, command)
		assert.Equal(t, 0, p.Exit, "the command did not run")
		assert.Empty(t, p.Snapshot)
		assert.Contains(t, p.NoSnapshot, "git could not take the snapshot")
		assert.Contains(t, p.NoSnapshot, "restore_files cannot put the files back to before this command")
		assert.NotContains(t, p.NoSnapshot, "the test made this fail", "git's own words")
	}
	r.on.Store(false)
	p := run(t, e, "true")
	assert.NotEmpty(t, p.Snapshot, "the next command tried again: %s", p.NoSnapshot)
}
