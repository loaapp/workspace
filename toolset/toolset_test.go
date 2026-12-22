package toolset_test

import (
	"context"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/conformance"
	"github.com/loaapp/workspace/contract"
	"github.com/loaapp/workspace/engine/enginetest"
	"github.com/loaapp/workspace/engine/sandbox"
	"github.com/loaapp/workspace/mcp"
	"github.com/loaapp/workspace/tool"
	"github.com/loaapp/workspace/toolset"
)

// fixture is a workspace placed from the test remote, its engine, and the
// tools over it.
type fixture struct {
	*enginetest.Fixture
	sp  *enginetest.Space
	reg *tool.Registry
}

func newFixture(t *testing.T, change func(*enginetest.Fixture)) *fixture {
	t.Helper()
	return newFixtureWith(t, toolset.Config{}, change)
}

// newFixtureWith is newFixture with settings of the tools' own.
func newFixtureWith(t *testing.T, cfg toolset.Config, change func(*enginetest.Fixture)) *fixture {
	t.Helper()
	f := enginetest.NewFixture(t)
	f.Config.Sandbox = sandbox.NewNode(nil, []string{sandbox.None}, nil)
	f.Policy.Sandbox = sandbox.None
	if change != nil {
		change(f)
	}
	sp, err := f.Open(t, "w1", enginetest.Open{})
	require.NoError(t, err)
	cfg.Engine = sp.Engine
	reg, err := toolset.New(cfg)
	require.NoError(t, err)
	return &fixture{Fixture: f, sp: sp, reg: reg}
}

// call calls a tool and answers its result as a map, or its refusal.
func (f *fixture) call(t *testing.T, name string, args map[string]any) (map[string]any, *tool.Refusal) {
	t.Helper()
	raw, _ := json.Marshal(args)
	out, ref := f.reg.Call(context.Background(), name, raw)
	if ref != nil {
		require.NoError(t, ref.Check(), "a refusal has its parts: %+v", ref)
		return nil, ref
	}
	var m map[string]any
	require.NoError(t, json.Unmarshal(out, &m), string(out))
	return m, nil
}

func (f *fixture) ok(t *testing.T, name string, args map[string]any) map[string]any {
	t.Helper()
	m, ref := f.call(t, name, args)
	require.Nil(t, ref, "%s: %+v", name, ref)
	return m
}

func (f *fixture) refused(t *testing.T, name string, args map[string]any, code string) *tool.Refusal {
	t.Helper()
	m, ref := f.call(t, name, args)
	require.NotNil(t, ref, "%s%v answered %v", name, args, m)
	assert.Equal(t, code, ref.Code, "%+v", ref)
	return ref
}

func (f *fixture) write(t *testing.T, path, content string) {
	t.Helper()
	p := filepath.Join(f.sp.Root, path)
	require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
	require.NoError(t, os.WriteFile(p, []byte(content), 0o644))
}

// The list is fixed, sorted by name, and every definition is whole: a
// description, both schemas, and the contract's name for the tool.
func TestTheToolsAreListedWhole(t *testing.T) {
	f := newFixture(t, nil)
	var names []string
	for _, d := range f.reg.Defs() {
		names = append(names, d.Name)
		assert.NotEmpty(t, d.Description, d.Name)
		assert.LessOrEqual(t, len(d.Description), 1500, "%s: a description is at most 1,500 characters", d.Name)
		assert.NotNil(t, d.Input, d.Name)
		assert.NotNil(t, d.Output, d.Name)
	}
	assert.Equal(t, []string{"change", "edit", "git_commit", "git_diff", "git_log", "git_reset", "git_status", "glob", "grep", "list", "outline", "patch", "process_kill", "process_list", "process_output", "process_wait", "read", "shell", "stat", "workspace", "write"}, names)

	// a tool that cannot work is not listed: where no confinement is
	// available and the owner did not choose none, there are no commands
	bare := newFixture(t, func(f *enginetest.Fixture) { f.Config.Sandbox, f.Policy.Sandbox = sandbox.NewNode(nil, nil, nil), "" })
	names = nil
	for _, d := range bare.reg.Defs() {
		names = append(names, d.Name)
	}
	assert.Equal(t, []string{"change", "edit", "git_commit", "git_diff", "git_log", "git_reset", "git_status", "glob", "grep", "list", "outline", "patch", "read", "stat", "workspace", "write"}, names)
	w := bare.ok(t, "workspace", nil)
	assert.NotContains(t, w, "drops_output", "said only by a server that lists shell")
	assert.NotContains(t, bare.reg.Defs()[0].Description, "with shell", "and no description names a tool that is not there")
	assert.True(t, sort.StringsAreSorted(names))

	_, err := toolset.New(toolset.Config{})
	assert.Error(t, err, "no engine")
	_, err = toolset.New(toolset.Config{Engine: f.sp.Engine, Tools: []tool.Tool{{Def: tool.Def{Name: "read"}}}})
	assert.ErrorContains(t, err, "a tool of the contract", "an embedder's tool may not take a contract's name")
}

