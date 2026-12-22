// Package tool is the layer between the engine's typed operations and a
// transport: tool definitions as data, the handlers behind them, and the checks
// every call passes whatever carries it (the input fits its schema, the result
// fits its schema, a refusal has its parts). The MCP binding and a caller in
// process both go through a Registry, so both meet the same refusals.
//
// This is the layer's first shape, enough for the stand-in server and the
// conformance checker (docs/workspace-1.md §3).
package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"
)

// Hints say how a tool behaves. They are true, because a front door grants
// permission by them (the MCP standard rule 1.5).
type Hints struct {
	ReadOnly    bool `json:"read_only"`
	Destructive bool `json:"destructive"`
	Idempotent  bool `json:"idempotent"`
	OpenWorld   bool `json:"open_world"`
}

// Def is one tool's definition, as data.
type Def struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Input       map[string]any `json:"input_schema"`
	Output      map[string]any `json:"output_schema"`
	Hints       Hints          `json:"hints"`
	// Text is set for a tool whose result is long text and is carried over a
	// transport as text alone (docs/workspace-1.md §3.4). The result is
	// structured and declared like every other; Text says how a transport
	// writes it. The list of such tools is closed, and the contract holds it.
	Text *TextForm `json:"text_form,omitempty"`
	// TakesCredential is set for a tool that may be called with a git
	// credential the caller supplies in the call's `_meta` (MetaCredential):
	// git_fetch, git_push and git_push_plan, which reads with the push's
	// credential. Every other tool refuses the key. It is the
	// contract's, not a published fact of the tool, and is not in its listing.
	TakesCredential bool `json:"-"`
	// TakesEnv is set for a tool that may be called with environment values
	// the caller supplies for the call alone (MetaEnv): shell. The registry
	// refuses the key on every other tool.
	TakesEnv bool `json:"-"`
}

// TextForm is how a transport writes a result as text: the fields of Header,
// in that order, one to a line as `name: value`, a line holding only `---`,
// then the field Body as it is. A header field the result does not carry is
// left out. When is the result's field and value for which the form applies
// (a tool with a mode); empty means always.
type TextForm struct {
	Header []string          `json:"header"`
	Body   string            `json:"body"`
	When   map[string]string `json:"when,omitempty"`
}

// Applies says the form is how this result is written.
func (f *TextForm) Applies(result map[string]any) bool {
	if f == nil {
		return false
	}
	for k, want := range f.When {
		if got, _ := result[k].(string); got != want {
			return false
		}
	}
	return true
}

// TextSeparator is the line between a text form's header and its body.
const TextSeparator = "---"

// Render writes result in the form: the header, the separator, the body.
func (f *TextForm) Render(result map[string]any) string {
	var b strings.Builder
	for _, name := range f.Header {
		v, ok := result[name]
		if !ok || v == nil {
			continue
		}
		b.WriteString(name + ": " + headerValue(v) + "\n")
	}
	b.WriteString(TextSeparator + "\n")
	body, _ := result[f.Body].(string)
	b.WriteString(body)
	return b.String()
}

