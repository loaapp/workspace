package toolset_test

import (
	"context"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/contract"
	"github.com/loaapp/workspace/engine/enginetest"
	"github.com/loaapp/workspace/mcp"
	"github.com/loaapp/workspace/toolset"
)

// pages calls a listing tool until it is no longer cut, following the
// cursor, and answers every page.
func (f *fixture) pages(t *testing.T, name string, args map[string]any) []map[string]any {
	t.Helper()
	var out []map[string]any
	for range 100 {
		r := f.ok(t, name, args)
		out = append(out, r)
		if r["cut"] != true {
			assert.NotContains(t, r, "next_cursor", "a last page names no next")
			return out
		}
		require.NotEmpty(t, r["next_cursor"], "a cut result says how to get the rest")
		args["cursor"] = r["next_cursor"]
	}
	t.Fatal("the pages never ended")
	return nil
}

// `list` answers the entries under a directory, sorted, a directory before
// what is in it, and says how many paths git ignores were left out; it pages
// by a cursor, and the pages together are the whole list once.
func TestList(t *testing.T) {
	f := newFixture(t, nil)
	f.write(t, ".gitignore", "node_modules/\n*.log\n")
	f.write(t, "node_modules/dep/index.js", "x")
	f.write(t, "build.log", "x")
	f.write(t, "src/app/main.go", "package main\n")
	f.write(t, "src/app/deep/er/x.go", "package er\n")
	f.write(t, ".env", "SECRET=1\n")

	r := f.ok(t, "list", nil)
	assert.Equal(t, ".", r["path"])
	var paths []string
	for _, e := range r["entries"].([]any) {
		m := e.(map[string]any)
		paths = append(paths, m["path"].(string)+":"+m["kind"].(string))
	}
	assert.Equal(t, []string{".gitignore:file", "calc.go:file", "src:dir", "src/app:dir"}, paths, "to a depth of two, sorted, with nothing ignored or hidden")
	assert.Equal(t, float64(2), r["ignored"], "node_modules, counted once, and the log; the hidden .env is not told of")
	assert.Equal(t, float64(4), r["total"])
	assert.Equal(t, false, r["cut"])
	calc := r["entries"].([]any)[1].(map[string]any)
	assert.Equal(t, float64(len(enginetest.CalcGo)), calc["size"])
	assert.NotContains(t, r["entries"].([]any)[2], "size", "a directory has no size")

	deep := f.ok(t, "list", map[string]any{"path": "src", "depth": 4})
	assert.Equal(t, "src", deep["path"])
	assert.Len(t, deep["entries"].([]any), 5)
	assert.Equal(t, float64(0), deep["ignored"])

	for i := range 12 {
		f.write(t, fmt.Sprintf("many/f%02d.txt", i), "x")
	}
	var got []string
	pages := f.pages(t, "list", map[string]any{"path": "many", "limit": 5})
	require.Len(t, pages, 3)
	for _, p := range pages {
		assert.Equal(t, float64(12), p["total"])
		for _, e := range p["entries"].([]any) {
			got = append(got, e.(map[string]any)["path"].(string))
		}
	}
	require.Len(t, got, 12)
	assert.Equal(t, "many/f00.txt", got[0])
	assert.Equal(t, "many/f11.txt", got[11])

	f.refused(t, "list", map[string]any{"path": "../.."}, "req.invalid.path")
	miss := f.refused(t, "list", map[string]any{"path": "nope"}, "not_found.file")
	assert.NotEmpty(t, miss.Next)
	f.refused(t, "list", map[string]any{"depth": 0}, "req.invalid.params")
}

// A cursor is good for the engine's life and for nothing else: one that
// this server did not make, and one from an engine that has since
// restarted, are refused with the call that works.
func TestACursorIsGoodForTheEnginesLife(t *testing.T) {
	f := newFixture(t, nil)
	for i := range 4 {
		f.write(t, fmt.Sprintf("many/f%d.txt", i), "x")
	}
	first := f.ok(t, "list", map[string]any{"path": "many", "limit": 2})
	cursor := first["next_cursor"].(string)
	require.NotEmpty(t, cursor)
	assert.NotContains(t, cursor, "many", "a cursor is opaque")

	for _, bad := range []string{"not-a-cursor", "!!!", "dzEAeAAw"} {
		ref := f.refused(t, "list", map[string]any{"path": "many", "cursor": bad}, "req.invalid.cursor")
		assert.Contains(t, ref.Next, "no cursor")
		assert.Equal(t, "cursor", ref.Details["field"])
	}

	// the engine restarts: a new one over the same tree and state
	sp, err := f.Restart(t, "w1")
	require.NoError(t, err)
	reg, err := toolset.New(toolset.Config{Engine: sp.Engine})
	require.NoError(t, err)
	f.reg = reg
	old := f.refused(t, "list", map[string]any{"path": "many", "limit": 2, "cursor": cursor}, "req.invalid.cursor")
	assert.Contains(t, old.Reason, "earlier life")
	again := f.ok(t, "list", map[string]any{"path": "many", "limit": 2})
	assert.NotEqual(t, cursor, again["next_cursor"], "the new engine's cursors are its own")
	f.ok(t, "list", map[string]any{"path": "many", "limit": 2, "cursor": again["next_cursor"]})
}