// `workspace` says what is true here: the root, the repository at it with
// its branch and head, the secrets by name and never by value, the
// confinement and the hosts, and what this server does not offer.
func TestWorkspaceSaysWhatIsTrueHere(t *testing.T) {
	f := newFixture(t, func(f *enginetest.Fixture) {
		f.Policy.Env = map[string]string{"NPM_TOKEN": "secret:npm", "NODE_ENV": "development"}
		f.Policy.Allow = []string{"registry.npmjs.org"}
		f.Config.IsSecretRef = func(v string) bool { return strings.HasPrefix(v, "secret:") }
		f.Config.Secrets = func(context.Context, string) (string, error) { return "tok-very-secret", nil }
	})
	w := f.ok(t, "workspace", nil)
	assert.Equal(t, "workspace/1", w["contract"])
	// the time, for a caller that has only the tools: the clock's, in UTC
	assert.Equal(t, "2026-01-02T03:04:05Z", w["now"])
	f.Clock.Advance(90 * time.Minute)
	assert.Equal(t, "2026-01-02T04:34:05Z", f.ok(t, "workspace", nil)["now"])
	assert.Equal(t, f.sp.Root, w["root"])
	assert.Equal(t, []any{map[string]any{"path": ".", "branch": f.sp.Branch, "head": f.sp.Placed.Head, "remote": f.Remote, "push": false, "commands_write": true}}, w["repositories"])
	assert.Equal(t, []any{map[string]any{"name": "NPM_TOKEN", "how": "exposed", "variable": "NPM_TOKEN"}}, w["secrets"], "a literal is no secret, and a secret is a name")
	assert.Equal(t, map[string]any{"strategy": "none", "network": true, "outside": "any", "hosts": []any{}}, w["confinement"],
		"with no confinement a command has the machine's own network, whatever the policy allows: it used to be said to have none")
	assert.Contains(t, w["programs"], "git", "what was found on a command's path at the start")
	assert.Contains(t, w["programs"], "bash")
	assert.NotContains(t, w["programs"], "", "names only")
	assert.Equal(t, true, w["receipts"], "every engine keeps a receipt of each change")
	assert.Equal(t, true, w["checks"], "a change may carry a check where shell is listed")
	assert.Equal(t, map[string]any{"on": false}, w["file_snapshots"])
	assert.Equal(t, []any{"change", "edit", "git_commit", "git_diff", "git_log", "git_reset", "git_status", "glob", "grep", "list", "outline", "patch", "process_kill", "process_list", "process_output", "process_wait", "read", "shell", "stat", "workspace", "write"}, w["tools"])
	assert.Equal(t, false, w["drops_output"], "a process past the output ceiling is killed here, and that is said")
	lim := w["limits"].(map[string]any)
	assert.Equal(t, float64(64<<10), lim["text_bytes"])
	assert.Equal(t, float64(90), lim["call_bound_seconds"])
	assert.Equal(t, float64(4), lim["commands"])
	assert.Equal(t, float64(8), lim["processes"])
	assert.Equal(t, float64(64<<20), lim["output_bytes"])
	assert.Equal(t, float64(600), lim["timeout_seconds"])
	raw, _ := json.Marshal(w)
	assert.NotContains(t, string(raw), "tok-very-secret")
	assert.NotContains(t, string(raw), "secret:npm", "nor the reference")
}

