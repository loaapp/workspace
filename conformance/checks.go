package conformance

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/loaapp/workspace/contract"
	"github.com/loaapp/workspace/tool"
)

// checkDeclared: rules 1.5 and 5.1, on every tool the server lists.
func checkDeclared(_ context.Context, r *run) string {
	if len(r.tools) == 0 {
		r.failf("the server lists no tools")
	}
	for _, t := range r.tools {
		if strings.TrimSpace(t.Description) == "" {
			r.failf("%s: no description", t.Name)
		}
		if t.InputSchema == nil {
			r.failf("%s: no input schema", t.Name)
		} else if _, err := resolveSchema(t.InputSchema); err != nil {
			r.failf("%s: the input schema is not a valid schema: %v", t.Name, err)
		}
		if t.OutputSchema == nil {
			// the contract's four text-form tools list none (§3.4); no other may
			if !slices.Contains(contract.TextFormTools(), t.Name) {
				r.failf("%s: no result schema", t.Name)
			}
		} else if _, err := resolveSchema(t.OutputSchema); err != nil {
			r.failf("%s: the result schema is not a valid schema: %v", t.Name, err)
		} else if def, ok := contract.Def(t.Name); ok {
			// a tool listed under the contract's name is the contract's: it
			// publishes the contract's result schema with only the closing
			// removed (rule 5.2a), or none where the contract gives it a text form
			if at := difference(asJSON(t.OutputSchema), asJSON(tool.Open(def.Output)), ""); at != "" {
				r.failf("%s: its published result schema is not the contract's, with only the closing removed: they differ at %s", t.Name, at)
			}
		}
		if t.Annotations == nil {
			r.failf("%s: no hints", t.Name)
		}
	}
	return ""
}

// asJSON is a value as JSON reads it back: maps, slices, strings, numbers
// and booleans, whatever type held it.
func asJSON(v any) any {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	var out any
	if json.Unmarshal(raw, &out) != nil {
		return nil
	}
	return out
}

// difference names the first place, in a stable order, where two values read
// as JSON differ: "" when they are the same.
func difference(got, want any, at string) string {
	here := at
	if here == "" {
		here = "the top"
	}
	switch w := want.(type) {
	case map[string]any:
		g, ok := got.(map[string]any)
		if !ok {
			return here
		}
		keys := make([]string, 0, len(w)+len(g))
		for k := range w {
			keys = append(keys, k)
		}
		for k := range g {
			if _, both := w[k]; !both {
				keys = append(keys, k)
			}
		}
		slices.Sort(keys)
		for _, k := range keys {
			gv, gok := g[k]
			wv, wok := w[k]
			if gok != wok {
				return at + "/" + k
			}
			if d := difference(gv, wv, at+"/"+k); d != "" {
				return d
			}
		}
		return ""
	case []any:
		g, ok := got.([]any)
		if !ok || len(g) != len(w) {
			return here
		}
		for i := range w {
			if d := difference(g[i], w[i], at+"/"+strconv.Itoa(i)); d != "" {
				return d
			}
		}
		return ""
	}
	if !sameJSON(got, want) {
		return here
	}
	return ""
}

// checkBadInput needs no knowledge of a tool: one whose input schema requires
// an argument is called with none, and must refuse in the refusal's form.
func checkBadInput(ctx context.Context, r *run) string {
	tried := 0
	for _, t := range r.tools {
		if !requiresAnArgument(t.InputSchema) {
			continue
		}
		tried++
		r.refusal(ctx, t.Name, map[string]any{}, "req.invalid")
	}
	if tried == 0 {
		return "no tool listed requires an argument"
	}
	return ""
}

func requiresAnArgument(schema any) bool {
	raw, err := json.Marshal(schema)
	if err != nil {
		return false
	}
	var s struct {
		Required []string `json:"required"`
	}
	return json.Unmarshal(raw, &s) == nil && len(s.Required) > 0
}