// `glob` finds files by the shape of their path, newest first, and a
// pattern that matches nothing is a result.
func TestGlob(t *testing.T) {
	f := newFixture(t, nil)
	f.write(t, "src/a.go", "package a\n")
	f.write(t, "src/deep/b.go", "package b\n")
	f.write(t, "src/c.ts", "export {}\n")
	f.write(t, "secrets.pem", "x")
	r := f.ok(t, "glob", map[string]any{"pattern": "*.go"})
	assert.ElementsMatch(t, []any{"calc.go", "src/a.go", "src/deep/b.go"}, r["paths"], "a pattern with no slash matches at any depth")
	// a name that starts with a dot is a file like any other; what the
	// configuration hides (here by the default patterns: *.pem) is not found
	f.write(t, ".editorconfig", "root = true\n")
	f.write(t, "src/.eslintrc", "{}\n")
	assert.ElementsMatch(t, []any{".editorconfig", "src/.eslintrc"}, f.ok(t, "glob", map[string]any{"pattern": ".e*"})["paths"])
	assert.Empty(t, f.ok(t, "glob", map[string]any{"pattern": "*.pem"})["paths"])
	for _, d := range f.reg.Defs() {
		if d.Name == "glob" || d.Name == "list" || d.Name == "grep" {
			assert.NotContains(t, d.Description, "hidden paths", "%s: 'hidden' reads as a dotfile, which is not what is meant", d.Name)
			assert.Contains(t, d.Description, "starts with a dot", d.Name)
		}
	}
	assert.Equal(t, float64(3), r["total"])
	assert.Equal(t, []any{"src/c.ts", "src/a.go"}[1:], f.ok(t, "glob", map[string]any{"pattern": "src/*.go"})["paths"])
	assert.Len(t, f.ok(t, "glob", map[string]any{"pattern": "**/*.{go,ts}", "path": "src"})["paths"], 3)

	none := f.ok(t, "glob", map[string]any{"pattern": "*.rs"})
	assert.Equal(t, []any{}, none["paths"])
	assert.Equal(t, float64(0), none["total"])
	assert.Equal(t, []any{}, f.ok(t, "glob", map[string]any{"pattern": "*.pem"})["paths"], "a hidden path never matches")

	var all []any
	for _, p := range f.pages(t, "glob", map[string]any{"pattern": "*.go", "limit": 2}) {
		all = append(all, p["paths"].([]any)...)
	}
	assert.Len(t, all, 3)
	f.refused(t, "glob", map[string]any{}, "req.invalid.params")
	bad := f.refused(t, "glob", map[string]any{"pattern": "[z-a]"}, "req.invalid.params")
	assert.Contains(t, bad.Reason, "does not parse")
}

