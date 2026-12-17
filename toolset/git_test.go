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

	"github.com/loaapp/workspace/engine/enginetest"
	"github.com/loaapp/workspace/mcp"
	"github.com/loaapp/workspace/tool"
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
