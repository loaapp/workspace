package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestACallIsNeverNilAndCarriesWhatTheCallerSent(t *testing.T) {
	none := CallOf(context.Background())
	if none == nil || none.ID != "" || none.Repeated() {
		t.Fatalf("a handler called with no call got %+v", none)
	}
	none.Tell("nobody asked") // no progress was asked for: nothing to send, and no panic

	c, ref := NewCall("shell", map[string]any{MetaCall: "abc", "other/key": 1})
	if ref != nil || c.ID != "abc" || c.Meta["other/key"] != 1 {
		t.Fatalf("%+v %+v", c, ref)
	}
	var said []string
	c.Progress = func(m string) { said = append(said, m) }
	c.Tell("one")
	c.Repeat()
	got := CallOf(WithCall(context.Background(), c))
	if got != c || !got.Repeated() || len(said) != 1 {
		t.Errorf("%+v %v", got, said)
	}

	if c, ref := NewCall("shell", nil); ref != nil || c.ID != "" {
		t.Errorf("no _meta: %+v %+v", c, ref)
	}
	for _, bad := range []any{7, "", string(make([]byte, MaxCallID+1))} {
		_, ref := NewCall("shell", map[string]any{MetaCall: bad})
		if ref == nil || ref.Check() != nil || ref.Code != "req.invalid.params" {
			t.Errorf("an id of %T: %+v", bad, ref)
		}
	}
}

// credentialMeta is a `_meta` that carries a caller's git credential beside
// the id of a call (docs/workspace-1.md §3.7).
func credentialMeta(token string) map[string]any {
	return map[string]any{
		MetaCall: "call-1",
		MetaCredential: map[string]any{
			"remote":     "https://example.invalid/app.git",
			"token":      token,
			"operations": []any{"git_fetch", "git_push"},
			"expires_at": "2026-12-15T10:00:00Z",
		},
	}
}

// Nothing that logs, hashes, records or repeats a call's `_meta` may see a
// credential: the door takes it out of Meta and keeps it where only the
// handler that is allowed to use it can ask.
func TestNewCallKeepsTheCredentialOutOfMeta(t *testing.T) {
	const token = "made-up-token-for-the-door-0451"
	meta := credentialMeta(token)
	c, ref := NewCall("git_fetch", meta)
	if ref != nil {
		t.Fatalf("a well-formed credential was refused: %+v", ref)
	}
	if _, in := c.Meta[MetaCredential]; in {
		t.Errorf("the call's Meta still holds the credential: %v", c.Meta)
	}
	if _, in := meta[MetaCredential]; in {
		t.Errorf("the map the transport handed over still holds the credential: %v", meta)
	}
	if c.ID != "call-1" || c.Meta[MetaCall] != "call-1" {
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
		if strings.Contains(text, token) {
			t.Errorf("%s holds the token", what)
		}
	}
	got, ok := c.CallerCredential()
	if !ok || got.Token != token || got.Remote != "https://example.invalid/app.git" || len(got.Operations) != 2 || got.ExpiresAt.Year() != 2026 {
		t.Fatalf("the handler cannot read what was supplied: %+v %v", got, ok)
	}
	for _, text := range []string{fmt.Sprintf("%v", got), fmt.Sprintf("%+v", got), fmt.Sprintf("%#v", got)} {
		if strings.Contains(text, token) {
			t.Errorf("the credential prints its token: %s", text)
		}
	}
	if raw, _ := json.Marshal(got); strings.Contains(string(raw), token) {
		t.Errorf("the credential marshals its token: %s", raw)
	}
	if _, has := (&Call{}).CallerCredential(); has {
		t.Error("a call that was given none says it has one")
	}
}

// What the caller supplied is the call's, and ends with it.
func TestACredentialIsDroppedWhenTheCallEnds(t *testing.T) {
	c, ref := NewCall("git_fetch", credentialMeta("made-up-token-for-the-end-0451"))
	if ref != nil {
		t.Fatal(ref)
	}
	if _, ok := c.CallerCredential(); !ok {
		t.Fatal("the credential is not there while the call runs")
	}
	c.Release()
	if got, ok := c.CallerCredential(); ok || got.Token != "" {
		t.Errorf("the credential outlived the call: %+v", got)
	}
}