// A remote's URL that carries a credential never reaches a result.
func TestWorkspaceNeverShowsACredentialInARemote(t *testing.T) {
	f := newFixture(t, nil)
	for remote, want := range map[string]string{
		"https://x-access-token:ghp_SECRET@github.com/o/r.git": "https://github.com/o/r.git",
		"https://ghp_SECRET@github.com/o/r.git":                "https://github.com/o/r.git",
		"ssh://git:hunter2@example.test/o/r.git":               "ssh://example.test/o/r.git",
		"ssh://git@example.test/o/r.git":                       "ssh://git@example.test/o/r.git",
		"git@github.com:o/r.git":                               "git@github.com:o/r.git",
	} {
		enginetest.Git(t, f.sp.Root, "remote", "set-url", "origin", remote)
		w := f.ok(t, "workspace", nil)
		got := w["repositories"].([]any)[0].(map[string]any)["remote"]
		assert.Equal(t, want, got)
		raw, _ := json.Marshal(w)
		assert.NotContains(t, string(raw), "SECRET")
		assert.NotContains(t, string(raw), "hunter2")
	}
}

// `stat` says what is at a path without reading it, and a path that is not
// there is a result.
func TestStat(t *testing.T) {
	f := newFixture(t, nil)
	f.write(t, "bin/blob", "a\x00b")
	require.NoError(t, os.Symlink("calc.go", filepath.Join(f.sp.Root, "link.go")))

	file := f.ok(t, "stat", map[string]any{"path": "calc.go"})
	assert.Equal(t, map[string]any{"path": "calc.go", "exists": true, "kind": "file", "size": float64(len(enginetest.CalcGo)),
		"version": contract.Version([]byte(enginetest.CalcGo)), "binary": false, "executable": false}, file)
	assert.Len(t, file["version"], 12)

	dir := f.ok(t, "stat", map[string]any{"path": "bin"})
	assert.Equal(t, "dir", dir["kind"])
	assert.NotContains(t, dir, "version", "a directory has no version")
	assert.Equal(t, true, f.ok(t, "stat", map[string]any{"path": "bin/blob"})["binary"])
	link := f.ok(t, "stat", map[string]any{"path": "link.go"})
	assert.Equal(t, "link", link["kind"])
	assert.Equal(t, file["version"], link["version"], "said of what it points to")

	none := f.ok(t, "stat", map[string]any{"path": "nope/missing.go"})
	assert.Equal(t, map[string]any{"path": "nope/missing.go", "exists": false, "version": "absent"}, none)

	f.refused(t, "stat", map[string]any{"path": "../outside"}, "req.invalid.path")
	f.refused(t, "stat", map[string]any{}, "req.invalid.params")
}

