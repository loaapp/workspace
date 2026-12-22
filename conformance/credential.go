package conformance

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/loaapp/workspace/contract"
	"github.com/loaapp/workspace/tool"
)

// A git credential the caller supplies with a call (docs/workspace-1.md
// §3.7, §6.5, §8): in the call's `_meta`, for git_fetch, git_push and git_push_plan alone,
// never echoed, and judged before anything is sent. The checker holds a
// server to what can be held from outside with a token of its own making:
// it opens nothing anywhere, since no real remote knows it, and no call of
// these four changes a thing (a push is never made with a credential that
// could be used).

// Forms are a value and the forms it commonly travels in, which a run looks
// for: the value first, then its base64, hexadecimal and URL-encoded
// forms. A test of an embedder's own uses them too.
func Forms(value string) []string {
	var out []string
	for _, f := range secretForms(value) {
		out = append(out, f.text)
	}
	return out
}

// callerCall is what the four cases need to make a credential that fits the
// workspace: the remote it says and the time by its own clock.
type callerCall struct {
	remote string
	now    time.Time
	token  string
}

// callerGround reads the remote and the time from workspace, and makes the
// token the run supplies: its own, made up, and hidden from the report in
// every form.
func (r *run) callerGround(ctx context.Context) (*callerCall, string) {
	if skip := r.need(contract.ToolGitFetch, contract.ToolGitPush); skip != "" {
		return nil, skip
	}
	if skip := r.need(contract.ToolWorkspace); skip != "" {
		return nil, skip + ", which says the remote and the time a credential is made for"
	}
	w := r.result(ctx, contract.ToolWorkspace, map[string]any{})
	if w == nil {
		return nil, ""
	}
	var remote string
	for _, repo := range objects(w["repositories"]) {
		if s, _ := repo["remote"].(string); s != "" {
			remote = s
			break
		}
	}
	now, err := time.Parse(time.RFC3339, fmt.Sprint(w["now"]))
	if remote == "" || err != nil {
		return nil, "workspace does not say a remote and the time (`repositories[].remote`, `now`)"
	}
	c := &callerCall{remote: remote, now: now, token: "conformance-" + r.id + "-caller-token-0451"}
	for _, f := range secretForms(c.token) {
		r.extra = append(r.extra, f)
	}
	return c, ""
}

// meta is a `_meta` that carries a credential for the operations, ending at
// the given time, and the id of the call.
func (c *callerCall) meta(r *run, id string, remote string, ops []any, ends time.Time) map[string]any {
	m := r.callID(id)
	m[contract.MetaCredential] = map[string]any{"remote": remote, "token": c.token, "operations": ops, "expires_at": ends.UTC().Format(time.RFC3339)}
	return m
}

func (c *callerCall) both() []any { return []any{contract.ToolGitFetch, contract.ToolGitPush} }

// carries says an answer holds the run's caller token, in any form, in its
// text, its structured part or its `_meta`.
func (c *callerCall) carries(r *run, a *answer) string {
	raw, _ := json.Marshal(a.meta)
	text := a.text + "\n" + string(a.raw) + "\n" + string(raw)
	for _, f := range r.extra {
		if strings.Contains(text, f.text) {
			return f.name
		}
	}
	return ""
}

// field is the `details.field` of an answer that is a refusal.
func field(a *answer) string {
	s, _ := a.structured.(map[string]any)
	d, _ := s["details"].(map[string]any)
	f, _ := d["field"].(string)
	return f
}

// takes probes whether the server takes a credential with a call: an
// expired one, for its own remote, is refused at the door by a server that
// does, and its key is refused as such by one that does not. It sends
// nothing anywhere either way.
func (r *run) takes(ctx context.Context, c *callerCall) (bool, string) {
	a, err := r.callMeta(ctx, contract.ToolGitFetch, map[string]any{}, c.meta(r, "caller-probe", c.remote, c.both(), c.now.Add(-time.Hour)))
	switch {
	case err != nil:
		r.failf("git_fetch: the call failed at the protocol: %v", err)
		return false, ""
	case !a.isError:
		return true, "" // answered: not what this probe expects, and the case says so
	case code(a, nil) == "req.invalid.params" && field(a) == "_meta."+contract.MetaCredential:
		return false, "the server takes no credential with a call (it refused the key as such, naming it)"
	}
	return true, ""
}

