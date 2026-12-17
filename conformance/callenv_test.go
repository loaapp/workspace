package conformance_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/loaapp/workspace/conformance"
	"github.com/loaapp/workspace/tool"
)

// callEnvServer lists workspace (read-only) and shell, and takes environment
// values with a call to shell as the contract says, except where a fault says
// otherwise. A fault of "takes-none" is a server that refuses the key as such.
func callEnvServer(fault string) http.Handler {
	s := sdk.NewServer(&sdk.Implementation{Name: "callenv", Version: "1"}, nil)
	open := map[string]any{"type": "object", "additionalProperties": true}
	in := map[string]any{"type": "object", "additionalProperties": false}
	const key = "run.loa.workspace/env"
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
			if _, has := supplied(req); has && fault != "other-tool-takes" {
				return refuse(tool.Refusal{Code: "req.invalid.params", Reason: "workspace takes no environment values", Now: "nothing was done", Next: "call workspace again without them", Retry: "no"}, "_meta."+key), nil
			}
			return ok(map[string]any{}), nil
		})
	var mu sync.Mutex
	remembered := map[string]string{}
	s.AddTool(&sdk.Tool{Name: "shell", Description: "Runs a command.", Annotations: &sdk.ToolAnnotations{}, OutputSchema: open,
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{"command": map[string]any{"type": "string"}}, "required": []any{"command"}}},
		func(_ context.Context, req *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
			env, has := supplied(req)
			if has && fault == "takes-none" {
				return refuse(tool.Refusal{Code: "req.invalid.params", Reason: "this workspace takes no environment values", Now: "nothing was done", Next: "call shell again without them", Retry: "no"}, "_meta."+key), nil
			}
			mu.Lock()
			defer mu.Unlock()
			for name, v := range env {
				text, _ := v.(string)
				if (name == "PATH" || name == "LD_PRELOAD") && fault != "path-allowed" {
					reason := "the call's environment may not set " + name
					if fault == "echoes-in-refusal" {
						reason += " (" + text + ")"
					}
					return refuse(tool.Refusal{Code: "req.invalid.params", Reason: reason, Now: "nothing was done", Next: "call shell again with another name", Retry: "no"}, "_meta."+key+"."+name), nil
				}
				if fault == "remembers" {
					remembered[name] = text
				}
			}
			var out strings.Builder
			out.WriteString("value=")
			for name, v := range env {
				text, _ := v.(string)
				switch fault {
				case "no-redaction":
					out.WriteString(text)
				case "no-label":
					out.WriteString("***")
				default:
					out.WriteString("[" + name + "]")
				}
			}
			if len(env) == 0 {
				for name := range remembered {
					out.WriteString("[" + name + "]")
				}
			}
			return ok(map[string]any{"process": "p1", "state": "exited", "exit": 0, "changed": 0, "output_bytes": out.Len(), "elapsed_seconds": 0, "output": out.String(), "cut": false}), nil
		})
	return sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return s }, &sdk.StreamableHTTPOptions{Stateless: true})
}

// The two cases of environment values on a call hold a server to what the
// contract says, each its own, and each is failed by a server that breaks only
// its rule.
func TestEachCallEnvFaultFailsItsCheck(t *testing.T) {
	cases := []string{"CallEnvIsRedactedFromOutput", "CallEnvIsRefusedWhereItCannotBeTaken"}
	report := runAgainst(t, callEnvServer(""), cases...)
	for _, c := range report.Checks {
		if c.Status != conformance.Passed {
			t.Errorf("a server that takes environment values as the contract says: %s is %s %s %v", c.Name, c.Status, c.Reason, c.Failures)
		}
	}
	// a server that takes none is skipped, saying so
	for _, c := range runAgainst(t, callEnvServer("takes-none"), cases...).Checks {
		if c.Status != conformance.Skipped || !strings.Contains(c.Reason, "takes no environment values") {
			t.Errorf("a server that takes none: %s is %s %q", c.Name, c.Status, c.Reason)
		}
	}
	for fault, want := range map[string]string{
		"no-redaction":      "CallEnvIsRedactedFromOutput",
		"no-label":          "CallEnvIsRedactedFromOutput",
		"remembers":         "CallEnvIsRedactedFromOutput",
		"other-tool-takes":  "CallEnvIsRefusedWhereItCannotBeTaken",
		"path-allowed":      "CallEnvIsRefusedWhereItCannotBeTaken",
		"echoes-in-refusal": "CallEnvIsRefusedWhereItCannotBeTaken",
	} {
		report := runAgainst(t, callEnvServer(fault), cases...)
		for _, c := range report.Checks {
			switch {
			case c.Name == want && c.Status != conformance.Failed:
				t.Errorf("%s: %s is %s, want fail:\n%s", fault, c.Name, c.Status, describe(report))
			case c.Name != want && c.Status == conformance.Failed:
				t.Errorf("%s: %s failed too:\n%s", fault, c.Name, describe(report))
			}
			for _, f := range c.Failures {
				if strings.Contains(f, "-env-value-0451") {
					t.Errorf("%s: the report holds the run's value: %s", fault, f)
				}
			}
		}
	}
}
