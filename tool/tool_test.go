package tool_test

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/loaapp/workspace/tool"
)

func def(name string) tool.Def {
	return tool.Def{
		Name:        name,
		Description: "Doubles a number.",
		Input:       map[string]any{"type": "object", "properties": map[string]any{"n": map[string]any{"type": "integer"}}, "required": []any{"n"}, "additionalProperties": false},
		Output:      map[string]any{"type": "object", "properties": map[string]any{"twice": map[string]any{"type": "integer"}}, "required": []any{"twice"}},
		Hints:       tool.Hints{ReadOnly: true, Idempotent: true},
	}
}

func registry(t *testing.T, h tool.Handler) *tool.Registry {
	t.Helper()
	reg := tool.NewRegistry()
	if err := reg.Add(tool.Tool{Def: def("double"), Handler: h}); err != nil {
		t.Fatal(err)
	}
	return reg
}

func double(_ context.Context, args json.RawMessage) (any, error) {
	var a struct{ N int }
	if err := json.Unmarshal(args, &a); err != nil {
		return nil, err
	}
	return map[string]any{"twice": 2 * a.N}, nil
}

func TestACallReturnsTheDeclaredResult(t *testing.T) {
	out, ref := registry(t, double).Call(context.Background(), "double", json.RawMessage(`{"n":21}`))
	if ref != nil {
		t.Fatalf("refused: %v", ref)
	}
	if string(out) != `{"twice":42}` {
		t.Errorf("out = %s", out)
	}
}

func TestInputThatDoesNotFitIsRefusedBeforeTheHandler(t *testing.T) {
	called := false
	reg := registry(t, func(context.Context, json.RawMessage) (any, error) { called = true; return nil, nil })
	for _, args := range []string{`{}`, `{"n":"three"}`, `{"n":1,"extra":true}`, `not json`, ``} {
		_, ref := reg.Call(context.Background(), "double", json.RawMessage(args))
		if ref == nil || ref.Code != "req.invalid.params" {
			t.Errorf("args %q: want req.invalid.params, got %v", args, ref)
		} else if err := ref.Check(); err != nil {
			t.Errorf("args %q: the refusal is not whole: %v", args, err)
		}
	}
	if called {
		t.Error("the handler ran on input that does not fit")
	}
}

func TestAResultOffItsSchemaNeverLeaves(t *testing.T) {
	reg := registry(t, func(context.Context, json.RawMessage) (any, error) {
		return map[string]any{"twice": "forty-two"}, nil
	})
	out, ref := reg.Call(context.Background(), "double", json.RawMessage(`{"n":21}`))
	if out != nil || ref == nil || ref.Code != "internal" {
		t.Fatalf("want an internal refusal and no result, got %s, %v", out, ref)
	}
}

func TestAHandlersOwnFailureSaysNothingOfItsCause(t *testing.T) {
	reg := registry(t, func(context.Context, json.RawMessage) (any, error) {
		return nil, errors.New("dial tcp 10.0.0.7:5432: password=hunter2 rejected")
	})
	_, ref := reg.Call(context.Background(), "double", json.RawMessage(`{"n":1}`))
	if ref == nil || ref.Code != "internal" || ref.Retry != tool.RetryYes {
		t.Fatalf("got %v", ref)
	}
	if strings.Contains(ref.Text(), "hunter2") || strings.Contains(ref.Text(), "10.0.0.7") {
		t.Errorf("the refusal carries the cause: %s", ref.Text())
	}
}

