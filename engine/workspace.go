package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/loaapp/workspace/engine/fault"
	"github.com/loaapp/workspace/engine/files"
	"github.com/loaapp/workspace/engine/gitws"
	"github.com/loaapp/workspace/engine/sandbox"
)

// Codes the workspace answers.
const (
	CodeGitUnavailable = "unavailable.git"
	// CodePolicy is a policy that is not valid: an unknown setting, a value
	// that is not one of its kind, or two that contradict each other.
	CodePolicy = "req.invalid.policy"
)

// Policy is the workspace's settings: what its commands may read and reach,
// what they are given, their limits, and what a push may do. It is a plain
// value: an embedder keeps it as JSON (ParsePolicy reads it back, strictly)
// and hands it to New unchanged. It holds no secret: Auth and the values of
// Env that are references name one, resolved at the call that needs it.
type Policy struct {
	// Push is what push may do: PushBranch (the workspace's branch only, the
	// default) or PushNone. Auth is the reference of the credential a push
	// carries ("": none).
	Push string `json:"push,omitempty"`
	Auth string `json:"auth,omitempty"`
	// DenyRead are patterns of paths no operation and no command reads.
	DenyRead []string `json:"deny_read,omitempty"`
	// Check is, by pattern of path, the command an edited file must pass.
	Check map[string]string `json:"check,omitempty"`
	// hosted sandbox is the strategy asked for ("": auto).
	Sandbox string `json:"sandbox,omitempty"`
	// Env is the variables a command is given: literals, and references
	// (never their values). Allow is the hosts a command may reach.
	Env   map[string]string `json:"env,omitempty"`
	Allow []string          `json:"allow,omitempty"`
	// Shell is the commands' limits. Approve is the patterns that hold a
	// command for a person.
	Shell   *Shell   `json:"shell,omitempty"`
	Approve []string `json:"approve,omitempty"`
}

// ParsePolicy reads a policy from its JSON, strictly: a key it does not
// know is an error, and so is a policy that is not valid (Validate). It
// needs no engine, so an embedder refuses a workspace before anything is
// placed. Empty or null is the zero policy.
func ParsePolicy(raw json.RawMessage) (Policy, error) {
	var kept keptPolicy
	if len(bytes.TrimSpace(raw)) == 0 || string(bytes.TrimSpace(raw)) == "null" {
		return Policy{}, nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&kept); err != nil {
		return Policy{}, policyError("the policy does not read: " + err.Error())
	}
	if dec.More() {
		return Policy{}, policyError("the policy is one JSON object, with nothing after it")
	}
	if kept.Connections != nil {
		return Policy{}, policyError(removedConnections, fault.Detail{Field: "connections", Code: "removed", Message: removedConnections})
	}
	return kept.Policy, kept.Policy.Validate()
}

// keptPolicy is a policy as it is read: the policy, and connections, a
// setting the engine no longer has. Connections bound a host to a
// credential the proxy attached to plain-HTTP requests. A policy that holds
// it is refused with a reason of its own, never read with it dropped: a
// caller that asked for a credential to be attached would get a policy
// that attaches nothing, and no word of it.
type keptPolicy struct {
	Policy
	Connections json.RawMessage `json:"connections,omitempty"`
}

const removedConnections = "the setting connections was removed from the engine: a credential is no longer added to a request, " +
	"because a secret is attached over HTTPS only, which the engine does not do yet; remove the key connections from the policy"

func policyError(reason string, details ...fault.Detail) error {
	return fault.New(CodePolicy, reason).WithRetryable(false).WithDetails(details...)
}

