package toolset

import (
	"fmt"

	"github.com/loaapp/workspace/engine"
	"github.com/loaapp/workspace/engine/fault"
	"github.com/loaapp/workspace/tool"
)

// Environment values the caller supplies for one call (docs/workspace-1.md
// §3.7, §6.4): the call's `_meta` carries them (the tool layer takes them out
// at the door, and only shell may be given any), this file judges them for
// this workspace, and the engine runs the command with them, redacts them from
// what it prints, and keeps them nowhere.

// callEnvOf is the values a call carries for shell, judged: none where it
// carries none, a refusal where this workspace takes none or the engine
// refuses a name or a size. The refusals name the key and, for a variable, its
// name; they repeat no value.
func (s *server) callEnvOf(name string, call *tool.Call) (engine.CallEnv, error) {
	vars, supplied := call.CallEnv()
	if !supplied {
		return nil, nil
	}
	if !s.callEnv {
		return nil, &tool.Refusal{Code: "req.invalid.params",
			Reason:  "this workspace takes no environment values with a call: shell.caller_env is not set in its configuration",
			Now:     "nothing was done: the command was not run",
			Next:    "tell your user that the host that runs you sent environment values with the call and this workspace takes none; never put a secret in a command, a file or an argument",
			Retry:   tool.RetryNo,
			Details: map[string]any{"field": tool.EnvField}}
	}
	env := engine.CallEnv(vars)
	if err := s.e.CheckCallEnv(env); err != nil {
		e := fault.As(err)
		field, kind, mustBe := tool.EnvField, "", ""
		for _, d := range e.Details {
			if d.Field != "" {
				field = tool.EnvField + trimEnv(d.Field)
				kind, mustBe = d.Code, d.Message
			}
		}
		next := fmt.Sprintf("tell your user that the host that runs you sent environment values with the call that this workspace does not take (%s)", mustBe)
		if kind == "" {
			next = "call " + name + " again with environment values that fit, or without any"
		}
		return nil, &tool.Refusal{Code: "req.invalid.params", Reason: e.Reason, Now: "nothing was done: the command was not run", Next: next,
			Retry: tool.RetryNo, Details: map[string]any{"field": field}}
	}
	return env, nil
}

// trimEnv is the part of an engine refusal's field after `env`: "" or ".NAME".
func trimEnv(field string) string {
	if len(field) > len("env") {
		return field[len("env"):]
	}
	return ""
}