// `grep` searches by a regular expression in three modes, each with the
// totals; a pattern the engine rejects is refused with the engine's reason,
// never an empty result; a search that matches too much answers counts.
func TestGrep(t *testing.T) {
	f := newFixture(t, nil)
	f.write(t, "a.txt", "needle one\nhay\nneedle two\n")
	f.write(t, "sub/b.txt", "a needle here\n")
	f.write(t, "blob.bin", "needle\x00")
	f.write(t, ".env", "needle=secret\n")

	files := f.ok(t, "grep", map[string]any{"pattern": "needle"})
	assert.Equal(t, "files", files["mode"])
	assert.Equal(t, []any{map[string]any{"path": "a.txt", "count": float64(2)}, map[string]any{"path": "sub/b.txt", "count": float64(1)}}, files["files"], "by count, then by path")
	assert.Equal(t, float64(3), files["total_matches"])
	assert.Equal(t, float64(2), files["total_files"])
	assert.Equal(t, float64(1), files["skipped_files"], "the file that is not text; the hidden one is not told of")
	assert.NotContains(t, files, "matches")

	count := f.ok(t, "grep", map[string]any{"pattern": "needle", "mode": "count"})
	assert.Equal(t, map[string]any{"mode": "count", "total_matches": float64(3), "total_files": float64(2), "skipped_files": float64(1), "cut": false}, count, "the totals only")

	content := f.ok(t, "grep", map[string]any{"pattern": `needle \w+`, "mode": "content"})
	assert.Equal(t, "a.txt:1: needle one\na.txt:3: needle two\nsub/b.txt:1: a needle here\n", content["matches"])
	assert.Equal(t, float64(3), content["total_matches"])
	inc := f.ok(t, "grep", map[string]any{"pattern": "needle", "mode": "content", "include": "b.*", "path": "sub"})
	assert.Equal(t, "sub/b.txt:1: a needle here\n", inc["matches"])

	none := f.ok(t, "grep", map[string]any{"pattern": "no such thing", "mode": "content"})
	assert.Equal(t, "", none["matches"], "no match is a result with nothing in it")
	assert.Equal(t, float64(0), none["total_matches"])

	bad := f.refused(t, "grep", map[string]any{"pattern": `(?<=x)y`}, "req.invalid.params")
	assert.Contains(t, bad.Reason, "RE2")
	assert.Contains(t, bad.Next, "RE2")
	f.refused(t, "grep", map[string]any{"pattern": "x", "mode": "lines"}, "req.invalid.params")

	// content pages by a cursor
	var lines []string
	for _, p := range f.pages(t, "grep", map[string]any{"pattern": "needle", "mode": "content", "limit": 2}) {
		lines = append(lines, strings.Split(strings.TrimSuffix(p["matches"].(string), "\n"), "\n")...)
	}
	assert.Len(t, lines, 3)

	// past the bound on what a search shows: counts, and how to narrow
	f.write(t, "big.txt", strings.Repeat("needle\n", contract.GrepContentCap+1))
	many := f.ok(t, "grep", map[string]any{"pattern": "^needle$", "mode": "content"})
	assert.Equal(t, "files", many["mode"])
	assert.Equal(t, true, many["too_many"])
	assert.Equal(t, []any{map[string]any{"path": "big.txt", "count": float64(contract.GrepContentCap + 1)}}, many["files"])
	assert.NotContains(t, many, "matches")
}

// A page of content never carries more text than one call may: long lines
// cut the page short, and the cursor goes on from the line after.
func TestGrepContentKeepsToTheTextOfOneCall(t *testing.T) {
	f := newFixture(t, nil)
	long := "needle " + strings.Repeat("x", 3000) + "\n"
	f.write(t, "long.txt", strings.Repeat(long, 90))
	total := 0
	for _, p := range f.pages(t, "grep", map[string]any{"pattern": "needle", "mode": "content"}) {
		text := p["matches"].(string)
		assert.LessOrEqual(t, len(text), contract.TextBytes)
		total += strings.Count(text, "\n")
	}
	assert.Equal(t, 90, total, "every line is on some page, once")
}