// `read` answers the file as numbered lines with its facts, pages a long
// one, and refuses what it cannot show, each refusal saying what is true
// now and the call that works next.
func TestRead(t *testing.T) {
	f := newFixture(t, nil)
	r := f.ok(t, "read", map[string]any{"path": "calc.go"})
	assert.Equal(t, map[string]any{"path": "calc.go", "version": contract.Version([]byte(enginetest.CalcGo)), "lines": "1-3", "total_lines": float64(3), "cut": false,
		"content": "1: package calc\n2: \n3: func Add(a, b int) int { return a - b }\n"}, r)

	var long strings.Builder
	for i := 1; i <= 5000; i++ {
		fmt.Fprintf(&long, "line %d\n", i)
	}
	f.write(t, "long.txt", long.String())
	page := f.ok(t, "read", map[string]any{"path": "long.txt"})
	assert.Equal(t, "1-2000", page["lines"])
	assert.Equal(t, true, page["cut"])
	assert.Equal(t, float64(2001), page["next_offset"])
	assert.Equal(t, float64(5000), page["total_lines"])
	content := page["content"].(string)
	assert.True(t, strings.HasSuffix(content, "2000: line 2000\n"), "the text is the lines and nothing else: %q", content[len(content)-60:])
	assert.NotContains(t, content, "showing lines", "what was cut is a fact of the header, not a line of the text")
	assert.Equal(t, contract.Version([]byte(long.String())), page["version"], "the version is the whole file's")
	next := f.ok(t, "read", map[string]any{"path": "long.txt", "offset": 2001, "limit": 2})
	assert.Equal(t, "2001-2002", next["lines"])
	assert.Equal(t, "2001: line 2001\n2002: line 2002\n", next["content"])
	over := f.ok(t, "read", map[string]any{"path": "long.txt", "limit": 9999})
	assert.Equal(t, "1-2000", over["lines"], "a limit past the ceiling is held to it")

	f.write(t, "empty.txt", "")
	empty := f.ok(t, "read", map[string]any{"path": "empty.txt"})
	assert.Equal(t, "0-0", empty["lines"])
	assert.Equal(t, "", empty["content"], "an empty file has no lines, and nothing stands in for them")
	assert.Equal(t, contract.Version(nil), empty["version"])

	miss := f.refused(t, "read", map[string]any{"path": "calc.goo"}, "not_found.file")
	assert.Contains(t, miss.Now, "calc.go", "the nearest paths")
	assert.Equal(t, "no", miss.Retry)
	out := f.refused(t, "read", map[string]any{"path": "../../etc/passwd"}, "req.invalid.path")
	assert.Contains(t, out.Now, f.sp.Root, "naming the root")
	dir := f.refused(t, "read", map[string]any{"path": "."}, "req.invalid.params")
	assert.Contains(t, dir.Reason, "directory")
	assert.Equal(t, "path", dir.Details["field"])
	past := f.refused(t, "read", map[string]any{"path": "calc.go", "offset": 99}, "req.invalid.params")
	assert.Equal(t, "the file has 3 lines", past.Now)
	assert.Equal(t, "offset", past.Details["field"])
	f.write(t, "blob.bin", "a\x00b")
	bin := f.refused(t, "read", map[string]any{"path": "blob.bin"}, "req.invalid.binary")
	assert.Contains(t, bin.Next, "shell", "the next step names the tool that can look at it")
	bare := newFixture(t, func(f *enginetest.Fixture) { f.Config.Sandbox, f.Policy.Sandbox = sandbox.NewNode(nil, nil, nil), "" })
	bare.write(t, "bin/blob", "a\x00b")
	assert.Contains(t, bare.refused(t, "read", map[string]any{"path": "bin/blob"}, "req.invalid.binary").Next, "stat", "a server that lists no shell does not name one")
	f.write(t, ".env", "TOKEN=x\n")
	hidden := f.refused(t, "read", map[string]any{"path": ".env"}, "auth.forbidden.read")
	assert.NotContains(t, hidden.Reason+hidden.Now+hidden.Next, "TOKEN=x")
	f.refused(t, "read", map[string]any{"path": "calc.go", "offset": 0}, "req.invalid.params")
	f.refused(t, "read", map[string]any{"path": "calc.go", "lines": 3}, "req.invalid.params")
}

// Over MCP, `read` is text alone: a header of its facts in the contract's
// order, a line of three dashes, then the lines as they are. It lists no
// result schema, and sends no structured part for a client to prefer over
// the text. A refusal is the refusal's text and its structured fields.
func TestReadOverMCPIsTheTextForm(t *testing.T) {
	f := newFixture(t, nil)
	srv := httptest.NewServer(mcp.Handler(f.reg, mcp.Options{Name: "workspace-test", Version: "0"}))
	defer srv.Close()
	ctx := context.Background()
	session, err := sdk.NewClient(&sdk.Implementation{Name: "test", Version: "0"}, nil).Connect(ctx, &sdk.StreamableClientTransport{Endpoint: srv.URL}, nil)
	require.NoError(t, err)
	defer session.Close()

	list, err := session.ListTools(ctx, nil)
	require.NoError(t, err)
	for _, tl := range list.Tools {
		if slices.Contains(contract.TextFormTools(), tl.Name) {
			assert.Nil(t, tl.OutputSchema, "%s lists no result schema", tl.Name)
		} else {
			assert.NotNil(t, tl.OutputSchema, tl.Name)
		}
	}

	res, err := session.CallTool(ctx, &sdk.CallToolParams{Name: "read", Arguments: map[string]any{"path": "calc.go"}})
	require.NoError(t, err)
	require.False(t, res.IsError)
	assert.Nil(t, res.StructuredContent, "no structured part beside the text")
	require.Len(t, res.Content, 1)
	text := res.Content[0].(*sdk.TextContent).Text
	assert.Equal(t, "path: calc.go\nversion: "+contract.Version([]byte(enginetest.CalcGo))+"\nlines: 1-3\ntotal_lines: 3\ncut: false\n---\n"+
		"1: package calc\n2: \n3: func Add(a, b int) int { return a - b }\n", text)
	back, err := contract.TextForm("read").ParseText(text)
	require.NoError(t, err)
	assert.Equal(t, "calc.go", back["path"])

	st, err := session.CallTool(ctx, &sdk.CallToolParams{Name: "stat", Arguments: map[string]any{"path": "calc.go"}})
	require.NoError(t, err)
	assert.NotNil(t, st.StructuredContent, "a tool with no text form answers structured, as before")

	miss, err := session.CallTool(ctx, &sdk.CallToolParams{Name: "read", Arguments: map[string]any{"path": "nope.go"}})
	require.NoError(t, err)
	require.True(t, miss.IsError)
	ref, err := tool.ParseRefusalText(miss.Content[0].(*sdk.TextContent).Text)
	require.NoError(t, err)
	assert.Equal(t, "not_found.file", ref.Code)
	assert.NotNil(t, miss.StructuredContent)
}

