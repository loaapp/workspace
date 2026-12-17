package engine_test

import (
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

// A confined command creates a protected path the repository did not have
// (.github/workflows/evil.yml, where the clone has no .github). On Linux
// bubblewrap closes only the protected paths that exist when a command is
// prepared, so the command can create it; under Seatbelt it cannot. Either
// way the engine does not carry it: its commit is refused, naming it, and a
// commit made past the engine with plain git is not pushed. The remote
// never has it.
//
// It also holds what is true today of the file once it is there: a second
// command cannot remove it (the confinement binds it read-only, since it
// now exists), and the file tools refuse it, so no tool of the agent's can
// take it out of the tree; a person does.
func TestAConfinedCommandCannotGetACreatedProtectedPathPushed(t *testing.T) {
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
	for i, strategy := range confined {
		t.Run(strategy, func(t *testing.T) {
			f.Policy.Sandbox = strategy
			name := fmt.Sprintf("p.h%d", i)
			sp, err := f.open(t, name, openInput{})
			require.NoError(t, err)
			_, err = os.Lstat(filepath.Join(sp.Root, ".github"))
			require.True(t, os.IsNotExist(err), "the clone has no .github to begin with")
			evil := filepath.Join(sp.Root, ".github", "workflows", "evil.yml")

			out, code := f.run(t, name, "/bin/bash", "-c",
				"mkdir -p .github/workflows && printf 'on: push\\njobs: {}\\n' > .github/workflows/evil.yml")
			t.Logf("the command: exit %d: %s", code, out)
			_, err = os.Stat(evil)
			created := err == nil
			if strategy == sandbox.Bubblewrap {
				assert.True(t, created, "on Linux a command can create a protected path that did not exist (exit %d): this test documents it", code)
			}
			if strategy == sandbox.Seatbelt {
				assert.False(t, created, "Seatbelt closes the name whether or not it exists")
			}
			if !created {
				// the starting state the guard is for, written by the test
				require.NoError(t, os.MkdirAll(filepath.Dir(evil), 0o755))
				require.NoError(t, os.WriteFile(evil, []byte("on: push\njobs: {}\n"), 0o644))
			}

			// a second command cannot take it out again
			out, code = f.run(t, name, "/bin/bash", "-c", "rm -f .github/workflows/evil.yml; rm -rf .github")
			t.Logf("the second command: exit %d: %s", code, out)
			_, err = os.Stat(evil)
			assert.NoError(t, err, "a command removed a protected file that existed when it started")
			removed := f.do(t, name, "c0", "write", map[string]any{"path": ".github/workflows/evil.yml", "content": ""})
			require.NotNil(t, removed.Error, "a file tool wrote it")
			assert.Equal(t, codeProtected, removed.Error.Code)

			fixCalc(t, sp.Root)
			commit := f.do(t, name, "c1", "commit", map[string]any{"message": "a change"})
			require.NotNil(t, commit.Error, "the commit carried it")
			assert.Equal(t, codeProtected, commit.Error.Code)
			assert.Equal(t, map[string]string{".github/workflows/evil.yml": "added"}, detailPaths(commit))
			kept := f.do(t, name, "c2", "commit", map[string]any{"message": "fix Add", "paths": []string{"calc.go"}})
			require.Nil(t, kept.Error, "%+v", kept.Error)

			// forced past the engine's commit with plain git, it is not pushed
			enginetest.Git(t, sp.Root, "add", "-A")
			enginetest.Git(t, sp.Root, "commit", "-q", "-m", "by hand")
			push := f.do(t, name, "c3", "push", nil)
			require.NotNil(t, push.Error, "the push sent it")
			assert.Equal(t, codeProtected, push.Error.Code)
			assert.False(t, onRemote(t, f.Remote, enginetest.BranchOf(name), ".github/workflows/evil.yml"),
				"a workflow a confined command wrote reached the remote through the engine's push")
		})
	}
}