// Validate says whether the policy is one an engine can run under. It
// refuses, and never repairs: a value that is not one of its kind, a name a
// command's environment may not carry, an empty pattern, and settings that
// contradict each other. Every fault is reported, each as a detail naming
// its setting.
func (p Policy) Validate() error {
	var ds []fault.Detail
	bad := func(field, code, msg string) { ds = append(ds, fault.Detail{Field: field, Code: code, Message: msg}) }
	if p.Push != "" && p.Push != PushBranch && p.Push != PushNone {
		bad("push", "enum", fmt.Sprintf("%q is not %s or %s", p.Push, PushBranch, PushNone))
	}
	if p.Sandbox != "" && p.Sandbox != sandbox.Auto && !slices.Contains(sandbox.Strategies(), p.Sandbox) {
		bad("sandbox", "enum", fmt.Sprintf("%q is not auto or one of %s", p.Sandbox, strings.Join(sandbox.Strategies(), ", ")))
	}
	for _, n := range sortedKeys(p.Env) {
		switch {
		case !envName.MatchString(n):
			bad("env."+n, "format", "a variable's name is a letter or _, then letters, digits or _")
		case reserved(n):
			bad("env."+n, "reserved", "the engine sets this variable itself")
		case over(n, MaxEnvName):
			bad("env."+n, "too_long", fmt.Sprintf("a variable's name is at most %d characters: a tool's description says it", MaxEnvName))
		}
	}
	for i, x := range p.DenyRead {
		if strings.TrimSpace(x) == "" {
			bad(fmt.Sprintf("deny_read[%d]", i), "required", "an empty pattern hides nothing")
		} else if why := files.PatternFault(x); why != "" {
			bad(fmt.Sprintf("deny_read[%d]", i), "format", "a pattern is not taken where "+why)
		}
	}
	for i, x := range p.Allow {
		if strings.TrimSpace(x) == "" {
			bad(fmt.Sprintf("allow[%d]", i), "required", "an empty host allows nothing")
		} else if over(x, MaxHost) {
			bad(fmt.Sprintf("allow[%d]", i), "too_long", fmt.Sprintf("a host is at most %d characters: a tool's description says it", MaxHost))
		}
	}
	for i, x := range p.Approve {
		if strings.TrimSpace(x) == "" {
			bad(fmt.Sprintf("approve[%d]", i), "required", "an empty pattern holds nothing")
		}
	}
	for _, k := range sortedKeys(p.Check) {
		if strings.TrimSpace(k) == "" || strings.TrimSpace(p.Check[k]) == "" {
			bad("check."+k, "required", "a check is a pattern of paths and the command they must pass")
		}
	}
	if s := p.Shell; s != nil {
		if s.Timeout < 0 {
			bad("shell.timeout", "min", "a timeout is not negative")
		}
		if s.MaxTimeout < 0 {
			bad("shell.max_timeout", "min", "a timeout is not negative")
		}
		if s.Timeout > 0 && s.MaxTimeout > 0 && s.Timeout > s.MaxTimeout {
			bad("shell.timeout", "contradiction", "the default timeout is longer than the longest a command may ask for (shell.max_timeout)")
		}
		if s.OutputChars < 0 {
			bad("shell.output_chars", "min", "a count of characters is not negative")
		}
		if s.OnTimeout != "" && s.OnTimeout != OnTimeoutBackground && s.OnTimeout != OnTimeoutKill {
			bad("shell.on_timeout", "enum", fmt.Sprintf("%q is not %s or %s", s.OnTimeout, OnTimeoutBackground, OnTimeoutKill))
		}
	}
	if len(ds) == 0 {
		return nil
	}
	parts := make([]string, len(ds))
	for i, d := range ds {
		parts[i] = d.Field + ": " + d.Message
	}
	return policyError("the policy is not valid: "+strings.Join(parts, "; "), ds...)
}

func sortedKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Shell is the limits of a workspace's commands.
type Shell struct {
	Timeout     Duration `json:"timeout,omitempty"`
	MaxTimeout  Duration `json:"max_timeout,omitempty"`
	OutputChars int      `json:"output_chars,omitempty"`
	OnTimeout   string   `json:"on_timeout,omitempty"`
}

// The values of Policy.Push.
const (
	PushBranch = "branch"
	PushNone   = "none"
)

// PushOf is the policy's push rule: branch unless it says none.
func (p Policy) PushOf() string {
	if p.Push == PushNone {
		return PushNone
	}
	return PushBranch
}

// GitOrRefusal is the engine's git, or the refusal that says why there is
// none.
func (e *Engine) GitOrRefusal() (*gitws.Git, error) {
	if e.d.Git == nil {
		reason := e.d.GitMissing
		if reason == "" {
			reason = "this machine runs no git for workspaces"
		}
		return nil, fault.New(CodeGitUnavailable, reason).WithRetryable(false)
	}
	return e.git, nil
}

// credential resolves the push credential for one call.
func (e *Engine) credential(ctx context.Context) (gitws.Credential, error) {
	ref := strings.TrimSpace(e.policy.Auth)
	if ref == "" {
		return gitws.Credential{}, nil
	}
	if e.d.Secrets == nil {
		return gitws.Credential{}, fault.New(CodeCredential, "the repository's credential cannot be resolved here").WithRetryable(false)
	}
	v, err := e.d.Secrets(ctx, ref)
	if err != nil {
		return gitws.Credential{}, fault.New(CodeCredential, "the repository's credential "+ref+" does not resolve: "+err.Error()).WithRetryable(false)
	}
	return gitws.Credential{Secret: v}, nil
}

// CodeCredential is a push whose credential does not resolve.
const CodeCredential = "unavailable.coding_credential"

// Strategy is the sandbox the workspace's commands run under: what the
// machine chooses for the policy's sandbox, or unavailable.sandbox naming
// what is missing.
func (e *Engine) Strategy() (sandbox.Strategy, error) {
	if e.d.Sandbox == nil {
		return nil, fault.New(sandbox.CodeUnavailable, "this engine was built without sandboxes: no command runs").WithRetryable(false)
	}
	return e.d.Sandbox.Choose(e.policy.Sandbox)
}

// branch is the branch the workspace works on: the one it was given, else
// the one git says the tree is on.
func (e *Engine) branch(ctx context.Context) string {
	if e.d.Branch != "" {
		return e.d.Branch
	}
	if g, err := e.GitOrRefusal(); err == nil {
		if st, err := g.Status(ctx, e.root); err == nil {
			return st.Branch
		}
	}
	return ""
}

