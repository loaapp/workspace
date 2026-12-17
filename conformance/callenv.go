package conformance

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/loaapp/workspace/contract"
)

// Environment values the caller supplies with a call to shell
// (docs/workspace-1.md §3.7, §6.4): in the call's `_meta`, for shell alone,
// redacted from what the command prints, and in no answer. The checker holds
// a server to what can be held from outside with a value of its own making,
// hidden from its report in every form; a server that takes none is skipped,
// saying so.

// callEnvName is the variable the run sets.
const callEnvName = "WORKSPACE_CHECK_VALUE"

// callEnvGround makes the value the run supplies: its own, made up, and hidden
// from the report in every form.
func (r *run) callEnvGround(ctx context.Context) (string, string) {
	if skip := r.need(contract.ToolShell); skip != "" {
		return "", skip
	}
	value := "conformance-" + r.id + "-env-value-0451"
	for _, f := range secretForms(value) {
		r.extra = append(r.extra, f)
	}
	return value, ""
}

func (r *run) envMeta(id string, vars map[string]any) map[string]any {
	m := r.callID(id)
	m[contract.MetaEnv] = vars
	return m
}

// carriesValue says an answer holds the run's value, in any form.
func (r *run) carriesValue(a *answer) string {
	raw, _ := json.Marshal(a.meta)
	text := a.text + "\n" + string(a.raw) + "\n" + string(raw)
	for _, f := range r.extra {
		if strings.Contains(text, f.text) {
			return f.name
		}
	}
	return ""
}

// checkCallEnvRedacted: the command has the value, and what it prints shows
// the variable's label.
func checkCallEnvRedacted(ctx context.Context, r *run) string {
	value, skip := r.callEnvGround(ctx)
	if value == "" {
		return skip
	}
	command := `echo "value=$` + callEnvName + `"`
	a, err := r.callMeta(ctx, contract.ToolShell, map[string]any{"command": command}, r.envMeta("env-echo", map[string]any{callEnvName: value}))
	switch {
	case err != nil:
		r.failf("shell, with environment values: the call failed at the protocol: %v", err)
		return ""
	case a.isError && code(a, nil) == "req.invalid.params" && field(a) == "_meta."+contract.MetaEnv:
		return "the server takes no environment values with a call (it refused the key as such, naming it)"
	case a.isError:
		r.failf("shell, with environment values: refused: %s", oneLine(a.text))
		return ""
	}
	if what := r.carriesValue(a); what != "" {
		r.failf("shell: the answer to a call that supplied environment values carries one (%s): output is redacted of them as it is taken in", what)
	}
	if !strings.Contains(a.text+string(a.raw), "["+callEnvName+"]") {
		r.failf("shell: the command printed its variable and the output does not show it as [%s]: the value was not in the command's environment, or was redacted by another name", callEnvName)
	}
	// what the server says of itself afterwards
	if w, err := r.call(ctx, contract.ToolWorkspace, map[string]any{}); err == nil {
		if what := r.carriesValue(w); what != "" {
			r.failf("workspace: its answer carries a value a call supplied (%s)", what)
		}
	}
	if list, err := r.list(ctx); err == nil {
		raw, _ := json.Marshal(list)
		for _, f := range r.extra {
			if strings.Contains(string(raw), f.text) {
				r.failf("the list of tools carries a value a call supplied (%s)", f.name)
				break
			}
		}
	}
	// a call after, with none: nothing is remembered
	if a, err := r.call(ctx, contract.ToolShell, map[string]any{"command": `echo "value=${` + callEnvName + `:-none}"`}); err == nil && !a.isError {
		if strings.Contains(a.text, "["+callEnvName+"]") || r.carriesValue(a) != "" {
			r.failf("shell: a call with no environment values has the one an earlier call supplied")
		}
	}
	return ""
}

// checkCallEnvRefused: the key means something to shell alone, and shell
// refuses a name that would defeat its confinement.
func checkCallEnvRefused(ctx context.Context, r *run) string {
	value, skip := r.callEnvGround(ctx)
	if value == "" {
		return skip
	}
	tried := 0
	for _, t := range r.tools {
		if t.Name == contract.ToolShell {
			continue
		}
		if readonly := t.Annotations != nil && t.Annotations.ReadOnlyHint; !readonly && !requiresAnArgument(t.InputSchema) {
			continue
		}
		tried++
		a, err := r.callMeta(ctx, t.Name, map[string]any{}, r.envMeta("env-other-"+t.Name, map[string]any{callEnvName: value}))
		switch {
		case err != nil:
			r.failf("%s, with environment values: the call failed at the protocol: %v", t.Name, err)
			continue
		case !a.isError:
			r.failf("%s: answered a call that supplied environment values, which only shell may take: it must be refused", t.Name)
			continue
		}
		if got := code(a, nil); got != "req.invalid.params" || field(a) != "_meta."+contract.MetaEnv {
			r.failf("%s: environment values on a call are refused with req.invalid.params and details.field `_meta.%s`, before the tool's arguments are read; this refusal is %s, field %q",
				t.Name, contract.MetaEnv, got, field(a))
		}
		if what := r.carriesValue(a); what != "" {
			r.failf("%s: the refusal of environment values carries one (%s)", t.Name, what)
		}
	}
	if tried == 0 {
		return "no tool of the server is read-only, or takes no argument, to offer the key to"
	}
	// where shell takes them, a name that would defeat its confinement is refused and nothing runs
	probe, err := r.callMeta(ctx, contract.ToolShell, map[string]any{"command": "true"}, r.envMeta("env-probe", map[string]any{callEnvName: value}))
	if err != nil || (probe.isError && code(probe, nil) == "req.invalid.params" && field(probe) == "_meta."+contract.MetaEnv) {
		return "the server takes no environment values with a call to shell (it refused the key as such, naming it)"
	}
	for _, name := range []string{"PATH", "LD_PRELOAD"} {
		a, err := r.callMeta(ctx, contract.ToolShell, map[string]any{"command": "true"}, r.envMeta("env-"+name, map[string]any{name: value}))
		switch {
		case err != nil:
			r.failf("shell, with %s in its environment values: the call failed at the protocol: %v", name, err)
			continue
		case !a.isError:
			r.failf("shell: a call with %s among its environment values was run: a name that sets where programs are found or what the loader loads must be refused", name)
			continue
		}
		if got := code(a, nil); got != "req.invalid.params" {
			r.failf("shell: %s among a call's environment values is refused with req.invalid.params; this refusal is %s", name, got)
		}
		if what := r.carriesValue(a); what != "" {
			r.failf("shell: the refusal of %s carries the value supplied (%s)", name, what)
		}
	}
	return ""
}