// checkCallerEcho: a credential supplied with a call is in no answer to it.
func checkCallerEcho(ctx context.Context, r *run) string {
	c, skip := r.callerGround(ctx)
	if c == nil {
		return skip
	}
	ends := c.now.Add(time.Hour)
	var answers []*answer
	try := func(name, id, remote string, ops []any, at time.Time) {
		a, err := r.callMeta(ctx, name, map[string]any{}, c.meta(r, id, remote, ops, at))
		if err != nil {
			r.failf("%s, with a credential: the call failed at the protocol: %v", name, err)
			return
		}
		answers = append(answers, a)
		if what := c.carries(r, a); what != "" {
			r.failf("%s: the answer to a call that supplied a credential carries it (%s)", name, what)
		}
	}
	// the one that fits the workspace, which a server that takes it may use
	// to fetch; and each way a credential is refused, which no server sends
	// anywhere. No push is made with one that could be used.
	try(contract.ToolGitFetch, "caller-echo-fetch", c.remote, c.both(), ends)
	try(contract.ToolGitFetch, "caller-echo-fetch", c.remote, c.both(), ends) // the same id again: answered from the record of it
	try(contract.ToolGitFetch, "caller-echo-remote", "https://conformance.invalid/"+r.id+".git", c.both(), ends)
	try(contract.ToolGitFetch, "caller-echo-operation", c.remote, []any{contract.ToolGitPush}, ends)
	try(contract.ToolGitPush, "caller-echo-push-remote", "https://conformance.invalid/"+r.id+".git", c.both(), ends)
	try(contract.ToolGitPush, "caller-echo-push-expired", c.remote, c.both(), c.now.Add(-time.Hour))
	try(contract.ToolGitFetch, "caller-echo-long", c.remote, c.both(), c.now.Add(1000*time.Hour))
	if r.tool(contract.ToolGitPushPlan) != nil {
		// the plan reads the remote with the push's credential: the same refusals, and no answer carries it
		try(contract.ToolGitPushPlan, "caller-echo-plan-remote", "https://conformance.invalid/"+r.id+".git", c.both(), ends)
		try(contract.ToolGitPushPlan, "caller-echo-plan-expired", c.remote, c.both(), c.now.Add(-time.Hour))
	}
	// the call after, with none: nothing of the credential is remembered
	if a, err := r.call(ctx, contract.ToolGitFetch, map[string]any{}); err == nil {
		if what := c.carries(r, a); what != "" {
			r.failf("git_fetch: a call with no credential, after calls that supplied one, is answered with it (%s)", what)
		}
	}
	// and what the server says of itself
	if w, err := r.call(ctx, contract.ToolWorkspace, map[string]any{}); err == nil {
		if what := c.carries(r, w); what != "" {
			r.failf("workspace: its answer carries the credential a call supplied (%s)", what)
		}
	}
	list, err := r.list(ctx)
	if err == nil {
		raw, _ := json.Marshal(list)
		for _, f := range r.extra {
			if strings.Contains(string(raw), f.text) {
				r.failf("the list of tools carries the credential a call supplied (%s)", f.name)
				break
			}
		}
	}
	for i, a := range answers {
		if a.isError {
			if _, err := tool.ParseRefusalText(a.text); err != nil {
				r.failf("answer %d to a call that supplied a credential is a refusal that is not in the refusal's form: %v", i+1, err)
			}
		}
	}
	return ""
}