// The checker, run against these tools over MCP, finds nothing wrong with
// what they offer, takes read's text form for what the contract says it is,
// and reports what this server does not offer without counting it a pass.
// ticked has the fixture's engine ticked as an embedder ticks it, until the
// test ends: the engine learns what a process listens on at its tick, and
// makes no ticker of its own. A tick reads each running process's ports,
// which on macOS is a run of lsof each: the tick is a tenth of a second, so
// that a dozen workspaces ticked at once do not load the machine, and
// nothing waits on its length, only on what it learns.
func (f *fixture) ticked(t *testing.T) {
	t.Helper()
	stop, done := make(chan struct{}), make(chan struct{})
	tick := time.NewTicker(100 * time.Millisecond)
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			case <-tick.C:
				_ = f.sp.Engine.Watch(context.Background())
			}
		}
	}()
	t.Cleanup(func() { tick.Stop(); close(stop); <-done })
}

func TestTheCheckerHoldsTheTools(t *testing.T) {
	t.Parallel()
	f := checkedFixture(t)
	f.ticked(t)
	srv := httptest.NewServer(mcp.Handler(f.reg, mcp.Options{Name: "workspace-test", Version: "0"}))
	defer srv.Close()
	report, err := conformance.Run(context.Background(), conformance.Options{Endpoint: srv.URL, Scratch: "conformance-scratch", ID: "test", Version: "test", Commit: true})
	require.NoError(t, err)
	for _, c := range report.Checks {
		assert.NotEqual(t, conformance.Failed, c.Status, "%s: %v", c.Name, c.Failures)
	}
	status := map[string]conformance.Status{}
	for _, c := range report.Checks {
		status[c.Name] = c.Status
	}
	assert.Equal(t, conformance.Passed, status["ToolsAreDeclared"], "read lists no result schema, as the contract says of it")
	assert.Equal(t, conformance.Passed, status["BadInputIsRefused"])
	assert.Equal(t, conformance.Passed, status["ListingIsWithinBudget"])
	noneSkipped(t, report)
	assert.Equal(t, len(gatedCases), report.Skipped, "every tool a check needs is listed, and the run may commit: every check runs but the four that need the gated git tools, which this fixture has no remote for")
	assert.Equal(t, len(conformance.CheckNames())-len(gatedCases), report.Passed)
	assert.Empty(t, report.Left, "the run removed what it made")
	assert.Equal(t, "", enginetest.Git(t, f.sp.Root, "status", "--porcelain"), "the run leaves the tree as it found it")
	assert.NoDirExists(t, filepath.Join(f.sp.Root, "conformance-scratch"))
	assert.Contains(t, enginetest.Git(t, f.sp.Root, "log", "-2", "--format=%s"), "conformance: remove the run's file", "and two commits, as it said it would")
	assert.Equal(t, conformance.Passed, status["ChangesSayWhatIsKept"], "write and edit keep to what workspace says of them")
	assert.Equal(t, []string{"dropped output"}, report.Without, "what this server leaves out is reported as not offered, and is no pass")
	assert.Equal(t, []string{"change", "edit", "file_snapshots", "git_commit", "git_diff", "git_log", "git_reset", "git_status", "glob", "grep", "list", "outline", "patch", "process_kill", "process_list", "process_output", "process_wait", "read", "restore_files", "shell", "stat", "workspace", "write"}, report.Tools)
	assert.Equal(t, []string{"download", "git_fetch", "git_push", "git_push_plan", "upload"}, report.NotOffered,
		"twenty-three are listed; the five that are not are said")
}

