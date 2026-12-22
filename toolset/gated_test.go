package toolset_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/contract"
	"github.com/loaapp/workspace/engine"
	"github.com/loaapp/workspace/engine/enginetest"
	"github.com/loaapp/workspace/engine/sandbox"
	"github.com/loaapp/workspace/tool"
	"github.com/loaapp/workspace/toolset"
)

// gatedFixture is a workspace whose engine was given the fixture's remote,
// served on this machine by git's own HTTP backend behind a made-up
// credential, with the credential cred ("": none) and leave to push or not.
func gatedFixture(t *testing.T, cred string, push bool) (*fixture, *enginetest.GitServer) {
	t.Helper()
	var s *enginetest.GitServer
	f := newFixture(t, func(f *enginetest.Fixture) {
		s = enginetest.ServeGit(t, f.Remote, enginetest.GitServerOptions{Credential: enginetest.MadeUpCredential})
		f.Config.Remote = &engine.Remote{URL: s.URL, Loopback: true, Push: push}
		if cred != "" {
			f.Config.Remote.Credential = func(context.Context) (string, error) { return cred, nil }
		}
	})
	return f, s
}

func (f *fixture) names() []string {
	var names []string
	for _, d := range f.reg.Defs() {
		names = append(names, d.Name)
	}
	return names
}

func (f *fixture) describes(t *testing.T, name string) string {
	t.Helper()
	for _, d := range f.reg.Defs() {
		if d.Name == name {
			assert.LessOrEqual(t, len(d.Description), 1500, name)
			return d.Description
		}
	}
	t.Fatalf("%s is not listed", name)
	return ""
}

// noSecret fails when text holds the made-up credential in a form it could
// travel in.
func noSecret(t *testing.T, what, text string) {
	t.Helper()
	for _, s := range []string{enginetest.MadeUpToken, base64.StdEncoding.EncodeToString([]byte(enginetest.MadeUpCredential))} {
		assert.NotContains(t, text, s, "%s holds the credential", what)
	}
}

func said(ref *tool.Refusal) string {
	raw, _ := json.Marshal(ref)
	return string(raw)
}

// A tool that cannot work is not listed: no remote, no gated tool; a remote
// and no leave to push, a fetch only; and each description says what is
// true of this workspace.
func TestTheGatedToolsAreListedWhereTheyCanWork(t *testing.T) {
	none := newFixture(t, nil)
	assert.NotContains(t, none.names(), "git_fetch")
	assert.NotContains(t, none.names(), "git_push")

	public, s := gatedFixture(t, "", false)
	assert.Contains(t, public.names(), "git_fetch")
	assert.NotContains(t, public.names(), "git_push")
	d := public.describes(t, "git_fetch")
	assert.Contains(t, d, s.URL)
	assert.Contains(t, d, "holds no credential")

	fetches, _ := gatedFixture(t, enginetest.MadeUpCredential, false)
	assert.NotContains(t, fetches.names(), "git_push", "a credential is not leave to push")
	assert.Contains(t, fetches.describes(t, "git_fetch"), "a credential the workspace holds and you never see")

	both, s := gatedFixture(t, enginetest.MadeUpCredential, true)
	assert.Contains(t, both.names(), "git_push")
	d = both.describes(t, "git_push")
	assert.Contains(t, d, s.URL)
	assert.Contains(t, d, "never forces")
	for _, n := range []string{"git_fetch", "git_push"} {
		noSecret(t, "the description of "+n, both.describes(t, n))
	}
	w := both.ok(t, "workspace", nil)
	assert.Contains(t, w["tools"], "git_push")
	noSecret(t, "workspace", fmt.Sprint(w))

	// an engine is not built with a remote that is not https, or that may
	// be pushed to with no credential
	bad := enginetest.NewFixture(t)
	bad.Config.Remote = &engine.Remote{URL: s.URL}
	_, err := bad.Open(t, "w1", enginetest.Open{})
	assert.ErrorContains(t, err, "not https")
	bad.Config.Remote = &engine.Remote{URL: "https://example.invalid/app.git", Push: true}
	_, err = bad.Open(t, "w2", enginetest.Open{})
	assert.ErrorContains(t, err, "needs a credential")
}

