package mcp

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/loaapp/workspace/tool"
)

// A registry of one tool that says what it was told of its call: the id,
// whether progress was asked for, and, for the id `again`, that its answer
// is a repeat. It tells of its progress twice.
func telling(t *testing.T) *tool.Registry {
	t.Helper()
	reg := tool.NewRegistry()
	err := reg.Add(tool.Tool{
		Def: tool.Def{
			Name: "tell", Description: "Says what it was told of its call.",
			Input: map[string]any{"type": "object"},
			Output: map[string]any{"type": "object", "properties": map[string]any{
				"id": map[string]any{"type": "string"}, "progress": map[string]any{"type": "boolean"}, "by": map[string]any{"type": "string"}},
				"required": []any{"id", "progress"}},
			Hints: tool.Hints{ReadOnly: true},
		},
		Handler: func(ctx context.Context, _ json.RawMessage) (any, error) {
			c := tool.CallOf(ctx)
			if c.ID == "again" {
				c.Repeat()
			}
			c.Tell("still at work")
			c.Tell("nearly there")
			by, _ := c.Meta["run.loa.test/by"].(string)
			return map[string]any{"id": c.ID, "progress": c.Progress != nil, "by": by}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return reg
}

func connect(t *testing.T, reg *tool.Registry, opts *sdk.ClientOptions) *sdk.ClientSession {
	t.Helper()
	srv := httptest.NewServer(Handler(reg, Options{Name: "test", Version: "0"}))
	t.Cleanup(srv.Close)
	client := sdk.NewClient(&sdk.Implementation{Name: "test-client", Version: "0"}, opts)
	session, err := client.Connect(context.Background(), &sdk.StreamableClientTransport{Endpoint: srv.URL}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { session.Close() })
	return session
}

func told(t *testing.T, res *sdk.CallToolResult) map[string]any {
	t.Helper()
	raw, err := json.Marshal(res.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("%v: %s", err, raw)
	}
	return m
}

// The id a caller puts in a call's `_meta` reaches the tool, with the rest
// of the `_meta` as it was sent, and an answer the tool marks as a repeat is
// marked so in the result's `_meta` (docs/workspace-1.md §3.7).
func TestACallsIDReachesTheToolAndARepeatIsMarked(t *testing.T) {
	session := connect(t, telling(t), nil)
	ctx := context.Background()

	res, err := session.CallTool(ctx, &sdk.CallToolParams{Name: "tell", Meta: sdk.Meta{tool.MetaCall: "first", "run.loa.test/by": "someone"}})
	if err != nil || res.IsError {
		t.Fatalf("%v %+v", err, res)
	}
	if got := told(t, res); got["id"] != "first" || got["by"] != "someone" || got["progress"] != false {
		t.Errorf("the tool was told %v", got)
	}
	if _, marked := res.Meta[tool.MetaRepeated]; marked {
		t.Error("a first call was marked as a repeat")
	}

	res, err = session.CallTool(ctx, &sdk.CallToolParams{Name: "tell", Meta: sdk.Meta{tool.MetaCall: "again"}})
	if err != nil || res.IsError {
		t.Fatalf("%v %+v", err, res)
	}
	if res.Meta[tool.MetaRepeated] != true {
		t.Errorf("a repeat is not marked: _meta = %v", res.Meta)
	}

	res, err = session.CallTool(ctx, &sdk.CallToolParams{Name: "tell"})
	if err != nil || res.IsError {
		t.Fatalf("%v %+v", err, res)
	}
	if got := told(t, res); got["id"] != "" {
		t.Errorf("without an id the tool was told %v", got)
	}

	// an id that cannot be honoured is refused, not dropped
	for _, bad := range []any{12, "", string(make([]byte, tool.MaxCallID+1))} {
		res, err = session.CallTool(ctx, &sdk.CallToolParams{Name: "tell", Meta: sdk.Meta{tool.MetaCall: bad}})
		if err != nil {
			t.Fatal(err)
		}
		if !res.IsError {
			t.Fatalf("an id of %T was taken", bad)
		}
		ref, err := tool.ParseRefusalText(res.Content[0].(*sdk.TextContent).Text)
		if err != nil || ref.Code != "req.invalid.params" || ref.Check() != nil {
			t.Errorf("the refusal: %v %+v", err, ref)
		}
	}
}

// A caller that asked for progress is sent it while the call is at work, on
// the call's own response; one that did not is sent none (§3.9).
func TestProgressIsSentToACallerThatAskedForIt(t *testing.T) {
	got := make(chan *sdk.ProgressNotificationParams, 8)
	session := connect(t, telling(t), &sdk.ClientOptions{
		ProgressNotificationHandler: func(_ context.Context, req *sdk.ProgressNotificationClientRequest) { got <- req.Params },
	})
	params := &sdk.CallToolParams{Name: "tell"}
	params.SetProgressToken("token-1")
	res, err := session.CallTool(context.Background(), params)
	if err != nil || res.IsError {
		t.Fatalf("%v %+v", err, res)
	}
	if told(t, res)["progress"] != true {
		t.Error("the tool was not told that progress was asked for")
	}
	for i, want := range []string{"still at work", "nearly there"} {
		select {
		case p := <-got:
			if p.Message != want || p.Progress != float64(i+1) || p.ProgressToken != "token-1" {
				t.Errorf("progress %d = %+v", i+1, p)
			}
		case <-time.After(hangGuard):
			t.Fatalf("progress %d never came", i+1)
		}
	}

	res, err = session.CallTool(context.Background(), &sdk.CallToolParams{Name: "tell"})
	if err != nil || res.IsError {
		t.Fatalf("%v %+v", err, res)
	}
	select {
	case p := <-got:
		t.Errorf("progress was sent to a caller that asked for none: %+v", p)
	default:
	}
}