// plain says a string is written in a header as it is: it is not empty,
// has no space at either end and no control character, does not look like
// two values or like the header's end, and could not be read as a number, a
// boolean, null or a quoted string.
func plain(s string) bool {
	if s == "" || s != strings.TrimSpace(s) || s == TextSeparator || strings.Contains(s, ": ") {
		return false
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	var v any
	return json.Unmarshal([]byte(s), &v) != nil
}

// headerValue writes one value of a header. A number and a boolean are
// written plainly; a string is written plainly when it could not be misread,
// and as a JSON string otherwise; anything else is its JSON on one line.
func headerValue(v any) string {
	if s, ok := v.(string); ok && plain(s) {
		return s
	}
	raw, _ := json.Marshal(v)
	return string(raw)
}

// ParseText reads a text form back into the header's fields and the body:
// the inverse of Render, for a caller that holds only the text (the
// conformance checker). A string that was written plainly reads back as a
// string, as does a version of digits alone only when it was quoted, which
// Render does.
func (f *TextForm) ParseText(text string) (map[string]any, error) {
	head, body, ok := strings.Cut(text, TextSeparator+"\n")
	if !ok || (head != "" && !strings.HasSuffix(head, "\n")) {
		return nil, fmt.Errorf("no line holding only %q between a header and the text", TextSeparator)
	}
	out := map[string]any{f.Body: body}
	at := 0
	for _, line := range strings.Split(strings.TrimSuffix(head, "\n"), "\n") {
		if head == "" {
			break
		}
		name, value, ok := strings.Cut(line, ": ")
		if !ok {
			return nil, fmt.Errorf("the header line %q is not `name: value`", line)
		}
		found := false
		for ; at < len(f.Header); at++ {
			if f.Header[at] == name {
				found = true
				at++
				break
			}
		}
		if !found {
			return nil, fmt.Errorf("the header names %q, which is not one of this tool's facts in their order (%s)", name, strings.Join(f.Header, ", "))
		}
		var v any
		if err := json.Unmarshal([]byte(value), &v); err != nil {
			v = value // written plainly
		}
		out[name] = v
	}
	return out, nil
}

// Handler performs a call whose arguments already fit the tool's input schema.
// It returns a value that marshals to the tool's declared result, or a
// *Refusal. Any other error is the tool's own failure and reaches the caller as
// an internal refusal that says nothing of the cause.
type Handler func(ctx context.Context, args json.RawMessage) (any, error)

// Tool is a definition and the handler behind it.
type Tool struct {
	Def     Def
	Handler Handler
}

// A tool's name: what the protocol allows, narrowed to what reads well.
var nameRE = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)

type entry struct {
	def     Def
	handler Handler
	input   *jsonschema.Resolved
	output  *jsonschema.Resolved
}

// Registry holds the tools of one server. It is filled when the server is
// constructed and not changed after: the list is fixed for the server's life.
type Registry struct {
	tools   map[string]*entry
	observe Observer
}

// Observer is told of every call: it is called when a call begins, with the
// tool's name, and the func it answers is called when the call ends, with
// the refusal or nil. It sees no argument and no result: what a call
// carried is not an observer's to keep. It is for a server's record.
type Observer func(ctx context.Context, name string) (done func(*Refusal))

// Observe sets the registry's observer. It is set while the server is put
// together, before any call.
func (r *Registry) Observe(o Observer) { r.observe = o }

// NewRegistry returns an empty registry.
func NewRegistry() *Registry {
	return &Registry{tools: map[string]*entry{}}
}

// Add registers a tool. It fails on a bad name, a name already taken, or a
// definition without both schemas and a description.
func (r *Registry) Add(t Tool) error {
	d := t.Def
	if !nameRE.MatchString(d.Name) {
		return fmt.Errorf("tool %q: a name is lower-case letters, digits and underscores, starting with a letter", d.Name)
	}
	if _, taken := r.tools[d.Name]; taken {
		return fmt.Errorf("tool %q: the name is taken", d.Name)
	}
	if strings.TrimSpace(d.Description) == "" {
		return fmt.Errorf("tool %q: no description", d.Name)
	}
	if t.Handler == nil {
		return fmt.Errorf("tool %q: no handler", d.Name)
	}
	in, err := resolve(d.Input)
	if err != nil {
		return fmt.Errorf("tool %q: input schema: %w", d.Name, err)
	}
	out, err := resolve(d.Output)
	if err != nil {
		return fmt.Errorf("tool %q: output schema: %w", d.Name, err)
	}
	r.tools[d.Name] = &entry{def: d, handler: t.Handler, input: in, output: out}
	return nil
}

// Defs returns every tool's definition, sorted by name.
func (r *Registry) Defs() []Def {
	defs := make([]Def, 0, len(r.tools))
	for _, e := range r.tools {
		defs = append(defs, e.def)
	}
	sort.Slice(defs, func(i, j int) bool { return defs[i].Name < defs[j].Name })
	return defs
}