func TestFetchBringsTheRemotesBranchesAndPushSendsTheBranch(t *testing.T) {
	f, s := gatedFixture(t, enginetest.MadeUpCredential, true)
	head := enginetest.Git(t, f.sp.Root, "rev-parse", "HEAD")

	// someone else pushes to main, and makes a branch
	scratch := filepath.Join(enginetest.RealDir(t), "scratch")
	enginetest.Git(t, filepath.Dir(scratch), "clone", "-q", f.Remote, scratch)
	require.NoError(t, os.WriteFile(filepath.Join(scratch, "theirs.go"), []byte("package calc\n"), 0o644))
	enginetest.Git(t, scratch, "add", "-A")
	enginetest.Git(t, scratch, "commit", "-q", "-m", "theirs")
	theirs := enginetest.Git(t, scratch, "rev-parse", "HEAD")
	enginetest.Git(t, scratch, "push", "-q", "origin", "HEAD:main", "HEAD:refs/heads/topic")

	got := f.ok(t, "git_fetch", nil)
	assert.Equal(t, s.URL, got["remote"])
	assert.Equal(t, float64(2), got["total"])
	assert.ElementsMatch(t, []any{
		map[string]any{"ref": "refs/remotes/origin/main", "old": head, "new": theirs},
		map[string]any{"ref": "refs/remotes/origin/topic", "old": "", "new": theirs},
	}, got["moved"])
	assert.Equal(t, head, enginetest.Git(t, f.sp.Root, "rev-parse", "HEAD"), "no branch of the caller's moved")
	assert.Empty(t, f.ok(t, "git_fetch", nil)["moved"], "nothing moved is a result")
	// what was fetched can be compared
	diff := f.ok(t, "git_diff", map[string]any{"from": "HEAD", "to": "origin/main"})
	assert.Contains(t, fmt.Sprint(diff), "theirs.go")

	// the caller's branch is pushed, to the branch of its name
	f.write(t, "mine.go", "package calc\n")
	commit := f.ok(t, "git_commit", map[string]any{"message": "Add mine"})["commit"]
	args, _ := json.Marshal(map[string]any{})
	first := &tool.Call{ID: "push-1"}
	out, ref := f.reg.Call(tool.WithCall(context.Background(), first), "git_push", args)
	require.Nil(t, ref, "%+v", ref)
	assert.JSONEq(t, fmt.Sprintf(`{"remote":%q,"branch":%q,"head":%q,"pushed":true}`, s.URL, f.sp.Branch, commit), string(out))
	assert.Equal(t, commit, enginetest.Git(t, f.Remote, "rev-parse", "refs/heads/"+f.sp.Branch))
	// sent again with its id, the first answer; sent anew, nothing to push
	second := &tool.Call{ID: "push-1"}
	again, ref := f.reg.Call(tool.WithCall(context.Background(), second), "git_push", args)
	require.Nil(t, ref)
	assert.JSONEq(t, string(out), string(again))
	assert.True(t, second.Repeated())
	assert.Equal(t, false, f.ok(t, "git_push", nil)["pushed"])

	noSecret(t, "a result", fmt.Sprint(got)+string(out))
	f.refused(t, "git_fetch", map[string]any{"repo": "elsewhere"}, "not_found.repository")
	f.refused(t, "git_push", map[string]any{"repo": "elsewhere"}, "not_found.repository")
}

