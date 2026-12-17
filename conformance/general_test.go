package conformance_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/loaapp/workspace/conformance"
	"github.com/loaapp/workspace/tool"
)

// other is a server that lists none of the contract's tools: a few read-only
// tools of its own, each with an output schema, one of which breaks a rule
// by the fault it is given, and one tool that is not read-only and must
// never be called.
type other struct {
	mu     sync.Mutex
	counts map[string]int
	called []string
}

func (o *other) handler(fault string) http.Handler {
	o.counts = map[string]int{}
	s := sdk.NewServer(&sdk.Implementation{Name: "other", Version: "1"}, nil)
	schema := map[string]any{
		"type": "object", "properties": map[string]any{"n": map[string]any{"type": "integer"}},
		"required": []any{"n"}, "additionalProperties": true,
	}
	in := map[string]any{"type": "object"}
	needs := map[string]any{"type": "object", "properties": map[string]any{"id": map[string]any{"type": "string"}}, "required": []any{"id"}}
	hint := &sdk.ToolAnnotations{ReadOnlyHint: true}
	ok := func(v any) *sdk.CallToolResult {
		raw, _ := json.Marshal(v)
		return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: string(raw)}}, StructuredContent: json.RawMessage(raw)}
	}
	add := func(name string, input any, hinted *sdk.ToolAnnotations, h func(args map[string]any) *sdk.CallToolResult) {
		s.AddTool(&sdk.Tool{Name: name, Description: "Tool " + name + ".", InputSchema: input, OutputSchema: schema, Annotations: hinted},
			func(_ context.Context, req *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
				var args map[string]any
				_ = json.Unmarshal(req.Params.Arguments, &args)
				o.mu.Lock()
				o.counts[name]++
				n := o.counts[name]
				o.called = append(o.called, name)
				o.mu.Unlock()
				args["#"] = n
				return h(args), nil
			})
	}
	add("fits", in, hint, func(map[string]any) *sdk.CallToolResult { return ok(map[string]any{"n": 1}) })
	add("lookup", needs, hint, func(a map[string]any) *sdk.CallToolResult {
		if a["id"] == "gone" {
			return refusalResult(fault != "bad-refusal")
		}
		return ok(map[string]any{"n": 2})
	})
	add("breaks", in, hint, func(map[string]any) *sdk.CallToolResult {
		if fault == "schema" {
			return ok(map[string]any{"n": "one"})
		}
		return ok(map[string]any{"n": 3})
	})
	add("big", in, hint, func(map[string]any) *sdk.CallToolResult {
		if fault == "big" {
			return ok(map[string]any{"n": 4, "text": strings.Repeat("x", 300<<10)})
		}
		return ok(map[string]any{"n": 4})
	})
	add("drifts", in, hint, func(a map[string]any) *sdk.CallToolResult {
		if fault == "drift" {
			return ok(map[string]any{"n": a["#"]})
		}
		return ok(map[string]any{"n": 5})
	})
	add("destroys", in, &sdk.ToolAnnotations{}, func(map[string]any) *sdk.CallToolResult { return ok(map[string]any{"n": 6}) })
	return sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return s }, &sdk.StreamableHTTPOptions{Stateless: true})
}

// refusalResult is a refusal, in the refusal's form or in prose.
func refusalResult(inForm bool) *sdk.CallToolResult {
	if !inForm {
		return &sdk.CallToolResult{IsError: true, Content: []sdk.Content{&sdk.TextContent{Text: "no such thing"}}}
	}
	ref := tool.Refusal{Code: "not_found", Reason: "there is no such thing", Now: "nothing is stored under that id",
		Next: "list what exists and call again with one of its ids", Retry: "no"}
	text := ref.Text()
	return &sdk.CallToolResult{IsError: true, Content: []sdk.Content{&sdk.TextContent{Text: text}}, StructuredContent: ref}
}

var general = []string{"ResultsFitTheirSchema", "RefusalsAreAnswers", "ResultsAreBounded", "SameCallSameResult"}

func runOther(t *testing.T, fault string, calls map[string][]map[string]any) (*conformance.Report, *other, error) {
	t.Helper()
	o := &other{}
	srv := httptest.NewServer(o.handler(fault))
	t.Cleanup(srv.Close)
	report, err := conformance.Run(context.Background(), conformance.Options{
		Endpoint: srv.URL, Scratch: ".conformance-test", ID: "test", Version: "test", Only: general, Calls: calls,
	})
	return report, o, err
}

func statusOf(r *conformance.Report, name string) conformance.Check {
	for _, c := range r.Checks {
		if c.Name == name {
			return c
		}
	}
	return conformance.Check{}
}