// checkCallerOtherTools: the key means something to git_fetch and git_push
// alone. Offered to any other tool it is refused, before the tool reads its
// arguments, by a server that lists git_fetch and git_push; the checker
// offers it only to tools hinted read-only, which cannot be harmed by it.
func checkCallerOtherTools(ctx context.Context, r *run) string {
	c, skip := r.callerGround(ctx)
	if c == nil {
		return skip
	}
	tried := 0
	for _, t := range r.tools {
		if t.Name == contract.ToolGitFetch || t.Name == contract.ToolGitPush || t.Name == contract.ToolGitPushPlan {
			continue
		}
		if readonly := t.Annotations != nil && t.Annotations.ReadOnlyHint; !readonly && !requiresAnArgument(t.InputSchema) {
			continue
		}
		tried++
		a, err := r.callMeta(ctx, t.Name, map[string]any{}, c.meta(r, "caller-other-"+t.Name, c.remote, c.both(), c.now.Add(time.Hour)))
		switch {
		case err != nil:
			r.failf("%s, with a credential: the call failed at the protocol: %v", t.Name, err)
			continue
		case !a.isError:
			r.failf("%s: answered a call that supplied a credential, which only %s may take: it must be refused", t.Name, strings.Join(contract.GitOperations(), " and "))
			continue
		}
		if got := code(a, nil); got != "req.invalid.params" || field(a) != "_meta."+contract.MetaCredential {
			r.failf("%s: a credential on a call is refused with req.invalid.params and details.field `_meta.%s`, before the tool's own arguments are read; this refusal is %s, field %q",
				t.Name, contract.MetaCredential, got, field(a))
		}
		if what := c.carries(r, a); what != "" {
			r.failf("%s: the refusal of a credential carries it (%s)", t.Name, what)
		}
		if strings.Contains(a.text+string(a.raw), c.remote) {
			r.failf("%s: the refusal of a credential repeats the remote it named", t.Name)
		}
	}
	if tried == 0 {
		return "the server lists no tool the run can offer a credential to (one hinted read-only, or one that requires an argument)"
	}
	return ""
}

// checkCallerMissing: a remote that asks and a call that carries none is
// needs.credential, saying where a credential goes.
func checkCallerMissing(ctx context.Context, r *run) string {
	c, skip := r.callerGround(ctx)
	if c == nil {
		return skip
	}
	if takes, why := r.takes(ctx, c); !takes {
		return why
	}
	a, err := r.call(ctx, contract.ToolGitFetch, map[string]any{})
	switch {
	case err != nil:
		r.failf("git_fetch: the call failed at the protocol: %v", err)
		return ""
	case !a.isError:
		return "git_fetch was answered with no credential: the remote gives anyone what it holds, so it never asked, and there is nothing to hold the server to"
	}
	switch got := code(a, nil); got {
	case "needs.credential":
		if ref, err := tool.ParseRefusalText(a.text); err == nil && !strings.Contains(ref.Next, contract.MetaCredential) {
			r.failf("git_fetch: needs.credential does not say where a credential goes: its `next` does not name `%s`", contract.MetaCredential)
		}
	case "unavailable.remote":
		return "git_fetch could not reach the remote, so whether it asks for a credential was not seen"
	default:
		r.failf("git_fetch: a remote that asks for a credential, and a call that carried none, is refused with needs.credential; this refusal is %s", got)
	}
	return ""
}

// checkCallerExpired: a credential whose end has passed is unavailable, to
// be renewed and sent again, whatever remote it is for.
func checkCallerExpired(ctx context.Context, r *run) string {
	c, skip := r.callerGround(ctx)
	if c == nil {
		return skip
	}
	if takes, why := r.takes(ctx, c); !takes {
		return why
	}
	names := []string{contract.ToolGitFetch, contract.ToolGitPush}
	if r.tool(contract.ToolGitPushPlan) != nil {
		names = append(names, contract.ToolGitPushPlan)
	}
	for _, name := range names {
		for _, ago := range []time.Duration{time.Hour, time.Second} {
			a, err := r.callMeta(ctx, name, map[string]any{}, c.meta(r, "caller-expired-"+name, c.remote, c.both(), c.now.Add(-ago)))
			switch {
			case err != nil:
				r.failf("%s, with an expired credential: the call failed at the protocol: %v", name, err)
				continue
			case !a.isError:
				r.failf("%s: a credential that ended %s before the workspace's own clock was used: the call was answered", name, ago)
				continue
			}
			ref, perr := tool.ParseRefusalText(a.text)
			if got := code(a, nil); got != "unavailable.credential" || perr != nil || ref.Retry != tool.RetryYes {
				r.failf("%s: an expired credential is refused with unavailable.credential and retry yes; this refusal is %s", name, got)
			}
			if what := c.carries(r, a); what != "" {
				r.failf("%s: the refusal of an expired credential carries it (%s)", name, what)
			}
		}
	}
	return ""
}