// Each way a gated call goes wrong is a refusal that says what a caller
// can do, and none says anything of the credential.
func TestAGatedRefusalSaysWhatACallerCanDo(t *testing.T) {
	// no credential, and the remote asks for one
	public, _ := gatedFixture(t, "", false)
	ref := public.refused(t, "git_fetch", nil, "needs.credential")
	assert.Contains(t, ref.Reason, "holds none")
	assert.Contains(t, ref.Next, "owner")
	assert.Equal(t, tool.RetryNo, ref.Retry)

	// a credential the remote refuses
	wrong, _ := gatedFixture(t, "x-access-token:not-the-credential-9911", true)
	for _, name := range []string{"git_fetch", "git_push"} {
		ref = wrong.refused(t, name, nil, "needs.credential")
		assert.Contains(t, ref.Reason, "refused the credential")
		assert.NotContains(t, said(ref), "not-the-credential-9911")
	}

	f, s := gatedFixture(t, enginetest.MadeUpCredential, true)
	// the remote's branch has moved: no force, and the truth about merging
	scratch := filepath.Join(enginetest.RealDir(t), "scratch")
	enginetest.Git(t, filepath.Dir(scratch), "clone", "-q", f.Remote, scratch)
	require.NoError(t, os.WriteFile(filepath.Join(scratch, "theirs.go"), []byte("package calc\n"), 0o644))
	enginetest.Git(t, scratch, "add", "-A")
	enginetest.Git(t, scratch, "commit", "-q", "-m", "theirs")
	enginetest.Git(t, scratch, "push", "-q", "origin", "HEAD:refs/heads/"+f.sp.Branch)
	theirs := enginetest.Git(t, scratch, "rev-parse", "HEAD")
	f.write(t, "mine.go", "package calc\n")
	f.ok(t, "git_commit", map[string]any{"message": "Add mine"})
	ref = f.refused(t, "git_push", nil, "conflict.git")
	assert.Contains(t, ref.Reason, "never forces")
	assert.Contains(t, ref.Next, "git_fetch")
	assert.Contains(t, ref.Next, "git merge", "this fixture's commands are not confined, so a merge in the shell is possible and is said")
	assert.Equal(t, theirs, enginetest.Git(t, f.Remote, "rev-parse", "refs/heads/"+f.sp.Branch), "the remote's branch is where it was")
	noSecret(t, "the refusal", said(ref))

	// a key of the repository's own that steers
	enginetest.Git(t, f.sp.Root, "config", "http.proxy", "http://127.0.0.1:1")
	before := len(s.Sent())
	for _, name := range []string{"git_fetch", "git_push"} {
		ref = f.refused(t, name, nil, "conflict.git")
		assert.Contains(t, ref.Reason, "http.proxy")
		assert.Contains(t, ref.Next, "owner")
	}
	assert.Len(t, s.Sent(), before, "nothing was sent")
	enginetest.Git(t, f.sp.Root, "config", "--unset", "http.proxy")
	// a partial clone: the refusal says what makes it whole
	enginetest.Git(t, f.sp.Root, "config", "remote.origin.promisor", "true")
	ref = f.refused(t, "git_fetch", nil, "conflict.git")
	assert.Contains(t, ref.Reason, "remote.origin.promisor")
	assert.Contains(t, ref.Next, "git fetch --refetch --no-filter")
	enginetest.Git(t, f.sp.Root, "config", "--unset", "remote.origin.promisor")
	// an embedder that must show something of the repository first, and
	// cannot: nothing is sent
	f.sp.Config.Remote.Before = func(context.Context) error { return errors.New("the server could not show it") }
	ref = f.refused(t, "git_push", nil, "conflict.git")
	assert.Contains(t, ref.Reason, "could not show it")
	assert.Contains(t, ref.Next, "restart")
	assert.Len(t, s.Sent(), before, "nothing was sent")
	f.sp.Config.Remote.Before = nil

	// on no branch
	enginetest.Git(t, f.sp.Root, "checkout", "-q", "--detach")
	ref = f.refused(t, "git_push", nil, "conflict.git")
	assert.Contains(t, ref.Now, "detached")
	enginetest.Git(t, f.sp.Root, "checkout", "-q", f.sp.Branch)

	// a remote that cannot be reached: try again
	gone, _ := gatedFixture(t, enginetest.MadeUpCredential, true)
	gone.sp.Config.Remote.URL = "http://127.0.0.1:1/app.git"
	ref = gone.refused(t, "git_fetch", nil, "unavailable.remote")
	assert.Equal(t, tool.RetryYes, ref.Retry)
	noSecret(t, "the refusal", said(ref))
}