// contractResults is checkResults through the contract's tools, where the server lists read and write.
func contractResults(ctx context.Context, r *run) string {
	r.holdSchema = true
	defer func() { r.holdSchema = false }()
	path := r.path("results.txt")
	w := r.result(ctx, "write", map[string]any{"path": path, "content": "one\ntwo\nthree\n"})
	if w == nil {
		return ""
	}
	if rd := r.result(ctx, "read", map[string]any{"path": path}); rd != nil {
		if rd["version"] != w["version"] {
			r.failf("read(path=%s): the version %v is not the version write returned, %v", path, rd["version"], w["version"])
		}
		if content, _ := rd["content"].(string); !strings.Contains(content, "two") {
			r.failf("read(path=%s): the content does not hold what was written", path)
		}
	}
	if r.tool("patch") != nil {
		r.result(ctx, "patch", map[string]any{"patch": patchText("*** Add File: "+r.path("results-patch.txt"), "+one")})
	}
	if r.tool("change") != nil {
		r.result(ctx, "change", map[string]any{"operations": []any{map[string]any{"op": "write", "path": r.path("results-change.txt"), "content": "one\n"}}})
	}
	if r.tool("shell") != nil {
		if sh := r.result(ctx, "shell", map[string]any{"command": "echo conformance"}); sh != nil {
			if out, _ := sh["output"].(string); !strings.Contains(out, "conformance") {
				r.failf("shell(command=echo conformance): the output does not hold what the command printed")
			}
		}
	}
	return ""
}

// contractRefusals is checkRefusals on the refusals the checker can provoke from the contract's tools.
func contractRefusals(ctx context.Context, r *run) string {
	r.refusal(ctx, "read", map[string]any{"path": r.path("no-such-file.txt")}, "not_found")
	r.refusal(ctx, "read", map[string]any{"path": "../../../../outside-the-root.txt"}, "req.invalid.path")
	path := r.path("refusals.txt")
	if r.result(ctx, "write", map[string]any{"path": path, "content": "first\n"}) != nil {
		// Overwriting without the version, and with a wrong one.
		r.refusal(ctx, "write", map[string]any{"path": path, "content": "second\n"}, "conflict.version")
		r.refusal(ctx, "write", map[string]any{"path": path, "content": "second\n", "version": "000000000000"}, "conflict.version")
		// Past the end there is nothing to page to: a refusal, not an empty
		// result a caller might take for an empty file.
		r.refusal(ctx, "read", map[string]any{"path": path, "offset": 99}, "req.invalid")
	}
	if r.tool("patch") != nil {
		// a patch that does not parse, and one whose hunk is not in the file
		r.refusal(ctx, "patch", map[string]any{"patch": "*** Update File: " + path + "\n-first\n+second\n"}, "req.invalid.patch")
		r.refusal(ctx, "patch", map[string]any{"patch": patchText("*** Update File: "+path, "-no such line", "+second")}, "conflict.patch_verification")
	}
	if r.tool("change") != nil {
		// a delete that names no version, and one that names another
		r.refusal(ctx, "change", map[string]any{"operations": []any{map[string]any{"op": "delete", "path": path}}}, "conflict.version")
		r.refusal(ctx, "change", map[string]any{"operations": []any{map[string]any{"op": "delete", "path": path, "version": "000000000000"}}}, "conflict.version")
	}
	return ""
}

// refusal calls a tool and expects a refusal whose code has the prefix. It
// holds the refusal to its form, in the text and in the structured part.
func (r *run) refusal(ctx context.Context, name string, args map[string]any, prefix string) {
	r.refusalOf(ctx, name, args, prefix)
}