func TestTheGeneralPassRunsOnAServerWithNoContractTools(t *testing.T) {
	calls := map[string][]map[string]any{"lookup": {{"id": "x"}, {"id": "gone"}}}
	report, o, err := runOther(t, "", calls)
	if err != nil {
		t.Fatal(err)
	}
	if report.Passed != 4 || report.Failed != 0 || report.Skipped != 0 {
		t.Fatalf("want the four checks passed:\n%s", describe(report))
	}
	for _, name := range o.called {
		if name == "destroys" {
			t.Fatalf("a tool that is not read-only was called: %v", o.called)
		}
	}
	if o.counts["lookup"] == 0 || o.counts["fits"] == 0 {
		t.Errorf("the read-only tools were not called: %v", o.counts)
	}
}

func TestEachGeneralFaultFailsItsCheck(t *testing.T) {
	for fault, want := range map[string]string{
		"schema":      "ResultsFitTheirSchema",
		"bad-refusal": "RefusalsAreAnswers",
		"big":         "ResultsAreBounded",
		"drift":       "SameCallSameResult",
	} {
		calls := map[string][]map[string]any{"lookup": {{"id": "gone"}}}
		report, o, err := runOther(t, fault, calls)
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range general {
			c := statusOf(report, name)
			switch {
			case name == want && c.Status != conformance.Failed:
				t.Errorf("%s: %s is %s, want fail:\n%s", fault, name, c.Status, describe(report))
			case name != want && c.Status != conformance.Passed:
				t.Errorf("%s: %s is %s, want ok:\n%s", fault, name, c.Status, describe(report))
			}
		}
		if slicesContains(o.called, "destroys") {
			t.Errorf("%s: a tool that is not read-only was called", fault)
		}
	}
}

func slicesContains(s []string, v string) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

// A tool that requires an argument is not called without calls for it, and
// when nothing at all can be called the checks are skipped and say why.
func TestAToolThatNeedsAnArgumentIsNotCalledWithout(t *testing.T) {
	report, o, err := runOther(t, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if o.counts["lookup"] != 0 {
		t.Errorf("lookup requires an argument and was called: %v", o.counts)
	}
	if report.Passed != 4 {
		t.Errorf("the other tools were callable:\n%s", describe(report))
	}

	s := sdk.NewServer(&sdk.Implementation{Name: "only-needs", Version: "1"}, nil)
	s.AddTool(&sdk.Tool{
		Name: "lookup", Description: "Looks up.", Annotations: &sdk.ToolAnnotations{ReadOnlyHint: true},
		InputSchema:  map[string]any{"type": "object", "properties": map[string]any{"id": map[string]any{"type": "string"}}, "required": []any{"id"}},
		OutputSchema: map[string]any{"type": "object"},
	}, func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		t.Error("called without arguments")
		return &sdk.CallToolResult{}, nil
	})
	r := runAgainst(t, sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return s }, &sdk.StreamableHTTPOptions{Stateless: true}), general...)
	if r.Skipped != 4 {
		t.Fatalf("want all four skipped:\n%s", describe(r))
	}
	for _, c := range r.Checks {
		if !strings.Contains(c.Reason, "no read-only tool the run can call: give arguments with --calls") {
			t.Errorf("%s: reason %q", c.Name, c.Reason)
		}
	}
}

func TestCallsNameOnlyReadOnlyToolsTheServerLists(t *testing.T) {
	for name, calls := range map[string]map[string][]map[string]any{
		"unlisted": {"nope": {{}}},
		"not-read": {"destroys": {{}}},
		"contract": {"read": {{"path": "x"}}},
	} {
		_, o, err := runOther(t, "", calls)
		if !errors.Is(err, conformance.ErrBadCalls) {
			t.Errorf("%s: err = %v", name, err)
		}
		if len(o.called) != 0 {
			t.Errorf("%s: the run called %v before it refused", name, o.called)
		}
	}
}