// Standing is where the workspace stands: its branch, its head, whether the
// tree is dirty, and the sandbox its commands will run under or why none
// will run. It is what an embedder answers an open with, beside what its
// own record holds.
type Standing struct {
	Branch string `json:"branch"`
	Head   string `json:"head"`
	Dirty  bool   `json:"dirty"`
	Local  bool   `json:"local,omitempty"`
	// hosted sandbox is the strategy's name; SandboxError, when there is none, why.
	Sandbox      string `json:"sandbox,omitempty"`
	SandboxError string `json:"sandbox_error,omitempty"`
}

// Standing answers where the workspace stands.
func (e *Engine) Standing(ctx context.Context) (Standing, error) {
	if e.isClosed() {
		return Standing{}, errClosed()
	}
	g, err := e.GitOrRefusal()
	if err != nil {
		return Standing{}, err
	}
	st, err := g.Status(ctx, e.root)
	if err != nil {
		return Standing{}, err
	}
	out := Standing{Branch: st.Branch, Head: st.Head, Dirty: st.Dirty(), Local: e.d.Local}
	if e.d.Branch != "" {
		out.Branch = e.d.Branch
	}
	if s, err := e.Strategy(); err != nil {
		out.SandboxError = fault.As(err).Reason
	} else {
		out.Sandbox = s.Name()
	}
	return out, nil
}

// Checkpoint commits the workspace's dirty tree, for reason, and answers the
// encoded reply: the commit, or that the tree is clean. It is an operation
// an embedder asks for, never one the engine decides: Close makes none.
func (e *Engine) Checkpoint(ctx context.Context, reason string) (json.RawMessage, error) {
	if e.isClosed() {
		return Encode(Refusal(errClosed()))
	}
	g, err := e.GitOrRefusal()
	if err != nil {
		return Encode(Refusal(err))
	}
	if reason == "" {
		reason = "a checkpoint"
	}
	cp, err := g.Checkpoint(ctx, e.root, e.d.Author, reason)
	if err != nil {
		return Encode(Refusal(err))
	}
	// the protected paths left out are said every time, an empty list when
	// there are none, so that an embedder records them as a fact; the paths
	// the owner hides are counted and never named; the tree is still dirty
	// by them, and only_left_out says that is all its dirt
	left := map[string]any{"left_out": cp.LeftOut, "left_out_hidden": cp.LeftOutHidden, "left_out_total": cp.LeftOutTotal, "only_left_out": cp.OnlyLeftOut}
	leftText := ""
	if cp.LeftOutTotal > 0 {
		leftText = fmt.Sprintf("; %d protected or hidden path(s) were left out, in the tree and uncommitted, as the workspace's owner's to change%s", cp.LeftOutTotal, leftNames(cp))
	}
	if cp.Hash == "" {
		result := map[string]any{"text": "the tree is clean: no checkpoint"}
		if cp.LeftOutTotal > 0 {
			result["text"] = "no checkpoint: nothing but protected or hidden paths is changed" + leftText
		}
		for k, v := range left {
			result[k] = v
		}
		return Encode(Reply{Result: mustJSON(result), State: StateDelta{Dirty: Yes(cp.LeftOutTotal > 0)}}, nil)
	}
	body := map[string]any{"hash": cp.Hash, "reason": reason, "branch": e.branch(ctx)}
	for k, v := range left {
		body[k] = v
	}
	result := map[string]any{"text": "checkpoint " + short(cp.Hash) + leftText}
	for k, v := range body {
		result[k] = v
	}
	return Encode(Reply{Result: mustJSON(result), Fact: &Fact{Kind: FactCheckpoint, Body: mustJSON(body)}, State: StateDelta{Head: cp.Hash, Dirty: Yes(cp.LeftOutTotal > 0)}}, nil)
}

// leftNames are the paths a checkpoint left out, as its text names them: the
// protected ones by name, and the ones the owner hides only as a count.
func leftNames(cp gitws.Checkpointed) string {
	var names []string
	for _, c := range cp.LeftOut {
		names = append(names, c.Path+" ("+c.Change+")")
	}
	if more := cp.LeftOutTotal - cp.LeftOutHidden - len(cp.LeftOut); more > 0 {
		names = append(names, fmt.Sprintf("and %d more protected", more))
	}
	if cp.LeftOutHidden > 0 {
		names = append(names, fmt.Sprintf("and %d hidden path(s) the owner's policy keeps from every tool", cp.LeftOutHidden))
	}
	if len(names) == 0 {
		return ""
	}
	return ": " + strings.Join(names, ", ")
}

func listOrNone(xs []string) string {
	if len(xs) == 0 {
		return "none"
	}
	return strings.Join(xs, ", ")
}

// Operations are the engine's operations, in the order a caller offers
// them.
func Operations() []string {
	return []string{OpRead, OpWrite, OpEdit, OpPatch, OpList, OpOutline, OpGlob, OpGrep, OpShell, OpProcess, OpStatus, OpDiff, OpLog, OpCommit, OpCheckout, OpPush}
}
