package conformance

import (
	"context"
	"fmt"
	"slices"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/loaapp/workspace/contract"
)

// The general pass: four checks (ResultsFitTheirSchema, RefusalsAreAnswers,
// ResultsAreBounded, SameCallSameResult) hold rules that are not about files,
// so each runs on any server's read-only tools beside its pass through the
// contract's. A tool is called by the general pass only when the server hints
// it read-only and the contract does not name it; a tool that may change
// something is never called. What a call is given comes from Options.Calls,
// else `{}` where the tool's input schema requires no argument.

// generalCall is one call the general pass makes.
type generalCall struct {
	name string
	args map[string]any
}

// readOnly says the server hints a tool read-only.
func readOnly(name string, tools []*sdk.Tool) bool {
	for _, t := range tools {
		if t.Name == name {
			return t.Annotations != nil && t.Annotations.ReadOnlyHint
		}
	}
	return false
}

// checkCalls holds Options.Calls to the list: each names a tool the server
// lists, hinted read-only, that the contract does not name.
func checkCalls(tools []*sdk.Tool, calls map[string][]map[string]any) error {
	names := make([]string, 0, len(calls))
	for name := range calls {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		var t *sdk.Tool
		for _, c := range tools {
			if c.Name == name {
				t = c
			}
		}
		switch {
		case t == nil:
			return fmt.Errorf("%w: %s is not a tool the server lists", ErrBadCalls, name)
		case slices.Contains(contract.Tools(), name):
			return fmt.Errorf("%w: %s is a tool of workspace/1, which the run calls as the contract says", ErrBadCalls, name)
		case !readOnly(name, tools):
			return fmt.Errorf("%w: %s is not hinted read-only, and the run calls no other", ErrBadCalls, name)
		}
	}
	return nil
}

// generalCalls are the calls the general pass makes, in the order the tools
// are listed.
func (r *run) generalCalls() []generalCall {
	var out []generalCall
	for _, t := range r.tools {
		if !readOnly(t.Name, r.tools) || slices.Contains(contract.Tools(), t.Name) {
			continue
		}
		if given := r.calls[t.Name]; len(given) > 0 {
			for _, args := range given {
				out = append(out, generalCall{t.Name, args})
			}
		} else if !requiresAnArgument(t.InputSchema) {
			out = append(out, generalCall{t.Name, map[string]any{}})
		}
	}
	return out
}

// both runs a check's pass through the contract's tools where the server
// lists read and write, and its general pass, which says how many calls it
// made. It skips only when neither had anything to call.
func (r *run) both(ctx context.Context, contractPass func(context.Context, *run) string, general func(context.Context, *run, []generalCall) int) string {
	skip := r.need("read", "write")
	if skip == "" {
		contractPass(ctx, r)
	}
	made := 0
	if calls := r.generalCalls(); len(calls) > 0 {
		made = general(ctx, r, calls)
	}
	if skip == "" || made > 0 {
		return ""
	}
	return skip + ", and it lists no read-only tool the run can call: give arguments with --calls"
}

// checkResults: rule 5.2, through the tools the checker knows how to call and
// every read-only tool it can call. A refusal is no failure here: another
// check holds it to its form. A tool with no result schema is ToolsAreDeclared's.
func checkResults(ctx context.Context, r *run) string {
	return r.both(ctx, contractResults, func(ctx context.Context, r *run, calls []generalCall) int {
		made := 0
		for _, c := range calls {
			if t := r.tool(c.name); t == nil || t.OutputSchema == nil {
				continue
			}
			made++
			a, err := r.call(ctx, c.name, c.args)
			if err != nil {
				r.failf("%s%s: the call failed at the protocol: %v", c.name, show(c.args), err)
				continue
			}
			if !a.isError {
				r.holdToSchema(c.name, c.args, a)
			}
		}
		return made
	})
}

// checkRefusals: rules 2.1, 2.2 and 2.4, on refusals the checker can provoke
// and on any refusal a read-only tool answers.
func checkRefusals(ctx context.Context, r *run) string {
	return r.both(ctx, contractRefusals, func(ctx context.Context, r *run, calls []generalCall) int {
		for _, c := range calls {
			a, err := r.call(ctx, c.name, c.args)
			switch {
			case err != nil:
				r.failf("%s%s: the call failed at the protocol: %v", c.name, show(c.args), err)
			case a.isError:
				r.refusalForm(c.name, c.args, a, "")
			}
		}
		return len(calls)
	})
}

// checkBounds: rules 4.1 to 4.3.
func checkBounds(ctx context.Context, r *run) string {
	return r.both(ctx, contractBounds, func(ctx context.Context, r *run, calls []generalCall) int {
		for _, c := range calls {
			a, err := r.call(ctx, c.name, c.args)
			if err != nil {
				r.failf("%s%s: the call failed at the protocol: %v", c.name, show(c.args), err)
				continue
			}
			if n := max(len(a.raw), len(a.text)); n > resultMaxBytes {
				r.failf("%s%s: the answer is %d bytes, past any bound", c.name, show(c.args), n)
			}
		}
		return len(calls)
	})
}

// checkRepeat: rule 3.3.
func checkRepeat(ctx context.Context, r *run) string {
	return r.both(ctx, contractRepeat, func(ctx context.Context, r *run, calls []generalCall) int {
		for _, c := range calls {
			first, err1 := r.call(ctx, c.name, c.args)
			second, err2 := r.call(ctx, c.name, c.args)
			if err1 != nil || err2 != nil {
				r.failf("%s%s: a call failed at the protocol", c.name, show(c.args))
				continue
			}
			if string(first.raw) != string(second.raw) || first.text != second.text || first.isError != second.isError {
				r.failf("%s%s: two calls against the same state gave different results", c.name, show(c.args))
			}
		}
		return len(calls)
	})
}
