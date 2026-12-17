package mcp

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/loaapp/workspace/tool"
)

// reporting is a registry of one tool, `report`, whose result is closed to
// the fields given and is what answer returns.
func reporting(t *testing.T, fields map[string]any, answer map[string]any) *tool.Registry {
	t.Helper()
	reg := tool.NewRegistry()
	err := reg.Add(tool.Tool{
		Def: tool.Def{
			Name: "report", Description: "Reports.",
			Input:  map[string]any{"type": "object", "properties": map[string]any{}, "additionalProperties": false},
			Output: map[string]any{"type": "object", "additionalProperties": false, "required": []any{"path", "size"}, "properties": fields},
			Hints:  tool.Hints{ReadOnly: true},
		},
		Handler: func(context.Context, json.RawMessage) (any, error) { return answer, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	return reg
}

// A client keeps the list it fetched and checks each result against the
// schema it holds. The schema is published open (rule 5.2a), so a client
// holding an older list takes a result that gained a field; it still refuses
// one that lost a required field or changed a field's kind. The server holds
// its own results to the closed schema, as before.
func TestAnOlderListTakesAResultThatGainedAField(t *testing.T) {
	ctx := context.Background()
	str, integer := map[string]any{"type": "string"}, map[string]any{"type": "integer"}
	inner := func(props map[string]any) map[string]any {
		return map[string]any{"type": "object", "additionalProperties": false, "required": []any{"name"}, "properties": props}
	}
	older := map[string]any{"path": str, "size": integer, "owner": inner(map[string]any{"name": str})}
	newer := map[string]any{"path": str, "size": integer, "mode": str, "owner": inner(map[string]any{"name": str, "id": integer})}

	// the list a client fetched before the upgrade
	list, err := connect(t, reporting(t, older, nil), nil).ListTools(ctx, nil)
	if err != nil || len(list.Tools) != 1 {
		t.Fatalf("%v %+v", err, list)
	}
	raw, err := json.Marshal(list.Tools[0].OutputSchema)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) == "null" || json.Valid(raw) && containsClosing(raw) {
		t.Fatalf("the published schema is closed, or is none: %s", raw)
	}
	var schema jsonschema.Schema
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatal(err)
	}
	held, err := schema.Resolve(nil)
	if err != nil {
		t.Fatal(err)
	}
	if list.Tools[0].InputSchema.(map[string]any)["additionalProperties"] != false {
		t.Errorf("the arguments' schema was opened: %v", list.Tools[0].InputSchema)
	}

	// the server after it: its result has a field more, at the top and inside
	gained := map[string]any{"path": "a.go", "size": 3, "mode": "0644", "owner": map[string]any{"name": "ada", "id": 7}}
	res, err := connect(t, reporting(t, newer, gained), nil).CallTool(ctx, &sdk.CallToolParams{Name: "report"})
	if err != nil || res.IsError {
		t.Fatalf("%v %+v", err, res)
	}
	if err := held.Validate(told(t, res)); err != nil {
		t.Errorf("a client holding the older list refuses a result that gained fields: %v", err)
	}

	// what the older schema still refuses: these are the changes rule 5.4 forbids
	for what, result := range map[string]map[string]any{
		"a required field gone":        {"path": "a.go", "owner": map[string]any{"name": "ada"}},
		"a field of another kind":      {"path": "a.go", "size": "three", "owner": map[string]any{"name": "ada"}},
		"a required field gone inside": {"path": "a.go", "size": 3, "owner": map[string]any{"id": 7}},
	} {
		if err := held.Validate(result); err == nil {
			t.Errorf("%s: the older schema takes %v", what, result)
		}
	}

	// and the server itself answers no field its own schema does not name
	undeclared := map[string]any{"path": "a.go", "size": 3, "colour": "red", "owner": map[string]any{"name": "ada"}}
	res, err = connect(t, reporting(t, older, undeclared), nil).CallTool(ctx, &sdk.CallToolParams{Name: "report"})
	if err != nil {
		t.Fatal(err)
	}
	if !res.IsError {
		t.Errorf("a result with a field the schema does not name was served: %+v", res.StructuredContent)
	}
}

func containsClosing(raw []byte) bool {
	var walk func(v any) bool
	walk = func(v any) bool {
		switch x := v.(type) {
		case map[string]any:
			if _, ok := x["additionalProperties"]; ok {
				return true
			}
			for _, c := range x {
				if walk(c) {
					return true
				}
			}
		case []any:
			for _, c := range x {
				if walk(c) {
					return true
				}
			}
		}
		return false
	}
	var v any
	_ = json.Unmarshal(raw, &v)
	return walk(v)
}
