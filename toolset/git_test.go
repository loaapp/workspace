package toolset_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/engine"
	"github.com/loaapp/workspace/engine/enginetest"
	"github.com/loaapp/workspace/engine/gitws"
	"github.com/loaapp/workspace/mcp"
	"github.com/loaapp/workspace/tool"
	"github.com/loaapp/workspace/toolset"
)

// `git_status` says where the repository stands and what differs, and
// changes nothing, the index included.
func TestGitStatus(t *testing.T) {
	f := newFixture(t, nil)
	clean := f.ok(t, "git_status", nil)
	// a branch that tracks nothing has no count of commits ahead or behind: a
	// zero there would read as level with a remote (the third sessions' N2)
	assert.Equal(t, map[string]any{"repo": ".", "branch": f.sp.Branch, "head": f.sp.Placed.Head,
		"files": []any{}, "total": float64(0), "cut": false}, clean)

	f.write(t, "calc.go", strings.Replace(enginetest.CalcGo, "a - b", "a + b", 1))
	f.write(t, "pkg/new.go", "package pkg\n")
	index := strings.TrimSpace(enginetest.Git(t, f.sp.Root, "rev-parse", "--git-path", "index"))
	if !filepath.IsAbs(index) {
		index = filepath.Join(f.sp.Root, index)
	}
	before, err := os.ReadFile(index)
	require.NoError(t, err)
	st := f.ok(t, "git_status", map[string]any{"repo": "."})
	assert.ElementsMatch(t, []any{map[string]any{"path": "calc.go", "state": "modified"}, map[string]any{"path": "pkg/new.go", "state": "untracked"}}, st["files"])
	assert.Equal(t, float64(2), st["total"])
	f.ok(t, "git_diff", nil)
	after, err := os.ReadFile(index)
	require.NoError(t, err)
	assert.Equal(t, before, after, "neither status nor diff touched the index")

	page := f.ok(t, "git_status", map[string]any{"limit": 1})
	assert.Len(t, page["files"], 1)
	assert.Equal(t, true, page["cut"])
	rest := f.ok(t, "git_status", map[string]any{"cursor": page["next_cursor"]})
	assert.Len(t, rest["files"], 1)
	assert.Equal(t, false, rest["cut"])

	// one repository, at the root: any other is refused with where the one is
	ref := f.refused(t, "git_status", map[string]any{"repo": "vendor/lib"}, "not_found.repository")
	assert.Contains(t, ref.Now, "one repository, at `.`")
	assert.Contains(t, ref.Next, "without repo")
}