// noneSkipped fails a run of the checker that skipped a check against a
// server that lists every tool the check needs: a skip here is never a
// pass, and its reason is said (a snapshot past its guard, say).
func noneSkipped(t *testing.T, report *conformance.Report) {
	t.Helper()
	for _, c := range report.Checks {
		if slices.Contains(gatedCases, c.Name) {
			// the cases of a credential on a call: this server lists neither
			// git_fetch nor git_push, so each is skipped, saying so
			assert.Equal(t, conformance.Skipped, c.Status, c.Name)
			assert.Equal(t, "the server does not list git_fetch, git_push", c.Reason, c.Name)
			continue
		}
		assert.NotEqual(t, conformance.Skipped, c.Status, "%s was skipped: %s", c.Name, c.Reason)
	}
}

// gatedCases are the checks that need git_fetch and git_push, tools a
// fixture with no remote does not list.
var gatedCases = []string{"CallerCredentialIsNotEchoed", "CallerCredentialIsRefusedOnOtherTools", "MissingCallerCredentialNeedsOne", "ExpiredCallerCredentialIsUnavailable"}

// Two runs of the checker against one server, one after the other within
// the same second of the workspace's clock, meet nothing of each other: the
// ids the second sends with its calls are its own, so none is answered from
// a receipt or a process of the first's.
func TestTwoRunsOfTheCheckerMeetNothingOfEachOther(t *testing.T) {
	t.Parallel()
	f := newFixture(t, nil)
	f.ticked(t)
	srv := httptest.NewServer(mcp.Handler(f.reg, mcp.Options{Name: "workspace-test", Version: "0"}))
	defer srv.Close()
	for _, id := range []string{"run-1", "run-2"} {
		report, err := conformance.Run(context.Background(), conformance.Options{Endpoint: srv.URL, Scratch: "conformance-scratch", ID: id, Version: "test",
			Only: []string{"ChangesSayWhatIsKept", "CommandsAreProcesses"}})
		require.NoError(t, err)
		for _, c := range report.Checks {
			assert.Equal(t, conformance.Passed, c.Status, "%s, %s: %v", id, c.Name, c.Failures)
		}
	}
}

var codeLiteral = regexp.MustCompile(`^(req|auth|not_found|conflict|needs|unavailable|limit)\.[a-z_]+(\.[a-z_]+)*$`)

// Every code the engine's source can answer has a row that says it to a
// caller in the contract's words, or a stated reason to have none: a code
// added to the engine without either fails here, and never reaches a caller
// as a silent `internal`.
func TestEveryCodeOfTheEngineIsSaidOrAccountedFor(t *testing.T) {
	root := filepath.Join("..", "engine")
	found := map[string]string{}
	fset := token.NewFileSet()
	require.NoError(t, filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") || strings.Contains(p, "test"+string(filepath.Separator)) {
			return nil
		}
		file, err := parser.ParseFile(fset, p, nil, 0)
		if err != nil {
			return err
		}
		ast.Inspect(file, func(n ast.Node) bool {
			if lit, ok := n.(*ast.BasicLit); ok && lit.Kind == token.STRING {
				if s, err := strconv.Unquote(lit.Value); err == nil && codeLiteral.MatchString(s) {
					found[s] = fset.Position(lit.Pos()).String()
				}
			}
			return true
		})
		return nil
	}))
	require.Greater(t, len(found), 30, "the walk found the engine's codes")
	said, accounted := toolset.Said(), toolset.Accounted()
	for code, where := range found {
		_, a := said[code]
		_, b := accounted[code]
		assert.True(t, a || b, "the engine answers %s (%s), and the tools neither say it nor account for it", code, where)
		assert.False(t, a && b, "%s is both said and accounted for", code)
	}
	codes := map[string]bool{}
	for _, c := range contract.Codes() {
		codes[c] = true
	}
	for from, to := range said {
		assert.True(t, codes[to], "%s is said as %s, which is no code of the contract", from, to)
	}
	for code, why := range accounted {
		assert.NotEmpty(t, why, code)
	}
}