func TestARefusalFromAHandlerPassesWholeAndAHalfOneDoesNot(t *testing.T) {
	whole := &tool.Refusal{Code: "conflict.version", Reason: "a changed", Now: "version 9f2c", Next: "read a", Retry: tool.RetryNo, Details: map[string]any{"path": "a"}}
	_, ref := registry(t, func(context.Context, json.RawMessage) (any, error) { return nil, whole }).
		Call(context.Background(), "double", json.RawMessage(`{"n":1}`))
	if ref != whole {
		t.Errorf("a whole refusal was changed: %v", ref)
	}
	half := &tool.Refusal{Code: "conflict.version", Reason: "a changed", Retry: tool.RetryNo}
	_, ref = registry(t, func(context.Context, json.RawMessage) (any, error) { return nil, half }).
		Call(context.Background(), "double", json.RawMessage(`{"n":1}`))
	if ref == nil || ref.Code != "internal" {
		t.Errorf("a refusal with no next step left as %v", ref)
	}
}

func TestAnUnknownToolIsRefusedNamingTheTools(t *testing.T) {
	_, ref := registry(t, double).Call(context.Background(), "triple", nil)
	if ref == nil || ref.Code != "not_found.tool" || !strings.Contains(ref.Now, "double") {
		t.Fatalf("got %v", ref)
	}
}

func TestAddRefusesABadDefinition(t *testing.T) {
	cases := map[string]func(*tool.Tool){
		"a bad name":       func(t *tool.Tool) { t.Def.Name = "Read-File" },
		"no description":   func(t *tool.Tool) { t.Def.Description = " " },
		"no input schema":  func(t *tool.Tool) { t.Def.Input = nil },
		"no result schema": func(t *tool.Tool) { t.Def.Output = nil },
		"no handler":       func(t *tool.Tool) { t.Handler = nil },
	}
	for name, breakIt := range cases {
		tl := tool.Tool{Def: def("double"), Handler: double}
		breakIt(&tl)
		if err := tool.NewRegistry().Add(tl); err == nil {
			t.Errorf("%s: Add accepted it", name)
		}
	}
	reg := registry(t, double)
	if err := reg.Add(tool.Tool{Def: def("double"), Handler: double}); err == nil {
		t.Error("a name already taken was accepted")
	}
}

func TestDefsAreSortedByName(t *testing.T) {
	reg := tool.NewRegistry()
	for _, n := range []string{"write", "read", "shell"} {
		if err := reg.Add(tool.Tool{Def: def(n), Handler: double}); err != nil {
			t.Fatal(err)
		}
	}
	var names []string
	for _, d := range reg.Defs() {
		names = append(names, d.Name)
	}
	if got := strings.Join(names, ","); got != "read,shell,write" {
		t.Errorf("order = %s", got)
	}
}

func TestARefusalsTextReadsBack(t *testing.T) {
	ref := &tool.Refusal{Code: "conflict.version", Reason: "src/app.go changed since you read it", Now: "version 9f2c41d07a3b", Next: "read src/app.go, then write with that version", Retry: tool.RetryAfter(5)}
	want := "refused: conflict.version\nreason: src/app.go changed since you read it\nnow: version 9f2c41d07a3b\nnext: read src/app.go, then write with that version\nretry: after 5"
	if ref.Text() != want {
		t.Fatalf("text:\n%s", ref.Text())
	}
	back, err := tool.ParseRefusalText(ref.Text())
	if err != nil || back.Text() != ref.Text() {
		t.Fatalf("read back %v, %v", back, err)
	}
	if _, err := tool.ParseRefusalText("Error: something went wrong"); err == nil {
		t.Error("prose was read as a refusal")
	}
}

func TestCheckSaysWhatARefusalLacks(t *testing.T) {
	good := tool.Refusal{Code: "not_found.file", Reason: "r", Now: "n", Next: "x", Retry: tool.RetryNo}
	if err := good.Check(); err != nil {
		t.Fatal(err)
	}
	for name, breakIt := range map[string]func(*tool.Refusal){
		"code":      func(r *tool.Refusal) { r.Code = "Not Found" },
		"reason":    func(r *tool.Refusal) { r.Reason = "" },
		"now":       func(r *tool.Refusal) { r.Now = "" },
		"next":      func(r *tool.Refusal) { r.Next = " " },
		"retry":     func(r *tool.Refusal) { r.Retry = "maybe" },
		"two lines": func(r *tool.Refusal) { r.Reason = "one\ntwo" },
	} {
		r := good
		breakIt(&r)
		if r.Check() == nil {
			t.Errorf("%s: Check passed a broken refusal", name)
		}
	}
}