// With an upstream the counts are given, zero included.
func TestGitStatusCountsOnlyAgainstAnUpstream(t *testing.T) {
	f := newFixture(t, nil)
	enginetest.Git(t, f.sp.Root, "fetch", "origin")
	enginetest.Git(t, f.sp.Root, "branch", "--set-upstream-to=origin/main", f.sp.Branch)
	level := f.ok(t, "git_status", nil)
	assert.Equal(t, "origin/main", level["upstream"])
	assert.Equal(t, float64(0), level["ahead"])
	assert.Equal(t, float64(0), level["behind"])

	f.write(t, "extra.txt", "x\n")
	enginetest.Git(t, f.sp.Root, "add", "extra.txt")
	enginetest.Git(t, f.sp.Root, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-m", "extra")
	ahead := f.ok(t, "git_status", nil)
	assert.Equal(t, float64(1), ahead["ahead"])
	assert.Equal(t, float64(0), ahead["behind"])
}

// `git_diff` shows the files as they are against the head, untracked ones
// included, counts the whole diff, and pages it by lines.
func TestGitDiff(t *testing.T) {
	f := newFixture(t, nil)
	none := f.ok(t, "git_diff", nil)
	assert.Equal(t, map[string]any{"from": "HEAD", "to": "working tree", "files": float64(0), "insertions": float64(0), "deletions": float64(0),
		"total_lines": float64(0), "cut": false, "diff": ""}, none)

	f.write(t, "calc.go", strings.Replace(enginetest.CalcGo, "a - b", "a + b", 1))
	f.write(t, "pkg/new.go", "package pkg\n\nvar X = 1\n")
	d := f.ok(t, "git_diff", nil)
	assert.Equal(t, float64(2), d["files"])
	assert.Equal(t, float64(4), d["insertions"])
	assert.Equal(t, float64(1), d["deletions"])
	diff := d["diff"].(string)
	assert.Contains(t, diff, "-func Add(a, b int) int { return a - b }\n+func Add(a, b int) int { return a + b }\n")
	assert.Contains(t, diff, "+++ b/pkg/new.go", "an untracked file is in the diff")
	assert.Equal(t, float64(strings.Count(diff, "\n")), d["total_lines"])

	only := f.ok(t, "git_diff", map[string]any{"path": "pkg"})
	assert.Equal(t, float64(1), only["files"])
	assert.NotContains(t, only["diff"], "calc.go")

	c := f.ok(t, "git_commit", map[string]any{"message": "Add, and a package"})
	between := f.ok(t, "git_diff", map[string]any{"from": f.sp.Placed.Head, "to": c["commit"]})
	assert.Equal(t, f.sp.Placed.Head, between["from"])
	assert.Equal(t, c["commit"], between["to"])
	assert.Equal(t, float64(2), between["files"])
	back := f.ok(t, "git_diff", map[string]any{"from": f.sp.Placed.Head})
	assert.Equal(t, "working tree", back["to"], "from alone: the files as they are against that commit")
	assert.Equal(t, float64(2), back["files"])

	// a long diff comes a page at a time, and the facts are of the whole
	var long strings.Builder
	for i := range 5000 {
		fmt.Fprintf(&long, "line %d\n", i)
	}
	f.write(t, "long.txt", long.String())
	first := f.ok(t, "git_diff", nil)
	assert.Equal(t, true, first["cut"])
	assert.Equal(t, float64(5000), first["insertions"])
	assert.LessOrEqual(t, len(first["diff"].(string)), 48<<10)
	seen, offset := first["diff"].(string), first["next_offset"]
	for offset != nil {
		p := f.ok(t, "git_diff", map[string]any{"offset": offset})
		seen += p["diff"].(string)
		offset = p["next_offset"]
	}
	assert.Equal(t, int(first["total_lines"].(float64)), strings.Count(seen, "\n"), "the pages are the whole diff, each line once")
	assert.Contains(t, seen, "+line 4999\n")

	f.refused(t, "git_diff", map[string]any{"from": "no-such-branch"}, "not_found.ref")
	f.refused(t, "git_diff", map[string]any{"offset": 99999}, "req.invalid.params")
	f.refused(t, "git_diff", map[string]any{"path": "../outside"}, "req.invalid.params")
}

// Over MCP `git_diff` is text alone: its facts, the separator, the diff.
func TestGitDiffOverMCPIsTheTextForm(t *testing.T) {
	f := newFixture(t, nil)
	f.write(t, "calc.go", strings.Replace(enginetest.CalcGo, "a - b", "a + b", 1))
	srv := httptest.NewServer(mcp.Handler(f.reg, mcp.Options{Name: "workspace-test", Version: "0"}))
	defer srv.Close()
	ctx := context.Background()
	session, err := sdk.NewClient(&sdk.Implementation{Name: "test", Version: "0"}, nil).Connect(ctx, &sdk.StreamableClientTransport{Endpoint: srv.URL}, nil)
	require.NoError(t, err)
	defer session.Close()
	res, err := session.CallTool(ctx, &sdk.CallToolParams{Name: "git_diff", Arguments: map[string]any{}})
	require.NoError(t, err)
	require.False(t, res.IsError)
	assert.Nil(t, res.StructuredContent)
	text := res.Content[0].(*sdk.TextContent).Text
	assert.True(t, strings.HasPrefix(text, "from: HEAD\nto: working tree\nfiles: 1\ninsertions: 1\ndeletions: 1\ntotal_lines: 9\ncut: false\n---\ndiff --git a/calc.go b/calc.go\n"), text)
}

// `git_log` lists the commits newest first and pages; `git_commit` commits
// as the workspace's author and says what it committed. With nothing to
// commit the result says so and is no refusal.
func TestGitCommitAndLog(t *testing.T) {
	f := newFixture(t, nil)
	nothing := f.ok(t, "git_commit", map[string]any{"message": "nothing"})
	assert.Equal(t, map[string]any{"committed": false, "commit": f.sp.Placed.Head, "branch": f.sp.Branch, "files": []any{}, "total": float64(0)}, nothing)

	f.write(t, "a.txt", "a\n")
	f.write(t, "b.txt", "b\n")
	one := f.ok(t, "git_commit", map[string]any{"message": "Add a\n\nBecause.", "paths": []any{"a.txt"}})
	assert.Equal(t, true, one["committed"])
	assert.Equal(t, []any{map[string]any{"path": "a.txt", "state": "added"}}, one["files"], "only the paths named")
	assert.Equal(t, f.sp.Branch, one["branch"])
	assert.Equal(t, []any{map[string]any{"path": "b.txt", "state": "untracked"}}, f.ok(t, "git_status", nil)["files"])
	two := f.ok(t, "git_commit", map[string]any{"message": "Add b\n\nIts body.\n\nReviewed-by: A Person <a@example.test>\nRefs: 12"})
	assert.Equal(t, float64(1), two["total"])
	// the message is the commit's, whole: trailer lines are lines of it
	assert.Equal(t, "Add b\n\nIts body.\n\nReviewed-by: A Person <a@example.test>\nRefs: 12", strings.TrimSpace(enginetest.Git(t, f.sp.Root, "log", "-1", "--format=%B")))
	assert.Equal(t, "A Person <a@example.test>", strings.TrimSpace(enginetest.Git(t, f.sp.Root, "log", "-1", "--format=%(trailers:key=Reviewed-by,valueonly)")))
	assert.Contains(t, f.describes(t, "git_commit"), "any trailer lines")

	log := f.ok(t, "git_log", map[string]any{"limit": 2})
	commits := log["commits"].([]any)
	require.Len(t, commits, 2)
	newest := commits[0].(map[string]any)
	assert.Equal(t, two["commit"], newest["commit"])
	assert.Equal(t, "Add b", newest["subject"])
	assert.Equal(t, enginetest.Author.Name+" <"+enginetest.Author.Email+">", newest["author"], "the workspace's author")
	assert.Equal(t, enginetest.T0.UTC().Format("2006-01-02T15:04:05Z07:00"), newest["date"], "dated by the engine's clock")
	assert.Equal(t, "Add a", commits[1].(map[string]any)["subject"], "the first line of the message")
	assert.Equal(t, true, log["cut"])
	rest := f.ok(t, "git_log", map[string]any{"cursor": log["next_cursor"]})
	assert.NotEmpty(t, rest["commits"])
	assert.Equal(t, false, rest["cut"])
	assert.Equal(t, f.sp.Placed.Head, rest["commits"].([]any)[0].(map[string]any)["commit"])

	f.refused(t, "git_commit", map[string]any{"message": "  "}, "req.invalid.params")
	f.refused(t, "git_commit", map[string]any{}, "req.invalid.params")
	f.refused(t, "git_commit", map[string]any{"message": "x", "paths": []any{"../outside"}}, "req.invalid.params")
	f.write(t, "c.txt", "c\n")
	ref := f.refused(t, "git_commit", map[string]any{"message": "x", "paths": []any{"no/such/file.txt"}}, "conflict.git")
	assert.Contains(t, ref.Now, "no/such/file.txt", "git's own words say what is wrong")
	assert.NotContains(t, ref.Reason, "exit", "and the reason is plain")

	// a hook does not run, and the description says so
	hook := filepath.Join(f.sp.Root, ".git")
	if fi, err := os.Stat(hook); err == nil && fi.IsDir() {
		require.NoError(t, os.MkdirAll(filepath.Join(hook, "hooks"), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(hook, "hooks", "pre-commit"), []byte("#!/bin/sh\nexit 1\n"), 0o755))
	}
	assert.Equal(t, true, f.ok(t, "git_commit", map[string]any{"message": "Add c"})["committed"])
	for _, d := range f.reg.Defs() {
		if d.Name == "git_commit" {
			assert.Contains(t, d.Description, "Hooks do not run")
			assert.Contains(t, d.Description, enginetest.Author.Email)
		}
	}
}

// A commit sent twice with one id is made once: the second call is answered
// with the first's result, though by then there is nothing to commit.
func TestACommitSentTwiceIsMadeOnce(t *testing.T) {
	f := newFixture(t, nil)
	f.write(t, "a.txt", "a\n")
	args, _ := json.Marshal(map[string]any{"message": "Add a"})
	first := &tool.Call{ID: "commit-1"}
	out, ref := f.reg.Call(tool.WithCall(context.Background(), first), "git_commit", args)
	require.Nil(t, ref, "%+v", ref)
	second := &tool.Call{ID: "commit-1"}
	again, ref := f.reg.Call(tool.WithCall(context.Background(), second), "git_commit", args)
	require.Nil(t, ref, "%+v", ref)
	assert.JSONEq(t, string(out), string(again), "the first call's answer: committed true")
	assert.True(t, second.Repeated())
	assert.False(t, first.Repeated())
	assert.Len(t, f.ok(t, "git_log", nil)["commits"], 2, "one commit was made")
}

// `git_reset` moves the branch the tree is on to a commit and puts the tree
// there; it switches nothing. The commits the branch moves off are kept under
// a ref of the repository's own, so none becomes unreachable.
func TestGitResetMovesTheBranchAndKeepsWhatItLeft(t *testing.T) {
	f := newFixture(t, nil)
	base := f.sp.Placed.Head
	f.write(t, "a.txt", "a\n")
	made := f.ok(t, "git_commit", map[string]any{"message": "Add a"})["commit"].(string)

	reset := f.ok(t, "git_reset", map[string]any{"ref": base})
	assert.Equal(t, map[string]any{"repo": ".", "branch": f.sp.Branch, "head": base, "previous": made, "dirty": false,
		"saved": "refs/workspace/saved/" + f.sp.Branch + "/" + made[:12]}, reset)
	assert.Equal(t, base, enginetest.Git(t, f.sp.Root, "rev-parse", "HEAD"))
	assert.Equal(t, f.sp.Branch, enginetest.Git(t, f.sp.Root, "rev-parse", "--abbrev-ref", "HEAD"), "the same branch: only where it points moved")
	assert.NoFileExists(t, filepath.Join(f.sp.Root, "a.txt"))
	assert.Equal(t, made, enginetest.Git(t, f.sp.Root, "rev-parse", reset["saved"].(string)), "the commit that was left is kept")
	assert.Equal(t, base, f.ok(t, "git_status", nil)["head"])

	// forward again, to a commit the branch has left: nothing is left by it
	fwd := f.ok(t, "git_reset", map[string]any{"ref": made})
	assert.Equal(t, made, fwd["head"])
	assert.Equal(t, base, fwd["previous"])
	assert.NotContains(t, fwd, "saved", "the branch moved to a descendant of where it was")
	assert.NotContains(t, fwd, "checkpoint")
	assert.FileExists(t, filepath.Join(f.sp.Root, "a.txt"))

	// a branch or a tag the repository has is a ref as well, and the head itself
	enginetest.Git(t, f.sp.Root, "tag", "start", base)
	assert.Equal(t, base, f.ok(t, "git_reset", map[string]any{"ref": "start"})["head"])
	same := f.ok(t, "git_reset", map[string]any{"ref": "HEAD"})
	assert.Equal(t, base, same["head"])
	assert.Equal(t, base, same["previous"])
	assert.NotContains(t, same, "saved")
}

// The work a tree holds that no commit has is committed first, as a
// checkpoint, and then kept with the commits the branch moves off: a reset
// loses nothing.
func TestGitResetKeepsTheWorkOfADirtyTreeAsACheckpoint(t *testing.T) {
	f := newFixture(t, nil)
	base := f.sp.Placed.Head
	f.write(t, "a.txt", "work in the tree\n")
	got := f.ok(t, "git_reset", map[string]any{"ref": base})
	require.Contains(t, got, "checkpoint")
	checkpoint := got["checkpoint"].(string)
	assert.Equal(t, base, got["head"])
	assert.Equal(t, base, got["previous"], "previous is the head the call found, the checkpoint apart")
	assert.NotEmpty(t, got["saved"], "the checkpoint is not reachable from the branch any more")
	assert.Equal(t, false, got["dirty"])
	assert.NoFileExists(t, filepath.Join(f.sp.Root, "a.txt"))
	assert.Equal(t, "work in the tree", strings.TrimSpace(enginetest.Git(t, f.sp.Root, "show", checkpoint+":a.txt")), "the work is in the checkpoint")
	assert.Equal(t, checkpoint, enginetest.Git(t, f.sp.Root, "rev-parse", got["saved"].(string)))
}

// A path the owner hides that is in the tree is not the checkout's to
// destroy or to carry: it stays, the call is answered, and `dirty` says the
// tree still differs, naming nothing.
func TestGitResetLeavesAHiddenFileAloneAndNamesNone(t *testing.T) {
	f := newFixture(t, nil)
	f.write(t, "customers-made-up.pem", "MADE-UP-CONTENT\n")
	got := f.ok(t, "git_reset", map[string]any{"ref": f.sp.Placed.Head})
	assert.Equal(t, true, got["dirty"], "a hidden file still differs from the head")
	assert.NotContains(t, got, "checkpoint")
	assert.FileExists(t, filepath.Join(f.sp.Root, "customers-made-up.pem"))
	raw, _ := json.Marshal(got)
	assert.NotContains(t, string(raw), "customers-made-up")
}

// A protected change in the tree is the owner's: the reset is refused before
// anything moves, in the refusal's form, and the tree is as it was.
func TestGitResetRefusesATreeWithAProtectedChange(t *testing.T) {
	f := newFixture(t, nil)
	base := f.sp.Placed.Head
	f.write(t, "a.txt", "a\n")
	made := f.ok(t, "git_commit", map[string]any{"message": "Add a"})["commit"].(string)
	f.write(t, ".github/workflows/ci.yml", "on: push\n")
	ref := f.refused(t, "git_reset", map[string]any{"ref": base}, "auth.forbidden.write")
	assert.Contains(t, ref.Now, "the checkout was not made, and the tree is as it was")
	assert.Equal(t, made, enginetest.Git(t, f.sp.Root, "rev-parse", "HEAD"))
	assert.FileExists(t, filepath.Join(f.sp.Root, ".github/workflows/ci.yml"))
	assert.FileExists(t, filepath.Join(f.sp.Root, "a.txt"))
}

func TestGitResetRefusals(t *testing.T) {
	f := newFixture(t, nil)
	base := f.sp.Placed.Head
	f.refused(t, "git_reset", map[string]any{}, "req.invalid.params")
	f.refused(t, "git_reset", map[string]any{"ref": ""}, "req.invalid.params")
	f.refused(t, "git_reset", map[string]any{"ref": "--hard"}, "req.invalid.params")
	nope := f.refused(t, "git_reset", map[string]any{"ref": "no-such-branch"}, "not_found.ref")
	assert.Contains(t, nope.Next, "commit, a branch or a tag")
	other := f.refused(t, "git_reset", map[string]any{"repo": "vendor/lib", "ref": base}, "not_found.repository")
	assert.Contains(t, other.Next, "without repo")
	assert.Equal(t, base, enginetest.Git(t, f.sp.Root, "rev-parse", "HEAD"), "nothing moved")
}

// A snapshot is the whole tree, hidden files included, and is put back with
// restore_files, never checked out into a branch.
func TestGitResetRefusesASnapshot(t *testing.T) {
	f := snapFixture(t, engine.Snapshots{})
	f.ok(t, "shell", map[string]any{"command": "echo x > made.txt"})
	tips := strings.Fields(enginetest.Git(t, f.sp.Root, "for-each-ref", "--format=%(objectname)", gitws.SnapshotRefs))
	require.NotEmpty(t, tips, "a command's snapshot is kept under a ref")
	ref := f.refused(t, "git_reset", map[string]any{"ref": tips[0]}, "req.invalid.params")
	assert.Contains(t, ref.Reason+ref.Next, "restore_files")
}

// A reset sent twice with one id is made once: the second answers the first.
func TestAResetSentTwiceIsMadeOnce(t *testing.T) {
	f := newFixture(t, nil)
	base := f.sp.Placed.Head
	f.write(t, "a.txt", "a\n")
	f.ok(t, "git_commit", map[string]any{"message": "Add a"})
	args, _ := json.Marshal(map[string]any{"ref": base})
	first := &tool.Call{ID: "reset-1"}
	out, ref := f.reg.Call(tool.WithCall(context.Background(), first), "git_reset", args)
	require.Nil(t, ref, "%+v", ref)
	// the branch moves on by a commit, and the same call is sent again
	f.write(t, "b.txt", "b\n")
	f.ok(t, "git_commit", map[string]any{"message": "Add b"})
	second := &tool.Call{ID: "reset-1"}
	again, ref := f.reg.Call(tool.WithCall(context.Background(), second), "git_reset", args)
	require.Nil(t, ref, "%+v", ref)
	assert.JSONEq(t, string(out), string(again))
	assert.True(t, second.Repeated())
	assert.False(t, first.Repeated())
	assert.FileExists(t, filepath.Join(f.sp.Root, "b.txt"), "the repeat moved nothing")
}

// The description says what the tool is: it moves the branch it is on and
// switches to none, what it keeps, and what it will not do.
func TestGitResetDescribesWhatItDoes(t *testing.T) {
	f := newFixture(t, nil)
	d := f.describes(t, "git_reset")
	for _, said := range []string{"moves the branch", "does not switch", "refs/workspace/saved", "checkpoint", "git switch"} {
		assert.Contains(t, d, said)
	}
	assert.NotContains(t, d, "restore_files", "no snapshots here, and a description names only the tools that are listed")
	assert.Contains(t, snapFixture(t, engine.Snapshots{}).describes(t, "git_reset"), "restore_files")
	assert.Contains(t, f.describes(t, "git_commit"), "nothing in this workspace commits for you")
}

// A hidden file the repository tracks and the tree has changed is not the
// reset's to destroy: the call is refused, counting it and naming none, and
// the file is as it was.
func TestGitResetRefusesToDestroyATrackedHiddenFileAndNamesNone(t *testing.T) {
	f := newFixture(t, nil)
	base := f.sp.Placed.Head
	f.write(t, "customers-made-up.pem", "first\n")
	enginetest.Git(t, f.sp.Root, "add", "-f", "customers-made-up.pem")
	enginetest.Git(t, f.sp.Root, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "-m", "tracked")
	f.write(t, "customers-made-up.pem", "MADE-UP-CONTENT-CHANGED-IN-THE-TREE\n")
	head := enginetest.Git(t, f.sp.Root, "rev-parse", "HEAD")
	ref := f.refused(t, "git_reset", map[string]any{"ref": base}, "auth.forbidden.write")
	raw, _ := json.Marshal(ref)
	assert.NotContains(t, string(raw), "customers-made-up")
	assert.NotContains(t, string(raw), "MADE-UP-CONTENT")
	assert.Equal(t, head, enginetest.Git(t, f.sp.Root, "rev-parse", "HEAD"), "nothing moved")
	b, err := os.ReadFile(filepath.Join(f.sp.Root, "customers-made-up.pem"))
	require.NoError(t, err)
	assert.Equal(t, "MADE-UP-CONTENT-CHANGED-IN-THE-TREE\n", string(b))
}

// A snapshot commit is refused by any route to it, not only by its ref or the
// tip of its chain: an expression that peels to an older snapshot, and the hash
// of one whose ref was pruned. The rule: a commit that a snapshot ref reaches
// and no branch, tag, remote-tracking or saved ref does is a snapshot's (the
// whole tree, hidden files included), and the branch is never moved to it.
func TestGitResetRefusesASnapshotByAnyRoute(t *testing.T) {
	f := snapFixture(t, engine.Snapshots{})
	f.ok(t, "shell", map[string]any{"command": "echo one > made-one.txt"})
	f.ok(t, "shell", map[string]any{"command": "echo two > made-two.txt"})
	refs := strings.Fields(enginetest.Git(t, f.sp.Root, "for-each-ref", "--format=%(refname)", "--sort=-refname", gitws.SnapshotRefs))
	require.GreaterOrEqual(t, len(refs), 3, "a command takes a snapshot before and after: %v", refs)
	tip := refs[0]
	older := strings.TrimSpace(enginetest.Git(t, f.sp.Root, "rev-parse", tip+"~1"))
	head := enginetest.Git(t, f.sp.Root, "rev-parse", "HEAD")
	for what, ref := range map[string]string{
		"the tip's name": tip, "an expression for its parent": tip + "~1", "an expression two back": tip + "~2", "the parent's hash": older,
	} {
		got := f.refused(t, "git_reset", map[string]any{"ref": ref}, "req.invalid.params")
		assert.Contains(t, got.Reason+got.Next, "restore_files", what)
	}
	// the older ref is pruned: its commit is still in the chain, and by its hash it is refused all the same
	enginetest.Git(t, f.sp.Root, "update-ref", "-d", refs[1])
	f.refused(t, "git_reset", map[string]any{"ref": older}, "req.invalid.params")
	// and with every ref pruned, by who made it: nothing a branch reaches
	for _, r := range refs {
		enginetest.Git(t, f.sp.Root, "update-ref", "-d", r)
	}
	f.refused(t, "git_reset", map[string]any{"ref": older}, "req.invalid.params")
	assert.Equal(t, head, enginetest.Git(t, f.sp.Root, "rev-parse", "HEAD"), "nothing moved")
	// the branch's own history is no snapshot's, though a snapshot's chain begins from the tree at it
	assert.Equal(t, head, f.ok(t, "git_reset", map[string]any{"ref": "HEAD"})["head"])
}

// A tree on another branch than the workspace's own, or on none, is refused
// before any checkpoint is made, and nothing changes.
func TestGitResetRefusesATreeThatIsNotOnTheWorkspacesBranch(t *testing.T) {
	f := newFixture(t, nil)
	base := f.sp.Placed.Head
	f.write(t, "a.txt", "a\n")
	made := f.ok(t, "git_commit", map[string]any{"message": "Add a"})["commit"].(string)
	f.write(t, "dirty.txt", "work\n")
	enginetest.Git(t, f.sp.Root, "switch", "-q", "-c", "elsewhere")
	ref := f.refused(t, "git_reset", map[string]any{"ref": base}, "conflict.git")
	assert.Contains(t, ref.Reason, f.sp.Branch)
	assert.Equal(t, made, enginetest.Git(t, f.sp.Root, "rev-parse", "HEAD"), "no checkpoint was made, nothing moved")
	assert.FileExists(t, filepath.Join(f.sp.Root, "dirty.txt"))
	assert.Equal(t, "elsewhere", enginetest.Git(t, f.sp.Root, "rev-parse", "--abbrev-ref", "HEAD"))
	enginetest.Git(t, f.sp.Root, "checkout", "-q", "--detach")
	ref = f.refused(t, "git_reset", map[string]any{"ref": base}, "conflict.git")
	assert.Contains(t, ref.Now+ref.Reason, "detached")
	assert.Equal(t, made, enginetest.Git(t, f.sp.Root, "rev-parse", "HEAD"))
	enginetest.Git(t, f.sp.Root, "checkout", "-q", f.sp.Branch)
	assert.Equal(t, base, f.ok(t, "git_reset", map[string]any{"ref": base})["head"], "on its own branch it is made")
}

// While a process runs a reset is refused, as a restore is: it would
// rewrite files under it.
func TestGitResetIsRefusedWhileAProcessRuns(t *testing.T) {
	ts := newTimers()
	f := newFixtureWith(t, toolset.Config{Timer: ts.timer}, func(f *enginetest.Fixture) { f.Config.After = ts.after })
	call := f.async(t, context.Background(), "shell", map[string]any{"command": "while [ ! -e go ]; do sleep 0.05; done"})
	f.running(t, 1)
	ts.fire(t, "shell p1 bound")
	r := got(t, call)
	require.Nil(t, r.ref, "%+v", r.ref)
	ref := f.refused(t, "git_reset", map[string]any{"ref": f.sp.Placed.Head}, "conflict.process_running")
	assert.Contains(t, ref.Now, "p1")
	assert.Contains(t, ref.Next, "process_kill")
	ts.mark()
	wait := f.async(t, context.Background(), "process_wait", map[string]any{"process": "p1", "until": "exit"})
	f.touch(t, "go")
	w := got(t, wait)
	require.Nil(t, w.ref, "%+v", w.ref)
	f.ok(t, "git_reset", map[string]any{"ref": f.sp.Placed.Head})
}

// An untracked hidden file in the tree that the commit to move to tracks is
// the owner's local copy, and the reset would overwrite it: the call is
// refused, counting the file and naming it nowhere, and the file is as it was.
func TestGitResetRefusesToOverwriteAStrayHiddenFileTheTargetTracks(t *testing.T) {
	f := newFixture(t, nil)
	base := f.sp.Placed.Head
	f.write(t, "customers-made-up.pem", "COMMITTED-VERSION\n")
	enginetest.Git(t, f.sp.Root, "add", "-f", "customers-made-up.pem")
	enginetest.Git(t, f.sp.Root, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "-m", "tracked")
	tracked := enginetest.Git(t, f.sp.Root, "rev-parse", "HEAD")
	enginetest.Git(t, f.sp.Root, "reset", "-q", "--hard", base) // the file leaves the tree; the commit is kept by its hash
	f.write(t, "customers-made-up.pem", "OWNERS-LOCAL-COPY\n")
	ref := f.refused(t, "git_reset", map[string]any{"ref": tracked}, "auth.forbidden.write")
	raw, _ := json.Marshal(ref)
	assert.NotContains(t, string(raw), "customers-made-up")
	assert.NotContains(t, string(raw), "COMMITTED-VERSION")
	assert.Contains(t, string(raw), "1 path")
	b, err := os.ReadFile(filepath.Join(f.sp.Root, "customers-made-up.pem"))
	require.NoError(t, err)
	assert.Equal(t, "OWNERS-LOCAL-COPY\n", string(b), "the owner's file is as it was")
	assert.Equal(t, base, enginetest.Git(t, f.sp.Root, "rev-parse", "HEAD"))
	// a stray hidden file the target does not track is left alone, as before
	assert.Equal(t, base, f.ok(t, "git_reset", map[string]any{"ref": base})["head"])
}

// `previous` is where the branch was under the change lock, not before it.
func TestGitResetsPreviousIsReadUnderTheLock(t *testing.T) {
	f := newFixture(t, nil)
	base := f.sp.Placed.Head
	f.write(t, "a.txt", "a\n")
	made := f.ok(t, "git_commit", map[string]any{"message": "Add a"})["commit"].(string)
	got := f.ok(t, "git_reset", map[string]any{"ref": base})
	assert.Equal(t, made, got["previous"])
	res, err := f.sp.Engine.Checkout(context.Background(), made)
	require.NoError(t, err)
	assert.Equal(t, base, res.Previous, "the engine says where the branch was")
}