// A credential that is not well formed is refused at the door, saying which
// part, and never repeating what it held.
func TestAMalformedCredentialIsRefusedAtTheDoorWithoutRepeatingIt(t *testing.T) {
	const token = "made-up-token-for-the-refusal-0451"
	ok := func() map[string]any { return credentialMeta(token)[MetaCredential].(map[string]any) }
	for name, cred := range map[string]any{
		"a string":                     token,
		"a list":                       []any{token},
		"a number":                     7,
		"no token":                     without(ok(), "token"),
		"an empty token":               with(ok(), "token", ""),
		"a token that is not":          with(ok(), "token", 7),
		"a multi-line token":           with(ok(), "token", token+"\nusername=other"),
		"no remote":                    without(ok(), "remote"),
		"a remote that is not":         with(ok(), "remote", 3),
		"no operations":                without(ok(), "operations"),
		"operations a string":          with(ok(), "operations", token),
		"an operation unknown":         with(ok(), "operations", []any{"git_fetch", "shell"}),
		"no operations given":          with(ok(), "operations", []any{}),
		"no expiry":                    without(ok(), "expires_at"),
		"an expiry that is not a time": with(ok(), "expires_at", token),
		"an extra field":               with(ok(), "refresh_token", token),
	} {
		_, ref := NewCall("git_fetch", map[string]any{MetaCredential: cred})
		if ref == nil {
			t.Errorf("%s: not refused", name)
			continue
		}
		if ref.Code != "req.invalid.params" || ref.Check() != nil {
			t.Errorf("%s: %+v", name, ref)
		}
		if f, _ := ref.Details["field"].(string); !strings.HasPrefix(f, "_meta."+MetaCredential) {
			t.Errorf("%s: the field is %q", name, f)
		}
		if strings.Contains(ref.Text(), token) {
			t.Errorf("%s: the refusal repeats the value:\n%s", name, ref.Text())
		}
	}
}

func with(m map[string]any, k string, v any) map[string]any {
	m[k] = v
	return m
}

func without(m map[string]any, k string) map[string]any {
	delete(m, k)
	return m
}

// A tool that cannot use a credential refuses one, before anything of its
// own is read, and the registry says so for every tool alike.
func TestARegistryRefusesACredentialOnAToolThatCannotUseIt(t *testing.T) {
	const token = "made-up-token-for-the-registry-0451"
	reg := NewRegistry()
	def := Def{Name: "plain", Description: "Does nothing.", Input: map[string]any{"type": "object"}, Output: map[string]any{"type": "object"}}
	ran := false
	if err := reg.Add(Tool{Def: def, Handler: func(context.Context, json.RawMessage) (any, error) { ran = true; return map[string]any{}, nil }}); err != nil {
		t.Fatal(err)
	}
	takes := def
	takes.Name, takes.TakesCredential = "takes", true
	if err := reg.Add(Tool{Def: takes, Handler: func(ctx context.Context, _ json.RawMessage) (any, error) {
		_, has := CallOf(ctx).CallerCredential()
		return map[string]any{"has": has}, nil
	}}); err != nil {
		t.Fatal(err)
	}
	call, ref := NewCall("plain", credentialMeta(token))
	if ref != nil {
		t.Fatal(ref)
	}
	_, ref = reg.Call(WithCall(context.Background(), call), "plain", json.RawMessage(`{}`))
	if ref == nil || ran {
		t.Fatalf("a credential reached a tool that cannot use it: ran=%v ref=%+v", ran, ref)
	}
	if f, _ := ref.Details["field"].(string); ref.Code != "req.invalid.params" || f != "_meta."+MetaCredential || ref.Check() != nil || strings.Contains(ref.Text(), token) {
		t.Errorf("the refusal: %+v\n%s", ref, ref.Text())
	}
	call, _ = NewCall("takes", credentialMeta(token))
	out, ref := reg.Call(WithCall(context.Background(), call), "takes", json.RawMessage(`{}`))
	if ref != nil || !strings.Contains(string(out), `"has":true`) {
		t.Errorf("a tool that takes one did not get it: %s %+v", out, ref)
	}
}

// A token with any space or control character of Unicode's in it is refused,
// not trimmed: what git would be given is what the caller sent.
func TestATokenWithWhitespaceIsRefusedNotTrimmed(t *testing.T) {
	for name, token := range map[string]string{
		"a leading space": " tok-0451", "a trailing space": "tok-0451 ", "a no-break space": "tok-0451 ", "an em space": " tok-0451",
		"a line separator": "tok -0451", "a newline": "tok-0451\n", "a next-line": "\u0085tok-0451", "an ideographic space": "tok　-0451",
	} {
		_, ref := NewCall("git_fetch", credentialMeta(token))
		if ref == nil || ref.Code != "req.invalid.params" || strings.Contains(ref.Text(), "0451") {
			t.Errorf("%s: %+v", name, ref)
		}
	}
	if _, ref := NewCall("git_fetch", credentialMeta("tok-0451")); ref != nil {
		t.Errorf("a plain token was refused: %+v", ref)
	}
}
