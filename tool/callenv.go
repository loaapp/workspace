package tool

import (
	"fmt"
	"sort"
	"strings"
)

// MetaEnv is the key of a call's `_meta` that carries environment values the
// caller supplies for this call alone (docs/workspace-1.md §3.7): an object of
// variable names to string values. It rides beside a tool call and is in no
// tool's arguments.
const MetaEnv = "run.loa.workspace/env"

// EnvField is the name a refusal gives the key, and, with a variable's name
// after a dot, one of its variables.
const EnvField = "_meta." + MetaEnv

// callEnv is what the caller supplied: the values, which the type keeps from
// every print and every marshal, so that nothing that logs or records a call
// can hold one by mistake. A handler that is allowed to use them reads them
// with Call.CallEnv.
type callEnv struct{ vars map[string]string }

func (e callEnv) names() []string {
	names := make([]string, 0, len(e.vars))
	for n := range e.vars {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// String names the variables and says nothing of their values.
func (e callEnv) String() string {
	return fmt.Sprintf("%d variables for one call: %s", len(e.vars), strings.Join(e.names(), ", "))
}

// GoString is String: %#v prints no value either.
func (e callEnv) GoString() string { return e.String() }

// MarshalJSON writes the names alone.
func (e callEnv) MarshalJSON() ([]byte, error) { return []byte(fmt.Sprintf("%q", e.String())), nil }

// envRefusal is an env that is not well formed: it names the key, and never
// what it held.
func envRefusal(tool, reason string) *Refusal {
	return &Refusal{
		Code:    "req.invalid.params",
		Reason:  reason,
		Now:     "nothing was done",
		Next:    fmt.Sprintf("call %s again with `%s` in `_meta` as an object of variable names to string values, or without it", tool, MetaEnv),
		Retry:   RetryNo,
		Details: map[string]any{"field": EnvField},
	}
}

// parseEnv reads what a caller put under MetaEnv: the shape only. Whether the
// names may be set, and how many and how long, is the engine's to judge
// (engine.CheckCallEnv), since an embedder that never comes through a tool
// is held to it as well.
func parseEnv(tool string, v any) (*callEnv, *Refusal) {
	obj, ok := v.(map[string]any)
	if !ok {
		return nil, envRefusal(tool, fmt.Sprintf("the call's environment (`_meta`, %s) is not an object of variable names to string values", MetaEnv))
	}
	vars := make(map[string]string, len(obj))
	for k, raw := range obj {
		s, isText := raw.(string)
		if !isText {
			return nil, envRefusal(tool, fmt.Sprintf("a value of the call's environment (`_meta`, %s) is not a string; every value is", MetaEnv))
		}
		vars[k] = s
	}
	return &callEnv{vars: vars}, nil
}

// CallEnv is the environment values the caller supplied for this call, a
// copy, and whether it supplied any. Only a handler of a tool that takes
// them asks (the registry refuses the key on every other); what it reads is
// the call's own and ends with it (Release).
func (c *Call) CallEnv() (map[string]string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.env == nil {
		return nil, false
	}
	out := make(map[string]string, len(c.env.vars))
	for k, v := range c.env.vars {
		out[k] = v
	}
	return out, true
}