// answering is the tools with one of them answering every call whose id it
// has met with the first answer to that id, marked a repeat, whatever the
// arguments: the rule before receipts kept what a call asked.
func answering(t *testing.T, reg *tool.Registry, name string) *tool.Registry {
	t.Helper()
	out := tool.NewRegistry()
	var mu sync.Mutex
	first := map[string]json.RawMessage{}
	for _, d := range reg.Defs() {
		require.NoError(t, out.Add(tool.Tool{Def: d, Handler: func(ctx context.Context, args json.RawMessage) (any, error) {
			c := tool.CallOf(ctx)
			mu.Lock()
			was, seen := first[c.ID]
			mu.Unlock()
			if d.Name == name && c.ID != "" && seen {
				c.Repeat()
				return was, nil
			}
			raw, ref := reg.Call(ctx, d.Name, args)
			if ref != nil {
				return nil, ref
			}
			if d.Name == name && c.ID != "" {
				mu.Lock()
				first[c.ID] = raw
				mu.Unlock()
			}
			return raw, nil
		}}))
	}
	return out
}

// An id names one call with its arguments (§3.7): for each changing tool,
// one that answers the same id sent with other arguments as the call sent
// again fails the check that holds what a change keeps, saying so.
func TestTheCheckerHoldsAnIdToItsArguments(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"write", "edit", "patch", "change"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t, nil)
			srv := httptest.NewServer(mcp.Handler(answering(t, f.reg, name), mcp.Options{Name: "workspace-test", Version: "0"}))
			defer srv.Close()
			report, err := conformance.Run(context.Background(), conformance.Options{Endpoint: srv.URL, Scratch: "conformance-scratch", ID: "test", Version: "test",
				Only: []string{"ChangesSayWhatIsKept"}})
			require.NoError(t, err)
			require.Len(t, report.Checks, 1)
			said := strings.Join(report.Checks[0].Failures, "\n")
			assert.Equal(t, conformance.Failed, report.Checks[0].Status)
			assert.Contains(t, said, name+"(")
			assert.Contains(t, said, "sent with the id of an earlier call with other arguments, it was answered")
		})
	}
}

// lying is the tools with one of them changed: its call's id taken away
// before it runs, or its result altered after. The scenarios must catch it.
func lying(t *testing.T, reg *tool.Registry, name string, noID bool, alter func(map[string]any)) *tool.Registry {
	t.Helper()
	out := tool.NewRegistry()
	for _, d := range reg.Defs() {
		require.NoError(t, out.Add(tool.Tool{Def: d, Handler: func(ctx context.Context, args json.RawMessage) (any, error) {
			if d.Name == name && noID {
				// the call without its id: what else it carries (the environment
				// values it supplies) is the call's still
				meta := map[string]any{}
				if env, has := tool.CallOf(ctx).CallEnv(); has {
					vars := map[string]any{}
					for k, v := range env {
						vars[k] = v
					}
					meta[tool.MetaEnv] = vars
				}
				call, _ := tool.NewCall(d.Name, meta)
				ctx = tool.WithCall(ctx, call)
			}
			raw, ref := reg.Call(ctx, d.Name, args)
			if ref != nil {
				return nil, ref
			}
			var m map[string]any
			if err := json.Unmarshal(raw, &m); err != nil {
				return nil, err
			}
			if d.Name == name && alter != nil {
				alter(m)
			}
			return m, nil
		}}))
	}
	return out
}