// A result written in the text form reads back as the same facts and the
// same text: numbers and booleans as they are, a string plainly when it
// could not be misread and quoted when it could, and the text untouched
// whatever it holds, a line of dashes included.
func TestATextFormWritesAndReadsBack(t *testing.T) {
	form := &tool.TextForm{Header: []string{"path", "version", "lines", "total_lines", "cut", "next_offset"}, Body: "content"}
	result := map[string]any{"path": "src/app.go", "version": "9f2c41d07a3b", "lines": "1-2", "total_lines": float64(5400), "cut": true, "next_offset": float64(3),
		"content": "1: package app\n2: ---\n"}
	text := form.Render(result)
	if want := "path: src/app.go\nversion: 9f2c41d07a3b\nlines: 1-2\ntotal_lines: 5400\ncut: true\nnext_offset: 3\n---\n1: package app\n2: ---\n"; text != want {
		t.Fatalf("rendered:\n%s\nwant:\n%s", text, want)
	}
	back, err := form.ParseText(text)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(back, result) {
		t.Fatalf("read back %#v, want %#v", back, result)
	}

	// what could be misread is quoted, and reads back as the string it was
	for _, s := range []string{"", "123456789012", "true", "a: b", " padded", "two\nlines", "---", "naïve", "null"} {
		r := map[string]any{"path": s, "content": ""}
		got, err := form.ParseText(form.Render(r))
		if err != nil {
			t.Fatalf("%q: %v", s, err)
		}
		if got["path"] != s {
			t.Errorf("%q read back as %#v", s, got["path"])
		}
	}

	// a fact the result does not carry is left out, and the order is held
	short := form.Render(map[string]any{"cut": false, "path": "a", "content": "x"})
	if short != "path: a\ncut: false\n---\nx" {
		t.Errorf("rendered %q", short)
	}
	for name, bad := range map[string]string{
		"no separator":        "path: a\n1: text\n",
		"a fact out of order": "version: abc\npath: a\n---\n",
		"a fact not declared": "path: a\nowner: me\n---\n",
		"a line with no name": "path\n---\n",
	} {
		if _, err := form.ParseText(bad); err == nil {
			t.Errorf("%s: read without complaint", name)
		}
	}
}

// A form with a condition applies only to the results that meet it.
func TestATextFormMayApplyToOneMode(t *testing.T) {
	form := &tool.TextForm{Header: []string{"total_matches"}, Body: "matches", When: map[string]string{"mode": "content"}}
	if !form.Applies(map[string]any{"mode": "content"}) || form.Applies(map[string]any{"mode": "files"}) || form.Applies(map[string]any{}) {
		t.Error("the form's condition is not kept")
	}
	var none *tool.TextForm
	if none.Applies(map[string]any{}) {
		t.Error("a tool with no text form has one")
	}
}

// A call with no arguments, however a caller writes that, is a call with an
// empty object.
func TestNoArgumentsAreAnEmptyObject(t *testing.T) {
	reg := tool.NewRegistry()
	d := def("ping")
	d.Input = map[string]any{"type": "object", "additionalProperties": false}
	if err := reg.Add(tool.Tool{Def: d, Handler: func(context.Context, json.RawMessage) (any, error) { return map[string]any{"twice": 2}, nil }}); err != nil {
		t.Fatal(err)
	}
	for _, args := range []string{"", "null", "{}"} {
		if _, ref := reg.Call(context.Background(), "ping", json.RawMessage(args)); ref != nil {
			t.Errorf("%q: refused: %v", args, ref)
		}
	}
}
