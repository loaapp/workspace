// Package mcp binds a tool registry to MCP. It is transport only: every rule a
// tool keeps lives in package tool, and this package says how a result and a
// refusal are carried (docs/workspace-1.md §3.4, §3.6). The protocol itself is
// the official SDK's; nothing of it is written here.
package mcp

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/loaapp/workspace/tool"
)

// Options configures a server.
type Options struct {
	// Name and Version identify the server to a client.
	Name, Version string
	// KeepAlive is how long a call's response may stay silent before a comment
	// line is written on it, and how often after. Zero turns it off. A proxy
	// between a caller and the server cuts a response that is silent for about
	// thirty seconds, and the SDK does not keep one alive
	// (docs/decisions/mcp-library.md).
	KeepAlive time.Duration
	// AnyHost turns off the SDK's protection against DNS rebinding, which
	// answers 403 to a request that arrives on a loopback address with a Host
	// that is not one. For a server reached through a front door that keeps
	// the caller's Host, behind a check of the caller of its own.
	AnyHost bool
}

// DefaultKeepAlive is the keep-alive interval an embedder should use over HTTP.
const DefaultKeepAlive = 10 * time.Second

// NewServer returns an SDK server that lists the registry's tools.
func NewServer(reg *tool.Registry, opts Options) *sdk.Server {
	s := sdk.NewServer(&sdk.Implementation{Name: opts.Name, Version: opts.Version}, &sdk.ServerOptions{
		// The list never changes (rule 1.3), and nothing else is served.
		Capabilities: &sdk.ServerCapabilities{Tools: &sdk.ToolCapabilities{}},
	})
	for _, def := range reg.Defs() {
		s.AddTool(sdkTool(def), handler(reg, def))
	}
	return s
}

// Handler returns the server's streamable HTTP handler. It opens no listener
// and checks no caller: the embedder mounts it, and has already decided who may
// call. It keeps no session, as the protocol's current revision has none.
func Handler(reg *tool.Registry, opts Options) http.Handler {
	s := NewServer(reg, opts)
	h := sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return s }, &sdk.StreamableHTTPOptions{Stateless: true, DisableLocalhostProtection: opts.AnyHost})
	if opts.KeepAlive <= 0 {
		return h
	}
	return keepAlive(h, opts.KeepAlive, realTicker)
}

func sdkTool(def tool.Def) *sdk.Tool {
	t := &sdk.Tool{
		Name:        def.Name,
		Description: def.Description,
		InputSchema: def.Input,
		// published open, held closed (rule 5.2a): the registry checks every
		// result against def.Output as it is
		OutputSchema: tool.Open(def.Output),
		Annotations: &sdk.ToolAnnotations{
			ReadOnlyHint:   def.Hints.ReadOnly,
			IdempotentHint: def.Hints.Idempotent,
		},
	}
	// A tool with a text form lists no result schema: the protocol would then
	// require a structured part, and a client that prefers one hides the text
	// sent beside it (docs/workspace-1.md §3.4). Its definition as data
	// carries the schema, and a caller in process gets the structured result.
	if def.Text != nil {
		t.OutputSchema = nil
	}
	// The SDK leaves these two out when nil, and a client then assumes the
	// worst; say them always.
	destructive, openWorld := def.Hints.Destructive, def.Hints.OpenWorld
	t.Annotations.DestructiveHint = &destructive
	t.Annotations.OpenWorldHint = &openWorld
	return t
}

func handler(reg *tool.Registry, def tool.Def) sdk.ToolHandler {
	return func(ctx context.Context, req *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		call, ref := tool.NewCall(def.Name, req.Params.Meta)
		if ref != nil {
			return refusalResult(ref), nil
		}
		// what the caller supplied with the call ends with it
		defer call.Release()
		call.Progress = progress(ctx, req)
		out, ref := reg.Call(tool.WithCall(ctx, call), def.Name, req.Params.Arguments)
		if ref != nil {
			return refusalResult(ref), nil
		}
		res := &sdk.CallToolResult{}
		if call.Repeated() {
			// the answer to a call whose id was seen before (§3.7)
			res.Meta = sdk.Meta{tool.MetaRepeated: true}
		}
		if def.Text != nil {
			var result map[string]any
			if err := json.Unmarshal(out, &result); err == nil && def.Text.Applies(result) {
				// text alone: a header of the result's facts, the separator,
				// then the text as it is
				res.Content = []sdk.Content{&sdk.TextContent{Text: def.Text.Render(result)}}
				return res, nil
			}
		}
		// The text beside a structured result is the same JSON, once: a client
		// that reads only text gets the same data.
		res.Content, res.StructuredContent = []sdk.Content{&sdk.TextContent{Text: string(out)}}, out
		return res, nil
	}
}

// progress is how a call's handler tells its caller it is still at work: the
// protocol's progress notification, on the call's own response. Nil when the
// caller asked for none by sending no progress token. The count goes up by
// one with each; nothing here knows a total.
func progress(ctx context.Context, req *sdk.CallToolRequest) func(string) {
	token := req.Params.GetProgressToken()
	if token == nil || req.Session == nil {
		return nil
	}
	var mu sync.Mutex
	n := 0.0
	return func(message string) {
		mu.Lock()
		n++
		at := n
		mu.Unlock()
		// a caller that has gone is the call's context's to say, not this
		_ = req.Session.NotifyProgress(ctx, &sdk.ProgressNotificationParams{ProgressToken: token, Message: message, Progress: at})
	}
}

// refusalResult carries a refusal as a tool result marked as an error. The text
// is the whole refusal, because the text is what a model is handed; the
// structured part holds the same fields for a client layer.
func refusalResult(ref *tool.Refusal) *sdk.CallToolResult {
	structured, err := json.Marshal(ref)
	if err != nil {
		// Details that do not marshal are dropped, never the refusal.
		plain := *ref
		plain.Details = nil
		structured, _ = json.Marshal(&plain)
	}
	return &sdk.CallToolResult{
		IsError:           true,
		Content:           []sdk.Content{&sdk.TextContent{Text: ref.Text()}},
		StructuredContent: json.RawMessage(structured),
	}
}