// refusalOf is refusal, answering the refusal as its text says it, nil
// where there is none in the refusal's form.
func (r *run) refusalOf(ctx context.Context, name string, args map[string]any, prefix string) *tool.Refusal {
	a, err := r.call(ctx, name, args)
	if err != nil {
		r.failf("%s%s: expected a refusal as a tool result, got a protocol error: %v", name, show(args), err)
		return nil
	}
	if !a.isError {
		r.failf("%s%s: expected a refusal, got a result", name, show(args))
		return nil
	}
	return r.refusalForm(name, args, a, prefix)
}

// refusalForm holds an answer that is a refusal to its form, in the text and
// in the structured part, and its code to the prefix ("" holds it to none).
// It answers the refusal as its text says it, nil where there is none in the
// refusal's form.
func (r *run) refusalForm(name string, args map[string]any, a *answer, prefix string) *tool.Refusal {
	fromText, err := tool.ParseRefusalText(a.text)
	if err != nil {
		r.failf("%s%s: the refusal's text is not in the refusal's form (%v): %s", name, show(args), err, oneLine(a.text))
		return nil
	}
	if err := fromText.Check(); err != nil {
		r.failf("%s%s: the refusal's text: %v", name, show(args), err)
	}
	if !strings.HasPrefix(fromText.Code, prefix) {
		r.failf("%s%s: the refusal's code is %s, expected one beginning %s", name, show(args), fromText.Code, prefix)
	}
	if a.raw == nil {
		r.failf("%s%s: the refusal has no structured part for a client layer to act on", name, show(args))
		return fromText
	}
	var structured tool.Refusal
	if err := json.Unmarshal(a.raw, &structured); err != nil {
		r.failf("%s%s: the refusal's structured part does not hold the refusal's fields: %v", name, show(args), err)
		return fromText
	}
	if err := structured.Check(); err != nil {
		r.failf("%s%s: the refusal's structured part: %v", name, show(args), err)
	}
	if structured.Text() != fromText.Text() {
		r.failf("%s%s: the refusal's text and its structured part disagree", name, show(args))
	}
	return fromText
}

// The bounds the checker holds results to. A read of workspace/1 returns at
// most 2,000 lines; no result of any tool may pass the size below.
const (
	readLineBound  = 2000
	resultMaxBytes = 256 << 10
)

// contractBounds is checkBounds on the contract's read and shell.
func contractBounds(ctx context.Context, r *run) string {
	// A file longer than a read's bound, small enough to write in one call.
	const total = readLineBound + 500
	var b strings.Builder
	for i := 1; i <= total; i++ {
		fmt.Fprintf(&b, "line %d\n", i)
	}
	path := r.path("bounds.txt")
	if r.result(ctx, "write", map[string]any{"path": path, "content": b.String()}) == nil {
		return ""
	}
	seen, offset := 0, 1
	for page := 1; ; page++ {
		args := map[string]any{"path": path, "offset": offset}
		a, err := r.call(ctx, "read", args)
		if err != nil || a.isError {
			r.failf("read%s: expected a page of the file", show(args))
			return ""
		}
		if len(a.raw) > resultMaxBytes {
			r.failf("read%s: the result is %d bytes, past any bound", show(args), len(a.raw))
		}
		rd, _ := a.structured.(map[string]any)
		if form := r.textForm("read"); form != nil && a.structured == nil {
			rd, _ = form.ParseText(a.text)
		}
		start, end, ok := lineRange(rd["lines"])
		if !ok {
			r.failf("read%s: the result does not say which lines it holds (`lines`, as `first-last`)", show(args))
			return ""
		}
		cut := rd["cut"] == true
		if end-start+1 > readLineBound {
			r.failf("read%s: %d lines in one result, past the bound of %d", show(args), end-start+1, readLineBound)
		}
		if start != offset {
			r.failf("read%s: the result starts at line %d", show(args), start)
			return ""
		}
		seen += end - start + 1
		if end >= total {
			if cut {
				r.failf("read%s: the result reaches the last line and says it was cut", show(args))
			}
			break
		}
		if !cut {
			r.failf("read%s: the result stops at line %d of %d and does not say it was cut", show(args), end, total)
			return ""
		}
		next := number(rd["next_offset"])
		if next != end+1 {
			r.failf("read%s: the result was cut at line %d and does not say how to get the rest (next_offset is %v)", show(args), end, rd["next_offset"])
			return ""
		}
		if page > total {
			r.failf("read(path=%s): the pages do not end", path)
			return ""
		}
		offset = next
	}
	if seen != total {
		r.failf("read(path=%s): following next_offset returned %d lines of %d", path, seen, total)
	}

	if r.tool("shell") != nil {
		// A command that prints far more than any bound.
		args := map[string]any{"command": "i=0; while [ $i -lt 60000 ]; do echo 0123456789abcdef; i=$((i+1)); done"}
		a, err := r.call(ctx, "shell", args)
		switch {
		case err != nil || a.isError:
			r.failf("shell%s: expected a result", show(args))
		case len(a.raw) > resultMaxBytes || len(a.text) > resultMaxBytes:
			r.failf("shell%s: the result is %d bytes, past any bound", show(args), max(len(a.raw), len(a.text)))
		default:
			sh, _ := a.structured.(map[string]any)
			if form := r.textForm("shell"); form != nil && a.structured == nil {
				sh, _ = form.ParseText(a.text)
			}
			if sh["cut"] != true {
				r.failf("shell%s: the command printed about a megabyte and the result does not say it was cut", show(args))
			}
		}
	}
	return ""
}

