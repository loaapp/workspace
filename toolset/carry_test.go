package toolset_test

import (
	"context"
	"os/exec"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/engine/enginetest"
	"github.com/loaapp/workspace/engine/sandbox"
	"github.com/loaapp/workspace/internal/testenv"
)

// `git_commit` and `git_push` refuse to carry a protected path that was
// added, changed or deleted, with a refusal that has its parts, names the
// paths in its details, and says a way on that works here. This fixture's
// commands are not confined, so a command can put the files back.
func TestGitCommitAndPushDoNotCarryAProtectedPath(t *testing.T) {
	f, _ := gatedFixture(t, enginetest.MadeUpCredential, true)
	head := enginetest.Git(t, f.sp.Root, "rev-parse", "HEAD")
	f.write(t, ".github/workflows/evil.yml", "on: push\n")
	f.write(t, "mine.go", "package calc\n")

	ref := f.refused(t, "git_commit", map[string]any{"message": "mine"}, "auth.forbidden.write")
	assert.Contains(t, ref.Reason, ".github/workflows/evil.yml")
	assert.Equal(t, "nothing was committed: the index and the files are as they were", ref.Now)
	assert.Contains(t, ref.Next, "git_commit with `paths`")
	assert.Contains(t, ref.Next, "`rm -r .github/workflows/evil.yml`", "a command can remove it where commands are not confined")
	assert.Equal(t, "no", ref.Retry)
	assert.Equal(t, map[string]any{"protected_paths": []any{map[string]any{"path": ".github/workflows/evil.yml", "change": "added"}}, "protected_total": 1}, ref.Details)
	assert.Equal(t, head, enginetest.Git(t, f.sp.Root, "rev-parse", "HEAD"))

	// the other file, by name, is committed and pushed; the workflow is not
	got := f.ok(t, "git_commit", map[string]any{"message": "mine", "paths": []any{"mine.go"}})
	assert.Equal(t, true, got["committed"])
	assert.Equal(t, true, f.ok(t, "git_push", nil)["pushed"])

	// a commit made by hand that carries it is not pushed
	enginetest.Git(t, f.sp.Root, "add", "-A")
	enginetest.Git(t, f.sp.Root, "commit", "-q", "-m", "by hand")
	pushed := enginetest.Git(t, f.Remote, "rev-parse", "refs/heads/"+f.sp.Branch)
	ref = f.refused(t, "git_push", nil, "auth.forbidden.write")
	assert.Contains(t, ref.Reason, ".github/workflows/evil.yml")
	assert.Equal(t, "nothing was sent, and the remote's branch is where it was", ref.Now)
	assert.Contains(t, ref.Next, "git_push again")
	assert.Equal(t, map[string]any{"protected_paths": []any{map[string]any{"path": ".github/workflows/evil.yml", "change": "added"}}, "protected_total": 1}, ref.Details)
	assert.Equal(t, pushed, enginetest.Git(t, f.Remote, "rev-parse", "refs/heads/"+f.sp.Branch))
	assert.Error(t, exec.Command(enginetest.GitBin(t), "-C", f.Remote, "cat-file", "-e", "refs/heads/"+f.sp.Branch+":.github/workflows/evil.yml").Run())

	// the way the refusal names works: a commit that takes it out, and the push goes
	enginetest.Git(t, f.sp.Root, "rm", "-q", "-r", ".github")
	enginetest.Git(t, f.sp.Root, "commit", "-q", "-m", "take it out")
	require.Equal(t, true, f.ok(t, "git_push", nil)["pushed"])
	assert.Error(t, exec.Command(enginetest.GitBin(t), "-C", f.Remote, "cat-file", "-e", "refs/heads/"+f.sp.Branch+":.github/workflows/evil.yml").Run())
	assert.False(t, strings.Contains(enginetest.Git(t, f.Remote, "ls-tree", "-r", "--name-only", "refs/heads/"+f.sp.Branch), ".github"))
}

// Under a confinement no tool of the caller's can put a protected file
// back: the file tools refuse it, and a command finds it closed (on Linux,
// as soon as it exists when a command starts; on macOS always). So the
// refusal's way on asks a person and names no command.
func TestUnderAConfinementTheWayOnIsAPerson(t *testing.T) {
	var name string
	probes := sandbox.Detect(context.Background(), sandbox.DetectOptions{GOOS: runtime.GOOS, Temp: t.TempDir()})
	for _, p := range probes {
		if p.Available && p.Name != sandbox.None {
			name = p.Name
		}
	}
	if name == "" {
		testenv.Skip(t, "this machine has no confinement (bubblewrap or Seatbelt) to try")
	}
	f := newFixture(t, func(f *enginetest.Fixture) {
		f.Config.Sandbox, f.Policy.Sandbox = sandbox.NewNode(probes, []string{name}, nil), name
	})
	f.write(t, ".vscode/tasks.json", "{}\n")
	f.write(t, "mine.go", "package calc\n")

	rm := f.ok(t, "shell", map[string]any{"command": "rm -f .vscode/tasks.json; test -e .vscode/tasks.json && echo still-there"})
	assert.Contains(t, rm["output"], "still-there", "a command cannot remove it: %v", rm)

	ref := f.refused(t, "git_commit", map[string]any{"message": "mine"}, "auth.forbidden.write")
	assert.Contains(t, ref.Next, "git_commit with `paths`")
	assert.Contains(t, ref.Next, "ask a person to remove .vscode/tasks.json or commit it himself")
	assert.NotContains(t, ref.Next, "rm ")
	assert.Equal(t, true, f.ok(t, "git_commit", map[string]any{"message": "mine", "paths": []any{"mine.go"}})["committed"])
}
