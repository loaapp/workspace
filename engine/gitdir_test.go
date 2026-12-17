package engine_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/engine/enginetest"
	"github.com/loaapp/workspace/engine/sandbox"
	"github.com/loaapp/workspace/internal/testenv"
)

// A placed workspace is a worktree of a mirror: its git directory, and the
// mirror's, are outside its root. Under a confinement a command reads them
// and writes neither: not the configuration, not a hook, not a ref, not the
// index. The push and the mirror of a placed workspace rest on this, since
// they run git on a repository whose configuration they do not look at
// first (docs/decisions/git-credential.md §4, "Arbor's push").
func TestAConfinedCommandWritesNothingOfThePlacedRepository(t *testing.T) {
	f := newShellFixture(t, nil, nil)
	var confined []string
	for _, s := range strategies(t) {
		if s != sandbox.None {
			confined = append(confined, s)
		}
	}
	if len(confined) == 0 {
		testenv.Skip(t, "this machine has no confinement (bubblewrap or Seatbelt) to try")
	}
	// the ways of writing that are tried, given the repository's
	// configuration file and its common directory
	ways := func(config, common string) map[string]string {
		return map[string]string{
			"the repository's configuration": ": >> " + config,
			"the configuration, through git": "git config credential.helper store",
			"a hook":                         "echo '#!/bin/sh' > " + filepath.Join(common, "hooks", "pre-push"),
			"a ref":                          "git branch other",
			"the index, by a commit":         "git -c user.name=t -c user.email=t@t.invalid commit -q --allow-empty -m x",
		}
	}
	// first where nothing is confined, in a fixture of its own: each must
	// be possible there, or its refusal under a confinement proves nothing
	free := newShellFixture(t, nil, nil)
	free.Policy.Sandbox = sandbox.None
	fsp, err := free.open(t, "p.free", openInput{})
	require.NoError(t, err)
	fcommon, err := free.Git.CommonDir(context.Background(), fsp.Root)
	require.NoError(t, err)
	ffiles, err := free.Git.ConfigFiles(context.Background(), fsp.Root)
	require.NoError(t, err)
	require.NotEmpty(t, ffiles)
	for what, script := range ways(ffiles[0], fcommon) {
		out, code := free.run(t, "p.free", "/bin/bash", "-c", script)
		require.Equal(t, 0, code, "an unconfined command could not write %s, so the attempt proves nothing: %s", what, out)
	}

	for i, strategy := range confined {
		t.Run(strategy, func(t *testing.T) {
			f.Policy.Sandbox = strategy
			name := fmt.Sprintf("p.g%d", i)
			sp, err := f.open(t, name, openInput{})
			require.NoError(t, err)
			common, err := f.Git.CommonDir(context.Background(), sp.Root)
			require.NoError(t, err)
			require.NotEmpty(t, common)
			rel, err := filepath.Rel(sp.Root, common)
			require.NoError(t, err)
			require.Contains(t, rel, "..", "the repository's git directory is outside the workspace's root")
			files, err := f.Git.ConfigFiles(context.Background(), sp.Root)
			require.NoError(t, err)
			require.NotEmpty(t, files)
			before, err := os.ReadFile(files[0])
			require.NoError(t, err)

			// reading works
			out, code := f.run(t, name, "/bin/bash", "-c", "git status --short && git log --oneline -1")
			require.Equal(t, 0, code, out)

			// each way of writing, from inside a command
			for what, script := range ways(files[0], common) {
				out, code := f.run(t, name, "/bin/bash", "-c", script)
				assert.NotEqual(t, 0, code, "a confined command could write %s: %s", what, out)
			}
			after, err := os.ReadFile(files[0])
			require.NoError(t, err)
			assert.Equal(t, string(before), string(after), "the configuration is what it was")
			_, err = os.Stat(filepath.Join(common, "hooks", "pre-push"))
			assert.True(t, os.IsNotExist(err), "no hook was made")
			assert.Empty(t, enginetest.Git(t, sp.Root, "branch", "--list", "other"))
		})
	}
}