// Call runs a tool. Exactly one of the result and the refusal is set. The
// result is the JSON of the tool's declared result.
func (r *Registry) Call(ctx context.Context, name string, args json.RawMessage) (json.RawMessage, *Refusal) {
	if r.observe == nil {
		return r.call(ctx, name, args)
	}
	done := r.observe(ctx, name)
	out, ref := r.call(ctx, name, args)
	if done != nil {
		done(ref)
	}
	return out, ref
}

func (r *Registry) call(ctx context.Context, name string, args json.RawMessage) (json.RawMessage, *Refusal) {
	e, ok := r.tools[name]
	if !ok {
		return nil, &Refusal{
			Code:   "not_found.tool",
			Reason: fmt.Sprintf("this server has no tool named %q", name),
			Now:    "the tools are: " + strings.Join(r.names(), ", "),
			Next:   "call one of the tools listed",
			Retry:  RetryNo,
		}
	}
	// a credential is for the tools that take one, and refused before
	// anything else of the call is read by every other
	if _, has := CallOf(ctx).CallerCredential(); has && !e.def.TakesCredential {
		return nil, &Refusal{
			Code:    "req.invalid.params",
			Reason:  fmt.Sprintf("%s takes no credential with its call: `%s` in `_meta` is read by %s alone", name, MetaCredential, strings.Join(append(CredentialOperations(), "git_push_plan"), ", ")),
			Now:     "nothing was done",
			Next:    fmt.Sprintf("call %s again without `%s` in its `_meta`", name, MetaCredential),
			Retry:   RetryNo,
			Details: map[string]any{"field": CredentialField},
		}
	}
	if _, has := CallOf(ctx).CallEnv(); has && !e.def.TakesEnv {
		return nil, &Refusal{
			Code:    "req.invalid.params",
			Reason:  fmt.Sprintf("%s takes no environment values with its call: `%s` in `_meta` is read by shell alone", name, MetaEnv),
			Now:     "nothing was done",
			Next:    fmt.Sprintf("call %s again without `%s` in its `_meta`", name, MetaEnv),
			Retry:   RetryNo,
			Details: map[string]any{"field": EnvField},
		}
	}
	// no arguments, however a caller writes that, are an empty object
	if len(args) == 0 || string(args) == "null" {
		args = json.RawMessage(`{}`)
	}
	var in any
	if err := json.Unmarshal(args, &in); err != nil {
		return nil, badInput(name, "the arguments are not JSON")
	}
	if err := e.input.Validate(in); err != nil {
		return nil, badArguments(name, e.def.Input, in, err)
	}
	out, err := e.handler(ctx, args)
	if err != nil {
		if ref, ok := AsRefusal(err); ok {
			if bad := ref.Check(); bad != nil {
				return nil, internal(name)
			}
			return nil, ref
		}
		return nil, internal(name)
	}
	raw, err := json.Marshal(out)
	if err != nil {
		return nil, internal(name)
	}
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		return nil, internal(name)
	}
	// A result that does not fit its declared schema is this server's defect
	// and never leaves (rule 5.2).
	if err := e.output.Validate(value); err != nil {
		return nil, internal(name)
	}
	return raw, nil
}