// `outline` answers the definitions with how each file was read, and pages.
func TestOutline(t *testing.T) {
	f := newFixture(t, nil)
	f.write(t, "svc/server.go", "package svc\n\ntype Server struct{}\n\nfunc (s *Server) Start() error { return nil }\n\nfunc New() *Server { return nil }\n")
	f.write(t, "svc/app.py", "class App:\n    def run(self):\n        pass\n")
	f.write(t, "svc/notes.txt", "not code\n")

	r := f.ok(t, "outline", map[string]any{"path": "svc"})
	assert.Equal(t, []any{map[string]any{"path": "svc/app.py", "read": "scanned"}, map[string]any{"path": "svc/server.go", "read": "parsed"}}, r["files"])
	byName := map[string]map[string]any{}
	for _, e := range r["entries"].([]any) {
		m := e.(map[string]any)
		byName[m["name"].(string)] = m
	}
	require.Contains(t, byName, "Start")
	assert.Equal(t, "method", byName["Start"]["kind"])
	assert.Equal(t, "Server", byName["Start"]["receiver"])
	assert.Equal(t, float64(5), byName["Start"]["line"])
	assert.Contains(t, byName["Start"]["signature"], "func (s *Server) Start() error")
	assert.Equal(t, "svc/server.go", byName["New"]["path"])
	assert.NotContains(t, byName["New"], "receiver")
	assert.Equal(t, "App", byName["run"]["receiver"])
	assert.Equal(t, float64(len(byName)), r["total"])
	assert.NotContains(t, r, "files_not_read")
	assert.Equal(t, float64(2), r["files_read"], "the two code files were read; a text file is not one")

	// a directory of shell files, as the first real use of the daemon had:
	// a shell function is found in either form, and a file that was read
	// and holds none is counted, so an empty answer is not a silence
	f.write(t, "lib/format.sh", "#!/usr/bin/env bash\n# formats a result\nformat_result() {\n  echo \"$1: $2\"\n}\n\nfunction usage {\n  echo usage\n}\n")
	f.write(t, "lib/run.sh", "#!/usr/bin/env bash\nset -e\n./calc.sh add 1 2\n")
	sh := f.ok(t, "outline", map[string]any{"path": "lib"})
	assert.Equal(t, []any{map[string]any{"path": "lib/format.sh", "read": "lines"}}, sh["files"], "the file with definitions is listed, and how it was read")
	assert.Equal(t, float64(2), sh["files_read"], "both shell files were read")
	names := []string{}
	for _, e := range sh["entries"].([]any) {
		m := e.(map[string]any)
		assert.Equal(t, "function", m["kind"])
		names = append(names, m["name"].(string))
	}
	assert.Equal(t, []string{"format_result", "usage"}, names)
	none := f.ok(t, "outline", map[string]any{"path": "lib/run.sh"})
	assert.Empty(t, none["entries"])
	assert.Equal(t, float64(1), none["files_read"])
	for _, d := range f.reg.Defs() {
		if d.Name == "outline" {
			assert.Contains(t, d.Description, "`files_read`")
		}
	}

	one := f.ok(t, "outline", map[string]any{"path": "svc/notes.txt"})
	assert.Equal(t, []any{map[string]any{"path": "svc/notes.txt", "read": "lines"}}, one["files"], "a file named alone is outlined whatever it is, by its lines")

	n := 0
	for _, p := range f.pages(t, "outline", map[string]any{"path": "svc", "limit": 2}) {
		n += len(p["entries"].([]any))
		assert.Equal(t, r["total"], p["total"])
	}
	assert.Equal(t, len(byName), n)
	f.refused(t, "outline", map[string]any{"path": "nope.go"}, "not_found.file")
}

// Over MCP, `grep` is text in its content mode and structured in the
// others, as the contract says of it.
func TestGrepOverMCPIsTextInContentModeOnly(t *testing.T) {
	f := newFixture(t, nil)
	srv := httptest.NewServer(mcp.Handler(f.reg, mcp.Options{Name: "workspace-test", Version: "0"}))
	defer srv.Close()
	ctx := context.Background()
	session, err := sdk.NewClient(&sdk.Implementation{Name: "test", Version: "0"}, nil).Connect(ctx, &sdk.StreamableClientTransport{Endpoint: srv.URL}, nil)
	require.NoError(t, err)
	defer session.Close()

	res, err := session.CallTool(ctx, &sdk.CallToolParams{Name: "grep", Arguments: map[string]any{"pattern": "func Add", "mode": "content"}})
	require.NoError(t, err)
	require.False(t, res.IsError)
	assert.Nil(t, res.StructuredContent)
	assert.Equal(t, "mode: content\ntotal_matches: 1\ntotal_files: 1\nskipped_files: 0\ncut: false\n---\ncalc.go:3: func Add(a, b int) int { return a - b }\n",
		res.Content[0].(*sdk.TextContent).Text)

	files, err := session.CallTool(ctx, &sdk.CallToolParams{Name: "grep", Arguments: map[string]any{"pattern": "func Add"}})
	require.NoError(t, err)
	require.False(t, files.IsError)
	assert.NotNil(t, files.StructuredContent, "the files mode is structured")
}

// A listing tool reads the tree as it is at each call: a file made by
// something else between two calls is in the next.
func TestTheListingToolsReadTheTreeAsItIs(t *testing.T) {
	f := newFixture(t, nil)
	before := f.ok(t, "glob", map[string]any{"pattern": "*.md"})
	assert.Equal(t, float64(0), before["total"])
	require.NoError(t, os.WriteFile(filepath.Join(f.sp.Root, "README.md"), []byte("# hi\n"), 0o644))
	after := f.ok(t, "glob", map[string]any{"pattern": "*.md"})
	assert.Equal(t, []any{"README.md"}, after["paths"])
}