// A git command in the shell that fails says nothing extra where commands
// are not confined: there git in the shell can change the repository.
func TestAnUnconfinedShellSaysNothingOfGit(t *testing.T) {
	f, _ := cmdFixture(t, nil)
	r := f.ok(t, "shell", map[string]any{"command": "echo 'fatal: Unable to create .git/index.lock: Operation not permitted'; git nonsense; exit 1"})
	assert.NotContains(t, r, "next")
	for _, d := range f.reg.Defs() {
		if d.Name == "shell" {
			assert.NotContains(t, d.Description, "cannot change it")
		}
	}
	assert.False(t, strings.Contains(fmt.Sprint(r["output"]), "closed to every command"))
}

// git's complaint that it could not change the repository's metadata is
// recognised in what a command printed, in the words each confinement
// gives, wherever in the output it is; and nothing else is taken for it.
func TestGitsRefusalIsRecognisedInWhatWasPrinted(t *testing.T) {
	for what, output := range map[string]string{
		"bubblewrap, a commit":           "fatal: Unable to create '/srv/workspace/app/.git/index.lock': Read-only file system\n",
		"Seatbelt, a commit":             "fatal: Unable to create '/private/tmp/ws1/repo/.git/index.lock': Operation not permitted\n",
		"a configuration":                "error: could not lock config file .git/config: Operation not permitted\n",
		"a ref":                          "fatal: update_ref failed for ref 'ORIG_HEAD': cannot lock ref 'ORIG_HEAD': Unable to create '/w/repo/.git/ORIG_HEAD.lock': Read-only file system\n",
		"a hook written by hand":         "/bin/bash: .git/hooks/pre-push: Operation not permitted\n",
		"a worktree of a mirror":         "fatal: Unable to create '/h/mirrors/58955b4e.git/worktrees/p.z/index.lock': Operation not permitted\n",
		"with other output round it":     "[main] staging\nfatal: Unable to create '/srv/workspace/app/.git/index.lock': Read-only file system\ndone\n",
		"after a line that is not git's": "cat: /etc/shadow: Permission denied\nfatal: Unable to create '/w/.git/index.lock': Read-only file system\n",
	} {
		assert.True(t, toolset.RefusedInGit(output), what)
	}
	for what, output := range map[string]string{
		"a refusal that is not git's":               "cat: /etc/shadow: Permission denied\n",
		"the git directory listed":                  "ls: .git/hooks: 14 entries\n",
		"the words and the path on different lines": "tar: write error: Read-only file system\nsee .git/config for the remote\n",
		"a commit that worked":                      "[main 1a2b3c4] Add mine\n 1 file changed\n",
		"nothing":                                   "",
	} {
		assert.False(t, toolset.RefusedInGit(output), what)
	}
}

// A tool the contract says is not built yet (contract.Unbuilt: download and
// upload, which wait on a link maker) is listed by no workspace, however
// much its configuration makes possible: a tool that cannot work is not
// listed (rule 1.2).
func TestNoToolThatIsNotBuiltIsListed(t *testing.T) {
	most, _ := gatedFixture(t, "a-credential", true)
	bare := newFixture(t, func(f *enginetest.Fixture) { f.Config.Sandbox, f.Policy.Sandbox = sandbox.NewNode(nil, nil, nil), "" })
	snaps := snapFixture(t, engine.Snapshots{})
	for _, f := range []*fixture{most, bare, snaps} {
		names := f.names()
		for name := range contract.Unbuilt() {
			assert.NotContains(t, names, name)
		}
		assert.Contains(t, names, "patch")
	}
	assert.Contains(t, most.names(), "git_push", "the fixture that lists the most")
}