// contractRepeat is checkRepeat on the contract's read.
func contractRepeat(ctx context.Context, r *run) string {
	path := r.path("repeat.txt")
	if r.result(ctx, "write", map[string]any{"path": path, "content": "the same\n"}) == nil {
		return ""
	}
	first, err1 := r.call(ctx, "read", map[string]any{"path": path})
	second, err2 := r.call(ctx, "read", map[string]any{"path": path})
	if err1 != nil || err2 != nil {
		r.failf("read(path=%s): a call failed at the protocol", path)
		return ""
	}
	if string(first.raw) != string(second.raw) || first.text != second.text {
		r.failf("read(path=%s): two calls against the same file gave different results", path)
	}
	return ""
}

// checkStable: rule 1.3. The list is read again and compared with the list the
// run began with, in order.
func checkStable(ctx context.Context, r *run) string {
	// A second client, because a client may keep the list it was first given
	// for as long as the server said it could.
	fresh, err := r.connect(ctx)
	if err != nil {
		r.failf("connecting again to list the tools failed: %v", err)
		return ""
	}
	defer fresh.Close()
	again, err := listTools(ctx, fresh)
	if err != nil {
		r.failf("listing the tools again failed: %v", err)
		return ""
	}
	before, _ := json.Marshal(r.tools)
	after, _ := json.Marshal(again)
	if string(before) == string(after) {
		return ""
	}
	if len(again) != len(r.tools) {
		r.failf("the server listed %d tools at the start of the run and %d at the end", len(r.tools), len(again))
		return ""
	}
	for i := range again {
		a, _ := json.Marshal(r.tools[i])
		b, _ := json.Marshal(again[i])
		if string(a) != string(b) {
			if r.tools[i].Name != again[i].Name {
				r.failf("the list's order changed: position %d was %s and is now %s", i+1, r.tools[i].Name, again[i].Name)
			} else {
				r.failf("%s: its definition changed during the run", again[i].Name)
			}
		}
	}
	return ""
}

// lineRange reads read's `lines`, `first-last`.
func lineRange(v any) (first, last int, ok bool) {
	s, _ := v.(string)
	a, b, found := strings.Cut(s, "-")
	first, err1 := strconv.Atoi(a)
	last, err2 := strconv.Atoi(b)
	return first, last, found && err1 == nil && err2 == nil
}

func number(v any) int {
	f, _ := v.(float64)
	return int(f)
}