func (r *Registry) names() []string {
	names := make([]string, 0, len(r.tools))
	for n := range r.tools {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

func resolve(schema map[string]any) (*jsonschema.Resolved, error) {
	if schema == nil {
		return nil, fmt.Errorf("none declared")
	}
	raw, err := json.Marshal(schema)
	if err != nil {
		return nil, err
	}
	var s jsonschema.Schema
	if err := json.Unmarshal(raw, &s); err != nil {
		return nil, err
	}
	return s.Resolve(nil)
}

func badInput(name, why string) *Refusal {
	return &Refusal{
		Code:   "req.invalid.params",
		Reason: fmt.Sprintf("the arguments of %s do not fit its input schema: %s", name, why),
		Now:    "nothing was done",
		Next:   fmt.Sprintf("call %s again with arguments that fit its input schema", name),
		Retry:  RetryNo,
	}
}

// badArguments is badInput for arguments that are JSON and do not fit: it
// names each argument that is wrong, with the near name of a real one for an
// unknown argument, and its next lists the arguments the tool takes. What it
// cannot name it leaves to the validator's own words.
func badArguments(name string, schema map[string]any, in any, verr error) *Refusal {
	given, _ := in.(map[string]any)
	props, _ := schema["properties"].(map[string]any)
	required := map[string]bool{}
	var req []string
	switch list := schema["required"].(type) {
	case []string:
		req = list
	case []any:
		for _, n := range list {
			if s, ok := n.(string); ok {
				req = append(req, s)
			}
		}
	}
	for _, n := range req {
		required[n] = true
	}
	known := make([]string, 0, len(props))
	for n := range props {
		known = append(known, n)
	}
	sort.Strings(known)

	var parts []string
	given2 := make([]string, 0, len(given))
	for n := range given {
		given2 = append(given2, n)
	}
	sort.Strings(given2)
	for _, n := range given2 {
		p, ok := props[n].(map[string]any)
		if !ok {
			part := fmt.Sprintf("`%s` is not an argument of %s", n, name)
			if near := nearName(n, known, given); near != "" {
				part += fmt.Sprintf(", did you mean `%s`", near)
			}
			parts = append(parts, part)
			continue
		}
		if want, _ := p["type"].(string); want != "" && !isJSONType(given[n], want) {
			parts = append(parts, fmt.Sprintf("`%s` takes %s, not %s", n, withArticle(want), withArticle(jsonTypeOf(given[n]))))
		}
	}
	var missing []string
	for _, n := range known {
		if _, ok := given[n]; !ok && required[n] {
			missing = append(missing, "`"+n+"`")
		}
	}
	if len(missing) > 0 {
		parts = append(parts, "missing the required "+strings.Join(missing, ", "))
	}
	if len(parts) == 0 {
		parts = []string{verr.Error()}
	}
	ref := badInput(name, strings.Join(parts, "; "))
	if len(known) > 0 {
		var listed []string
		for _, n := range known {
			if required[n] {
				listed = append(listed, "`"+n+"` (required)")
			}
		}
		for _, n := range known {
			if !required[n] {
				listed = append(listed, "`"+n+"`")
			}
		}
		ref.Next = fmt.Sprintf("call %s again with its arguments: %s", name, strings.Join(listed, ", "))
	}
	return ref
}

// nearName is the real argument an unknown one most likely means: one whose
// name it contains or is contained in (file_path for path), or that is a small
// edit away. An argument already given is not offered.
func nearName(unknown string, known []string, given map[string]any) string {
	u := strings.ToLower(unknown)
	for _, k := range known {
		if _, ok := given[k]; ok {
			continue
		}
		l := strings.ToLower(k)
		if len(l) >= 3 && strings.Contains(u, l) || len(u) >= 3 && strings.Contains(l, u) {
			return k
		}
	}
	for _, k := range known {
		if _, ok := given[k]; !ok && editDistance(u, strings.ToLower(k)) <= 2 {
			return k
		}
	}
	return ""
}

func editDistance(a, b string) int {
	prev := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur := make([]int, len(b)+1)
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev = cur
	}
	return prev[len(b)]
}

func jsonTypeOf(v any) string {
	switch x := v.(type) {
	case nil:
		return "null"
	case bool:
		return "boolean"
	case float64:
		if x == float64(int64(x)) {
			return "integer"
		}
		return "number"
	case string:
		return "string"
	case []any:
		return "array"
	default:
		return "object"
	}
}

func isJSONType(v any, want string) bool {
	got := jsonTypeOf(v)
	return got == want || want == "number" && got == "integer"
}

func withArticle(t string) string {
	if t == "array" || t == "integer" || t == "object" {
		return "an " + t
	}
	return "a " + t
}

func internal(name string) *Refusal {
	return &Refusal{
		Code:   "internal",
		Reason: fmt.Sprintf("%s failed inside the server", name),
		Now:    "the call may or may not have taken effect",
		Next:   fmt.Sprintf("check the state %s works on, then call it again", name),
		Retry:  RetryYes,
	}
}