// `workspace` says each secret the workspace has and how it reaches the
// work (§6.1): one exposed to commands under its variable, and the remote's
// credential gated, for the tools that use it and named by the host it is
// for, since the owner names it no other way. A workspace with neither
// reports none; a remote without a credential has no secret; and a
// credential no listed tool can use reaches no work, and is not reported.
func TestWorkspaceSaysEachSecretAndHowItReachesTheWork(t *testing.T) {
	exposed := func(f *enginetest.Fixture) {
		f.Policy.Env = map[string]string{"NPM_TOKEN": "secret:npm", "NODE_ENV": "development"}
		f.Config.IsSecretRef = func(v string) bool { return strings.HasPrefix(v, "secret:") }
		f.Config.Secrets = func(context.Context, string) (string, error) { return "tok-very-secret", nil }
	}
	gated := func(f *enginetest.Fixture, cred string, push bool) string {
		s := enginetest.ServeGit(t, f.Remote, enginetest.GitServerOptions{Credential: enginetest.MadeUpCredential})
		f.Config.Remote = &engine.Remote{URL: s.URL, Loopback: true, Push: push}
		if cred != "" {
			f.Config.Remote.Credential = func(context.Context) (string, error) { return cred, nil }
		}
		u, err := url.Parse(s.URL)
		require.NoError(t, err)
		return u.Host
	}
	secrets := func(f *fixture) any { return f.ok(t, "workspace", nil)["secrets"] }

	var host string
	both := newFixture(t, func(f *enginetest.Fixture) { exposed(f); host = gated(f, enginetest.MadeUpCredential, true) })
	assert.Equal(t, []any{
		map[string]any{"name": "NPM_TOKEN", "how": "exposed", "variable": "NPM_TOKEN"},
		map[string]any{"name": host, "how": "git", "operations": []any{"git_fetch", "git_push"}},
	}, secrets(both), "each secret by name, with how it reaches the work")
	noSecret(t, "workspace", fmt.Sprint(secrets(both)))

	fetches := newFixture(t, func(f *enginetest.Fixture) { host = gated(f, enginetest.MadeUpCredential, false) })
	assert.Equal(t, []any{map[string]any{"name": host, "how": "git", "operations": []any{"git_fetch"}}}, secrets(fetches),
		"a credential with no leave to push serves the fetch alone, as the list says")

	public := newFixture(t, func(f *enginetest.Fixture) { gated(f, "", false) })
	require.Contains(t, public.names(), "git_fetch")
	assert.Equal(t, []any{}, secrets(public), "a remote with no credential is no secret")

	assert.Equal(t, []any{}, secrets(newFixture(t, nil)), "neither")

	nogit := newFixture(t, func(f *enginetest.Fixture) {
		exposed(f)
		gated(f, enginetest.MadeUpCredential, true)
		f.Config.GitMissing = "git is not installed on this machine"
	})
	require.NotContains(t, nogit.names(), "git_fetch")
	assert.Equal(t, []any{map[string]any{"name": "NPM_TOKEN", "how": "exposed", "variable": "NPM_TOKEN"}}, secrets(nogit),
		"a credential no listed tool uses reaches no work here")

	least := newFixture(t, func(f *enginetest.Fixture) {
		f.Config.Sandbox, f.Policy.Sandbox = sandbox.NewNode(nil, nil, nil), ""
		f.Config.GitMissing = "git is not installed on this machine"
	})
	assert.Equal(t, []any{}, secrets(least), "the least configured server")

	full := fullFixture(t, true)
	got := secrets(full).([]any)
	require.Len(t, got, 1)
	assert.Equal(t, "git", got[0].(map[string]any)["how"])
	assert.Equal(t, []any{"git_fetch", "git_push"}, got[0].(map[string]any)["operations"])
	d := full.describes(t, "workspace")
	assert.Contains(t, d, "its secrets (by name, never a value) and how each is used (`git`: by the tools in `operations` alone)",
		"the description says a secret is not only an exposed one, and what the git way means where the workspace has one")
	assert.NotContains(t, both.describes(t, "workspace")+fetches.describes(t, "workspace"), "`gated`", "no server of this repository reports a gated secret")
	assert.NotContains(t, newFixture(t, nil).describes(t, "workspace"), "`git`:", "a workspace with no git secret says nothing of the way")
	t.Logf("workspace's description, fully configured: %d characters", len(d))
}

