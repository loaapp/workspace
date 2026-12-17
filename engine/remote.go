package engine

import (
	"context"

	"github.com/loaapp/workspace/engine/fault"
	"github.com/loaapp/workspace/engine/gitws"
)

// The gated git operations (docs/decisions/git-credential.md): a fetch and
// a push that talk to the one remote the embedder named, with a credential
// no command and no caller holds. They are apart from the push of Do
// (OpPush), which pushes a placed workspace's branch to the remote its
// clone names.

// Remote is the one remote the gated operations talk to.
type Remote struct {
	// URL is the remote: https, with no user in it. It is the embedder's
	// word, never read from the repository.
	URL string
	// Credential answers the credential for one operation, when the remote
	// asks for one: a token, or user:token. It is called at most once for
	// an operation and what it answers is kept by nothing. Nil: there is
	// none, and only what the remote gives anyone is fetched.
	Credential func(ctx context.Context) (string, error)
	// Push says the branch the tree is on may be pushed. It needs a
	// Credential.
	Push bool
	// Caller says the credential is the caller's: it comes with each call,
	// and Credential answers from the call's context. The workspace holds
	// none of its own, and the tools' descriptions say so. It is a fact the
	// embedder states; nothing of it changes how the engine runs git.
	Caller bool
	// Check, when set, judges what the call carries before anything is run
	// or recalled: an embedder that takes a credential with the call
	// refuses a wrong one here, with an error that has a code of its own
	// (fault.As), which is the refusal. The context says the operation
	// (gitws.OperationOf). Before runs after it.
	Check func(ctx context.Context) error
	// Before, when set, is called before each gated operation, and an
	// error from it refuses the operation with what the error says
	// (CodeRemoteNotReady), unless the error has a code of its own
	// (fault.As), which is then the refusal. The context says the operation
	// (gitws.OperationOf). It is where an embedder that must show something
	// of the repository first, shows it, and checks what the call carries.
	Before func(ctx context.Context) error
	// Loopback lets URL be plain http on a loopback address. It is how a
	// test talks to a server of its own, and is no setting of an owner's:
	// an embedder never sets it from a configuration.
	Loopback bool
}

// CodeRemoteNotReady is a gated operation the embedder's Before refused.
const CodeRemoteNotReady = "conflict.git_remote_not_ready"

// CheckRemote asks the embedder's Check for the operation op, which a tool
// that answers a repeated call from memory asks first, so that a repeat is
// judged as the call it repeats was. Nil where there is none.
func (e *Engine) CheckRemote(ctx context.Context, op string) error {
	if e.RemoteURL() == "" || e.d.Remote.Check == nil {
		return nil
	}
	return e.d.Remote.Check(gitws.WithOperation(ctx, op))
}

// remoteReady asks the embedder's Check and Before, when there are any.
func (e *Engine) remoteReady(ctx context.Context) error {
	if c := e.d.Remote.Check; c != nil {
		if err := c(ctx); err != nil {
			return err
		}
	}
	if b := e.d.Remote.Before; b != nil {
		if err := b(ctx); err != nil {
			if fault.As(err) != nil {
				return err
			}
			return fault.New(CodeRemoteNotReady, err.Error()).WithRetryable(false)
		}
	}
	return nil
}

// CodeNoRemote is a gated operation on an engine that was given no remote,
// or a push on one that may not push.
const CodeNoRemote = "conflict.git_no_remote"

func (r *Remote) gitws() gitws.Remote {
	return gitws.Remote{URL: r.URL, PlainHTTP: r.Loopback, Credential: r.Credential}
}

// check says whether the remote is one an engine can be built with.
func (r *Remote) check() error {
	if err := r.gitws().Valid(); err != nil {
		return err
	}
	if r.Push && r.Credential == nil {
		return fault.Invalid("a remote that may be pushed to needs a credential", fault.FieldDetail("remote", "required", "a credential"))
	}
	return nil
}

// RemoteURL is the remote of the gated operations, "" when the engine was
// given none.
func (e *Engine) RemoteURL() string {
	if e.d.Remote == nil || e.d.Git == nil {
		return ""
	}
	return e.d.Remote.URL
}

// RemoteFromCaller says the credential for the remote is the caller's, sent
// with each call (Remote.Caller), and not one the workspace holds.
func (e *Engine) RemoteFromCaller() bool {
	return e.RemoteURL() != "" && e.d.Remote.Caller
}

// RemoteCredential says the engine has a way to a credential for its
// remote; MayPush that it may push to it.
func (e *Engine) RemoteCredential() bool { return e.RemoteURL() != "" && e.d.Remote.Credential != nil }

// MayPush says the engine may push the tree's branch to its remote.
func (e *Engine) MayPush() bool { return e.RemoteCredential() && e.d.Remote.Push }

// Fetch fetches the remote's branches into the repository's
// refs/remotes/origin. It moves no branch and touches no file.
func (e *Engine) Fetch(ctx context.Context) (gitws.Fetched, error) {
	if e.RemoteURL() == "" {
		return gitws.Fetched{}, fault.New(CodeNoRemote, "this workspace was given no remote to fetch from").WithRetryable(false)
	}
	g, err := e.GitOrRefusal()
	if err != nil {
		return gitws.Fetched{}, err
	}
	ctx = gitws.WithOperation(ctx, gitws.OperationFetch)
	if err := e.remoteReady(ctx); err != nil {
		return gitws.Fetched{}, err
	}
	return g.FetchFrom(ctx, e.root, e.d.Remote.gitws())
}

// PushBranch pushes the branch the tree is on to the branch of the same
// name on the remote, and nothing else. It never forces.
func (e *Engine) PushBranch(ctx context.Context) (gitws.Pushed, error) {
	if !e.MayPush() {
		return gitws.Pushed{}, fault.New(CodeNoRemote, "this workspace may not push: it was given no remote, no credential, or no leave to push").WithRetryable(false)
	}
	g, err := e.GitOrRefusal()
	if err != nil {
		return gitws.Pushed{}, err
	}
	ctx = gitws.WithOperation(ctx, gitws.OperationPush)
	if err := e.remoteReady(ctx); err != nil {
		return gitws.Pushed{}, err
	}
	return g.PushTo(ctx, e.root, e.d.Remote.gitws())
}

// PushBranchPlan is the plan of PushBranch (gitws.PushPlan): what it would
// send to the remote the embedder gave, read through the gated path with
// the remote's credential and judged as the push judges it, without
// pushing. It is refused where PushBranch is.
func (e *Engine) PushBranchPlan(ctx context.Context) (gitws.PushPlan, error) {
	if !e.MayPush() {
		return gitws.PushPlan{}, fault.New(CodeNoRemote, "this workspace may not push: it was given no remote, no credential, or no leave to push").WithRetryable(false)
	}
	g, err := e.GitOrRefusal()
	if err != nil {
		return gitws.PushPlan{}, err
	}
	ctx = gitws.WithOperation(ctx, gitws.OperationPush)
	if err := e.remoteReady(ctx); err != nil {
		return gitws.PushPlan{}, err
	}
	return g.PlanPushTo(ctx, e.root, e.d.Remote.gitws())
}
