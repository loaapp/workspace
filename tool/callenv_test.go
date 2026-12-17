package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// Environment values a caller supplies with one call (docs/workspace-1.md
// §3.7, §6.4): in the call's `_meta`, for the tools that take them, taken out
// of it at the door so that nothing that logs or records a call can see them.

const madeUpValue = "made-up-value-of-a-variable-0451"

func envMeta(value string) map[string]any {
	return map[string]any{
		MetaCall: "call-1",
		MetaEnv:  map[string]any{"API_TOKEN": value, "REGION": "somewhere"},
	}
}

func TestNewCallKeepsTheEnvOutOfMeta(t *testing.T) {
	meta := envMeta(madeUpValue)
	c, ref := NewCall("shell", meta)
	if ref != nil {
		t.Fatalf("a well-formed env was refused: %+v", ref)
	}
	if _, in := c.Meta[MetaEnv]; in {
		t.Errorf("the call's Meta still holds the env: %v", c.Meta)
	}
	if _, in := meta[MetaEnv]; in {
		t.Errorf("the map the transport handed over still holds the env: %v", meta)
	}
	if c.ID != "call-1" {
		t.Errorf("the call's id was lost with it: %+v", c)
	}
	raw, err := json.Marshal(c.Meta)
	if err != nil {
		t.Fatal(err)
	}
	for what, text := range map[string]string{
		"its Meta as JSON": string(raw),
		"%v of the call":   fmt.Sprintf("%v", c),
		"%+v of the call":  fmt.Sprintf("%+v", c),
		"%#v of the call":  fmt.Sprintf("%#v", c),
		"%v of Meta":       fmt.Sprintf("%v", c.Meta),
	} {
		if strings.Contains(text, madeUpValue) {
			t.Errorf("%s holds the value", what)
		}
	}
	got, ok := c.CallEnv()
	if !ok || got["API_TOKEN"] != madeUpValue || got["REGION"] != "somewhere" {
		t.Fatalf("the handler cannot read what was supplied: %v %v", got, ok)
	}
	// what the handler holds is a copy: changing it changes nothing of the call's
	got["API_TOKEN"] = "changed"
	if again, _ := c.CallEnv(); again["API_TOKEN"] != madeUpValue {
		t.Error("the call's env was changed through the copy")
	}
	if _, has := (&Call{}).CallEnv(); has {
		t.Error("a call that was given none says it has some")
	}
}

func TestACallEnvIsDroppedWhenTheCallEnds(t *testing.T) {
	c, ref := NewCall("shell", envMeta(madeUpValue))
	if ref != nil {
		t.Fatal(ref)
	}
	if _, ok := c.CallEnv(); !ok {
		t.Fatal("the env is not there while the call runs")
	}
	c.Release()
	if got, ok := c.CallEnv(); ok || len(got) != 0 {
		t.Errorf("the env outlived the call: %v", got)
	}
}

// An env that is not an object of strings is refused at the door, naming the
// key, and never repeating what it held.
func TestAMalformedEnvIsRefusedAtTheDoorWithoutRepeatingIt(t *testing.T) {
	for name, env := range map[string]any{
		"a string":          madeUpValue,
		"a list":            []any{madeUpValue},
		"a number":          7,
		"a value not text":  map[string]any{"API_TOKEN": 7, "OTHER": madeUpValue},
		"a value an object": map[string]any{"API_TOKEN": map[string]any{"v": madeUpValue}},
		"a value null":      map[string]any{"API_TOKEN": nil, "OTHER": madeUpValue},
	} {
		_, ref := NewCall("shell", map[string]any{MetaEnv: env})
		if ref == nil {
			t.Errorf("%s: not refused", name)
			continue
		}
		if ref.Code != "req.invalid.params" || ref.Check() != nil {
			t.Errorf("%s: %+v", name, ref)
		}
		if f, _ := ref.Details["field"].(string); f != EnvField {
			t.Errorf("%s: the field is %q", name, f)
		}
		if strings.Contains(ref.Text(), madeUpValue) {
			t.Errorf("%s: the refusal repeats the value:\n%s", name, ref.Text())
		}
	}
}

// A tool that takes no env refuses one before anything of its own is read,
// and the registry says so for every tool alike.
func TestARegistryRefusesAnEnvOnAToolThatCannotTakeIt(t *testing.T) {
	reg := NewRegistry()
	def := Def{Name: "plain", Description: "Does nothing.", Input: map[string]any{"type": "object"}, Output: map[string]any{"type": "object"}}
	ran := false
	if err := reg.Add(Tool{Def: def, Handler: func(context.Context, json.RawMessage) (any, error) { ran = true; return map[string]any{}, nil }}); err != nil {
		t.Fatal(err)
	}
	takes := def
	takes.Name, takes.TakesEnv = "takes", true
	if err := reg.Add(Tool{Def: takes, Handler: func(ctx context.Context, _ json.RawMessage) (any, error) {
		_, has := CallOf(ctx).CallEnv()
		return map[string]any{"has": has}, nil
	}}); err != nil {
		t.Fatal(err)
	}
	call, ref := NewCall("plain", envMeta(madeUpValue))
	if ref != nil {
		t.Fatal(ref)
	}
	_, ref = reg.Call(WithCall(context.Background(), call), "plain", json.RawMessage(`{}`))
	if ref == nil || ran {
		t.Fatalf("an env reached a tool that cannot take it: ran=%v ref=%+v", ran, ref)
	}
	if f, _ := ref.Details["field"].(string); ref.Code != "req.invalid.params" || f != EnvField || ref.Check() != nil || strings.Contains(ref.Text(), madeUpValue) {
		t.Errorf("the refusal: %+v\n%s", ref, ref.Text())
	}
	call, _ = NewCall("takes", envMeta(madeUpValue))
	out, ref := reg.Call(WithCall(context.Background(), call), "takes", json.RawMessage(`{}`))
	if ref != nil || !strings.Contains(string(out), `"has":true`) {
		t.Errorf("a tool that takes one did not get it: %s %+v", out, ref)
	}
}