// No seam's value reaches what `workspace` says, nor any description or
// schema: a secret's value and the remote's credential, and a resolver's
// error, each holding a marker, after a command and a fetch have used them.
func TestNoSecretReachesWhatWorkspaceSays(t *testing.T) {
	const marker = "FAKE-MARKER-7f3a9c"
	for _, failing := range []bool{false, true} {
		f := newFixture(t, func(f *enginetest.Fixture) {
			f.Policy.Env = map[string]string{"NPM_TOKEN": "secret:npm"}
			f.Config.IsSecretRef = func(v string) bool { return strings.HasPrefix(v, "secret:") }
			f.Config.Secrets = func(context.Context, string) (string, error) {
				if failing {
					return "", errors.New("the store said " + marker)
				}
				return marker + "-value", nil
			}
			s := enginetest.ServeGit(t, f.Remote, enginetest.GitServerOptions{Credential: enginetest.MadeUpCredential})
			f.Config.Remote = &engine.Remote{URL: s.URL, Loopback: true, Push: true, Credential: func(context.Context) (string, error) {
				if failing {
					return "", errors.New("the file said " + marker)
				}
				return marker + "-credential", nil
			}}
		})
		_, _ = f.call(t, "shell", map[string]any{"command": "true"})
		_, _ = f.call(t, "git_fetch", nil)
		raw, err := json.Marshal(f.ok(t, "workspace", nil))
		require.NoError(t, err)
		assert.NotContains(t, string(raw), marker, "failing %v: the result", failing)
		for _, d := range f.reg.Defs() {
			def, err := json.Marshal(d)
			require.NoError(t, err)
			assert.NotContains(t, string(def), marker, "failing %v: %s's definition", failing, d.Name)
		}
	}
}

// `git_push_plan` says what git_push would send, reads the remote and sends
// nothing, and is the same answer each time it is asked.
func TestPushPlanSaysWhatAPushWouldSendAndSendsNothing(t *testing.T) {
	f, s := gatedFixture(t, enginetest.MadeUpCredential, true)
	f.write(t, "mine.go", "package calc\n")
	one := f.ok(t, "git_commit", map[string]any{"message": "Add mine\n\nWhy."})["commit"].(string)
	f.write(t, "more.go", "package calc\n")
	two := f.ok(t, "git_commit", map[string]any{"message": "Add more"})["commit"].(string)

	plan := f.ok(t, "git_push_plan", nil)
	assert.Equal(t, s.URL, plan["remote"])
	assert.Equal(t, f.sp.Branch, plan["branch"])
	assert.Equal(t, two, plan["head"])
	assert.Equal(t, true, plan["would_push"])
	assert.Equal(t, false, plan["up_to_date"])
	assert.NotContains(t, plan, "remote_head", "the remote has no such branch")
	assert.NotContains(t, plan, "refused")
	assert.NotContains(t, plan, "hidden")
	assert.Equal(t, []any{map[string]any{"commit": two, "subject": "Add more"}, map[string]any{"commit": one, "subject": "Add mine"}}, plan["commits"], "newest first, the first line of each message")
	assert.Equal(t, float64(2), plan["commit_total"])
	files := plan["files"].([]any)
	require.Len(t, files, 2)
	assert.Equal(t, map[string]any{"path": "mine.go", "change": "added", "protected": false}, files[0])
	assert.Equal(t, map[string]any{"path": "more.go", "change": "added", "protected": false}, files[1])
	assert.Equal(t, float64(2), plan["file_total"])

	// it sent nothing: the remote has no such branch, and nothing was fetched
	_, err := exec.Command("git", "-C", f.Remote, "rev-parse", "--verify", "--quiet", "refs/heads/"+f.sp.Branch).Output()
	assert.Error(t, err, "the remote's branch was not made")
	assert.Equal(t, two, enginetest.Git(t, f.sp.Root, "rev-parse", "HEAD"))
	// and it is the same answer again
	assert.Equal(t, plan, f.ok(t, "git_push_plan", nil))
	noSecret(t, "the plan", fmt.Sprint(plan))

	// the commits the plan named are the commits the push then sent
	f.ok(t, "git_push", nil)
	sent := strings.Fields(enginetest.Git(t, f.Remote, "rev-list", "refs/heads/"+f.sp.Branch, "^"+f.sp.Placed.Head))
	var named []string
	for _, c := range plan["commits"].([]any) {
		named = append(named, c.(map[string]any)["commit"].(string))
	}
	assert.Equal(t, sent, named, "what the remote gained is what the plan said, in the order it said")
	// after the push there is nothing to send
	done := f.ok(t, "git_push_plan", nil)
	assert.Equal(t, true, done["up_to_date"])
	assert.Equal(t, false, done["would_push"])
	assert.Equal(t, two, done["remote_head"])
	assert.Equal(t, []any{}, done["commits"])
	assert.Equal(t, float64(0), done["commit_total"])

	f.refused(t, "git_push_plan", map[string]any{"repo": "elsewhere"}, "not_found.repository")
}