// The scenarios hold the tools to what they do, not only to their form: a
// tool that is well formed and wrong fails the check of its group, and only
// that one. Each case is a whole run against a fixture and a server of its
// own, so the cases run in parallel: the checker's scenarios of commands
// wait on real processes, and one after another they were most of this
// package's time.
func TestTheScenariosCatchAToolThatIsWrong(t *testing.T) {
	t.Parallel()
	cases := []struct {
		lie, tool, check, says string
		noID                   bool
		alter                  func(map[string]any)
	}{
		{"stat gives a version that is not the file's", "stat", "FilesAreFound", "is not the version write returned", false,
			func(m map[string]any) {
				if m["exists"] == true && m["kind"] == "file" {
					m["version"] = "000000000000"
				}
			}},
		{"glob leaves a file out", "glob", "FilesAreFound", "expected the two files written", false,
			func(m map[string]any) {
				if paths, _ := m["paths"].([]any); len(paths) > 1 {
					m["paths"] = paths[:1]
				}
			}},
		{"edit shows nothing of what it changed", "edit", "EditsAreExact", "does not show the lines that changed", false,
			func(m map[string]any) { m["region"] = "" }},
		{"shell does not honour the call's id", "shell", "CommandsAreProcesses", "the command ran 2 times", true, nil},
		{"process_kill says a killed process is running", "process_kill", "CommandsAreProcesses", "the process's state is running", false,
			func(m map[string]any) { m["state"] = "running"; delete(m, "exit") }},
		{"shell miscounts what a command changed", "shell", "CommandsArePutBack", "the result says changed=", false,
			func(m map[string]any) {
				if n, ok := m["changed"].(float64); ok && n == 2 {
					m["changed"] = 1
				}
			}},
		{"restore_files says it restored and did not name what it removed", "restore_files", "CommandsArePutBack", "expected the changed file restored and the made file removed", false,
			func(m map[string]any) { m["files"] = []any{} }},
		{"process_wait gives every process the first port it knows", "process_wait", "ProcessesListenOnTheirOwnPorts", "and the result says met=true port=1", false,
			func(m map[string]any) {
				if _, ok := m["port"]; ok {
					m["port"] = float64(1)
				}
			}},
		{"process_list leaves an ended process its ports", "process_list", "ProcessesListenOnTheirOwnPorts", "after the first was killed", false,
			func(m map[string]any) {
				for _, p := range m["processes"].([]any) {
					if row := p.(map[string]any); row["state"] != "running" {
						row["ports"] = []any{float64(4242)}
					}
				}
			}},
		{"git_diff miscounts", "git_diff", "GitReadsWithoutChanging", "expected 1 file, 2 insertions", false,
			func(m map[string]any) { m["insertions"] = 0 }},
		{"git_commit says nothing was committed", "git_commit", "CommitsAreMade", "expected a commit", false,
			func(m map[string]any) { m["committed"] = false }},
		{"git_reset says the branch is where it was", "git_reset", "ResetsMoveTheBranch", "expected head=", false,
			func(m map[string]any) { m["head"] = m["previous"] }},
		{"git_reset leaves nothing to come back to", "git_reset", "ResetsMoveTheBranch", "names no ref that keeps it", false,
			func(m map[string]any) { delete(m, "saved") }},
		{"change says a move as the path it left alone", "change", "ChangesLandWhole", "expected each path, sorted, with its kind and its versions", false,
			func(m map[string]any) {
				var kept []any
				for _, f := range m["files"].([]any) {
					if row := f.(map[string]any); row["op"] != "R" || row["before"] != "absent" {
						kept = append(kept, row)
					}
				}
				m["files"] = kept
			}},
		{"change does not honour the call's id", "change", "ChangesSayWhatIsKept", "change(operations=", true, nil},
	}
	// Each case runs the whole checker against a lying server, and the checker's
	// waits on listeners (process_wait until listening) are bounded in real time
	// and found by the engine's tick: twenty runs at once on a two-CPU machine
	// starve each other past those bounds. So a few run at a time.
	slots := make(chan struct{}, 3)
	for _, c := range cases {
		t.Run(c.lie, func(t *testing.T) {
			t.Parallel()
			slots <- struct{}{}
			defer func() { <-slots }()
			f := checkedFixture(t)
			f.ticked(t)
			srv := httptest.NewServer(mcp.Handler(lying(t, f.reg, c.tool, c.noID, c.alter), mcp.Options{Name: "workspace-test", Version: "0"}))
			defer srv.Close()
			report, err := conformance.Run(context.Background(), conformance.Options{Endpoint: srv.URL, Scratch: "conformance-scratch", ID: "test", Version: "test", Commit: true})
			require.NoError(t, err)
			noneSkipped(t, report)
			var failed []string
			said := ""
			for _, ch := range report.Checks {
				if ch.Status == conformance.Failed {
					failed = append(failed, ch.Name)
					said += strings.Join(ch.Failures, "\n")
				}
			}
			want := []string{c.check}
			if c.lie == "git_commit says nothing was committed" {
				want = append(want, "ResetsMoveTheBranch") // it makes a commit too
			}
			assert.Equal(t, want, failed, said)
			assert.Contains(t, said, c.says)
		})
	}
}