// credentialServer lists workspace (read-only), git_fetch and git_push, and
// takes a credential with a call as the contract says, except where a fault
// says otherwise.
func credentialServer(fault string) http.Handler {
	s := sdk.NewServer(&sdk.Implementation{Name: "credential", Version: "1"}, nil)
	open := map[string]any{"type": "object", "additionalProperties": true}
	in := map[string]any{"type": "object", "additionalProperties": false}
	const key = "run.loa.workspace/credential"
	refuse := func(ref tool.Refusal, field string) *sdk.CallToolResult {
		ref.Details = map[string]any{"field": field}
		return &sdk.CallToolResult{IsError: true, Content: []sdk.Content{&sdk.TextContent{Text: ref.Text()}}, StructuredContent: ref}
	}
	ok := func(v any) *sdk.CallToolResult {
		raw, _ := json.Marshal(v)
		return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: string(raw)}}, StructuredContent: json.RawMessage(raw)}
	}
	supplied := func(req *sdk.CallToolRequest) (map[string]any, bool) {
		c, has := req.Params.Meta[key].(map[string]any)
		return c, has
	}
	s.AddTool(&sdk.Tool{Name: "workspace", Description: "Says what this is.", InputSchema: in, OutputSchema: open, Annotations: &sdk.ToolAnnotations{ReadOnlyHint: true}},
		func(_ context.Context, req *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
			if _, has := supplied(req); has && fault != "other-tool" {
				return refuse(tool.Refusal{Code: "req.invalid.params", Reason: "workspace takes no credential", Now: "nothing was done", Next: "call workspace again without it", Retry: "no"}, "_meta."+key), nil
			}
			return ok(map[string]any{"repositories": []any{map[string]any{"remote": "https://example.invalid/app.git"}}, "now": "2026-12-15T09:00:00Z"}), nil
		})
	// a changing tool with a required argument, which the key must be refused
	// on as on any other
	s.AddTool(&sdk.Tool{Name: "write", Description: "Writes a file.", OutputSchema: open, Annotations: &sdk.ToolAnnotations{},
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{"path": map[string]any{"type": "string"}}, "required": []any{"path"}}},
		func(_ context.Context, req *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
			if _, has := supplied(req); has && fault != "write-takes" {
				return refuse(tool.Refusal{Code: "req.invalid.params", Reason: "write takes no credential", Now: "nothing was done", Next: "call write again without it", Retry: "no"}, "_meta."+key), nil
			}
			return ok(map[string]any{}), nil
		})
	for _, name := range []string{"git_fetch", "git_push"} {
		s.AddTool(&sdk.Tool{Name: name, Description: "Talks to the remote.", InputSchema: in, OutputSchema: open, Annotations: &sdk.ToolAnnotations{}},
			func(_ context.Context, req *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
				c, has := supplied(req)
				if !has {
					next := "tell your user the workspace needs a credential: the host that runs you supplies it in `_meta` under `" + key + "`, and you never put a token anywhere"
					if fault == "no-where" {
						next = "tell your user the workspace needs a credential"
					}
					return refuse(tool.Refusal{Code: "needs.credential", Reason: "the remote asked for a credential", Now: "nothing was sent", Next: next, Retry: "no"}, "repo"), nil
				}
				if fault == "expired-accepted" {
					return ok(map[string]any{"remote": "https://example.invalid/app.git", "moved": []any{}, "total": 0}), nil
				}
				reason := "the credential on the call has ended"
				if fault == "echo" {
					reason += " (" + c["token"].(string) + ")"
				}
				return refuse(tool.Refusal{Code: "unavailable.credential", Reason: reason, Now: "nothing was sent", Next: "make a new one and call again", Retry: "yes"}, "_meta."+key+".expires_at"), nil
			})
	}
	return sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return s }, &sdk.StreamableHTTPOptions{Stateless: true})
}

// The four cases of a credential on a call hold a server to what the
// contract says, each its own, and each is failed by a server that breaks
// only its rule.
func TestEachCredentialFaultFailsItsCheck(t *testing.T) {
	cases := []string{"CallerCredentialIsNotEchoed", "CallerCredentialIsRefusedOnOtherTools", "MissingCallerCredentialNeedsOne", "ExpiredCallerCredentialIsUnavailable"}
	report := runAgainst(t, credentialServer(""), cases...)
	for _, c := range report.Checks {
		if c.Status != conformance.Passed {
			t.Errorf("a server that takes a credential as the contract says: %s is %s %s %v", c.Name, c.Status, c.Reason, c.Failures)
		}
	}
	// (a refusal that echoes the credential also fails the case that reads
	// the refusal of an expired one, which holds the same rule)
	for fault, want := range map[string]string{
		"echo":             "CallerCredentialIsNotEchoed",
		"other-tool":       "CallerCredentialIsRefusedOnOtherTools",
		"write-takes":      "CallerCredentialIsRefusedOnOtherTools",
		"no-where":         "MissingCallerCredentialNeedsOne",
		"expired-accepted": "ExpiredCallerCredentialIsUnavailable",
	} {
		report := runAgainst(t, credentialServer(fault), cases...)
		for _, c := range report.Checks {
			switch {
			case c.Name == want && c.Status != conformance.Failed:
				t.Errorf("%s: %s is %s, want fail:\n%s", fault, c.Name, c.Status, describe(report))
			case c.Name != want && c.Status == conformance.Failed && !(fault == "echo" && c.Name == "ExpiredCallerCredentialIsUnavailable"):
				t.Errorf("%s: %s failed too:\n%s", fault, c.Name, describe(report))
			}
			for _, f := range c.Failures {
				if strings.Contains(f, "conformance-test-caller-token") {
					t.Errorf("%s: the report holds the run's token: %s", fault, f)
				}
			}
		}
	}
}