// A push that would be refused is a plan that says so, in the words the push
// would be refused with, and the commits and files it would have sent: a
// protected path is listed first and says why.
func TestPushPlanSaysWhenThePushWouldBeRefused(t *testing.T) {
	f, _ := gatedFixture(t, enginetest.MadeUpCredential, true)
	f.write(t, ".github/workflows/ci.yml", "on: push\n")
	enginetest.Git(t, f.sp.Root, "add", "-f", ".github/workflows/ci.yml")
	enginetest.Git(t, f.sp.Root, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "-m", "A workflow")
	plan := f.ok(t, "git_push_plan", nil)
	assert.Equal(t, false, plan["would_push"])
	refused := plan["refused"].(map[string]any)
	assert.Equal(t, "auth.forbidden.write", refused["code"])
	assert.NotEmpty(t, refused["reason"])
	assert.NotEmpty(t, refused["next"])
	first := plan["files"].([]any)[0].(map[string]any)
	assert.Equal(t, ".github/workflows/ci.yml", first["path"])
	assert.Equal(t, true, first["protected"])
	assert.NotEmpty(t, first["why"])
	// the refusal git_push gives is the one the plan said
	ref := f.refused(t, "git_push", nil, "auth.forbidden.write")
	assert.Equal(t, ref.Reason, refused["reason"])
}

// A path the owner hides is counted and never named: not in the files, not in
// a refusal's words.
func TestPushPlanNamesNoHiddenPath(t *testing.T) {
	f, _ := gatedFixture(t, enginetest.MadeUpCredential, true)
	f.write(t, "customers-made-up.pem", "MADE-UP-CONTENT\n")
	f.write(t, "visible.go", "package calc\n")
	enginetest.Git(t, f.sp.Root, "add", "-f", "customers-made-up.pem", "visible.go")
	enginetest.Git(t, f.sp.Root, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "-m", "Both")
	plan := f.ok(t, "git_push_plan", nil)
	raw, _ := json.Marshal(plan)
	assert.NotContains(t, string(raw), "customers-made-up")
	assert.NotContains(t, string(raw), "MADE-UP-CONTENT")
	assert.Equal(t, float64(1), plan["hidden"])
	assert.Equal(t, float64(2), plan["file_total"], "the hidden file is counted in all")
	assert.Equal(t, []any{map[string]any{"path": "visible.go", "change": "added", "protected": false}}, plan["files"])
	assert.Equal(t, false, plan["would_push"], "a hidden path is never pushed")
	assert.Equal(t, "auth.forbidden.write", plan["refused"].(map[string]any)["code"])
	// the plan says what git_push says, in its words, for a hidden path too
	ref := f.refused(t, "git_push", nil, "auth.forbidden.write")
	assert.Equal(t, ref.Reason, plan["refused"].(map[string]any)["reason"])
	assert.Equal(t, ref.Next, plan["refused"].(map[string]any)["next"])
}

// Where the remote's branch has commits this repository lacks, the plan says
// the push would be refused, and the remote is as it was.
func TestPushPlanSaysWhenTheRemoteHasMovedOn(t *testing.T) {
	f, _ := gatedFixture(t, enginetest.MadeUpCredential, true)
	scratch := filepath.Join(enginetest.RealDir(t), "scratch")
	enginetest.Git(t, filepath.Dir(scratch), "clone", "-q", f.Remote, scratch)
	require.NoError(t, os.WriteFile(filepath.Join(scratch, "theirs.go"), []byte("package calc\n"), 0o644))
	enginetest.Git(t, scratch, "add", "-A")
	enginetest.Git(t, scratch, "commit", "-q", "-m", "theirs")
	enginetest.Git(t, scratch, "push", "-q", "origin", "HEAD:refs/heads/"+f.sp.Branch)
	theirs := enginetest.Git(t, scratch, "rev-parse", "HEAD")
	f.write(t, "mine.go", "package calc\n")
	f.ok(t, "git_commit", map[string]any{"message": "Add mine"})
	plan := f.ok(t, "git_push_plan", nil)
	assert.Equal(t, false, plan["would_push"])
	assert.Equal(t, theirs, plan["remote_head"])
	assert.Equal(t, "conflict.git", plan["refused"].(map[string]any)["code"])
	assert.Equal(t, theirs, enginetest.Git(t, f.Remote, "rev-parse", "refs/heads/"+f.sp.Branch))
	// the plan says what git_push says
	ref := f.refused(t, "git_push", nil, "conflict.git")
	assert.Equal(t, ref.Reason, plan["refused"].(map[string]any)["reason"])
	assert.Equal(t, ref.Next, plan["refused"].(map[string]any)["next"])
	// and, since the remote's branch is at a commit this repository lacks, no base is known to count against:
	// the plan lists no commit though one is pending, and the field's words say so
	assert.Equal(t, []any{}, plan["commits"])
	assert.Equal(t, float64(0), plan["commit_total"])
	for _, d := range f.reg.Defs() {
		if d.Name == "git_push_plan" {
			props := d.Output["properties"].(map[string]any)
			assert.Contains(t, props["commits"].(map[string]any)["description"], "Empty when `refused` says the remote has commits this branch lacks")
			assert.Contains(t, d.Description, "what git_log shows")
		}
	}
}

// The plan is listed where a push is, and nowhere else; it reads the remote
// with the push's credential and every way that goes wrong is git_push's
// refusal, saying nothing of the credential.
func TestPushPlanIsListedWhereAPushIsAndRefusesAsAPushDoes(t *testing.T) {
	none := newFixture(t, nil)
	assert.NotContains(t, none.names(), "git_push_plan")
	fetchOnly, _ := gatedFixture(t, enginetest.MadeUpCredential, false)
	assert.NotContains(t, fetchOnly.names(), "git_push_plan")
	f, s := gatedFixture(t, enginetest.MadeUpCredential, true)
	assert.Contains(t, f.names(), "git_push_plan")
	d := f.describes(t, "git_push_plan")
	assert.Contains(t, d, s.URL)
	assert.Contains(t, d, "sends nothing")

	wrong, _ := gatedFixture(t, "x-access-token:not-the-credential-9911", true)
	ref := wrong.refused(t, "git_push_plan", nil, "needs.credential")
	assert.NotContains(t, said(ref), "not-the-credential-9911")

	enginetest.Git(t, f.sp.Root, "config", "http.proxy", "http://127.0.0.1:1")
	before := len(s.Sent())
	ref = f.refused(t, "git_push_plan", nil, "conflict.git")
	assert.Contains(t, ref.Reason, "http.proxy")
	assert.Len(t, s.Sent(), before, "nothing was sent")
	enginetest.Git(t, f.sp.Root, "config", "--unset", "http.proxy")

	gone, _ := gatedFixture(t, enginetest.MadeUpCredential, true)
	gone.sp.Config.Remote.URL = "http://127.0.0.1:1/app.git"
	ref = gone.refused(t, "git_push_plan", nil, "unavailable.remote")
	assert.Equal(t, tool.RetryYes, ref.Retry)
	noSecret(t, "the refusal", said(ref))
}
