package daemon

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/loaapp/workspace/engine"
	"github.com/loaapp/workspace/engine/fault"
	"github.com/loaapp/workspace/engine/gitws"
	"github.com/loaapp/workspace/tool"
)

// A credential the caller supplies with the call (docs/decisions/caller-credential.md):
// the call's `_meta` carries it (the tool layer takes it out at the door, and
// only git_fetch and git_push may be given one), this file judges it, and git
// is given its token down the pipe only when the remote asks. The daemon holds
// nothing between two calls and never calls out for a token.

// callerPart is the field a refusal names for a part of the credential.
func callerPart(part string) string { return tool.CredentialField + "." + part }

// callerRefusal is a credential that is not for this call, saying which part
// and what would fit, and never what the credential held.
func callerRefusal(part, kind, reason, mustBe string) error {
	return fault.New(gitws.CodeCallerCredentialInvalid, reason).WithRetryable(false).
		WithDetails(fault.Detail{Field: callerPart(part), Code: kind, Message: mustBe})
}

// callerMaxLife is the longest a caller's credential may have left.
func (d *Daemon) callerMaxLife() time.Duration {
	if m := d.cfg.Git.CallerCredentialMaxLife; m > 0 {
		return m
	}
	return DefaultCallerCredentialMaxLife
}

// spoken is a duration as an owner writes one: 2h, 30m, 1h30m.
func spoken(d time.Duration) string {
	s := d.String()
	s = strings.TrimSuffix(s, "0s")
	if strings.HasSuffix(s, "m") && strings.HasSuffix(strings.TrimSuffix(s, "m"), "h0") {
		s = strings.TrimSuffix(strings.TrimSuffix(s, "m"), "0")
	}
	return s
}

// checkCaller judges a credential the call carries against this workspace:
// the remote it names, the operation that asks, whether it has ended and how
// far off its end is. It reads nothing of the credential's token, and the
// errors it makes hold nothing of the call.
func (d *Daemon) checkCaller(ctx context.Context, r *engine.Remote, cred tool.CallerCredential) error {
	op := gitws.OperationOf(ctx)
	switch {
	case cred.Remote != r.URL:
		return callerRefusal("remote", "remote",
			"the credential on the call is for a remote other than this workspace's, and is not sent to it",
			"this workspace's remote is "+r.URL)
	case !slices.Contains(cred.Operations, op):
		return callerRefusal("operations", "operation",
			fmt.Sprintf("the credential on the call does not list %s among its operations", op),
			"operations that include "+op)
	}
	now := d.deps.Clock.Now()
	if !cred.ExpiresAt.After(now) {
		return fault.New(gitws.CodeCallerCredentialExpired,
			fmt.Sprintf("the credential on the call ended at %s, and it is now %s", cred.ExpiresAt.UTC().Format(time.RFC3339), now.UTC().Format(time.RFC3339))).
			WithRetryable(true).WithDetails(fault.Detail{Field: callerPart("expires_at"), Code: "expired", Message: "an expires_at after " + now.UTC().Format(time.RFC3339)})
	}
	if most := d.callerMaxLife(); cred.ExpiresAt.Sub(now) > most {
		return callerRefusal("expires_at", "too_long",
			fmt.Sprintf("the credential on the call lasts until %s, and this workspace takes none that lasts more than %s", cred.ExpiresAt.UTC().Format(time.RFC3339), spoken(most)),
			"an expires_at within "+spoken(most)+" of now ("+now.UTC().Format(time.RFC3339)+")")
	}
	return nil
}

// notTaken is a credential that came to a workspace that takes none.
func notTaken() error {
	return fault.New(gitws.CodeCallerCredentialInvalid,
		"this workspace takes no credential with a call: git.caller_credential is not set in its configuration").WithRetryable(false).
		WithDetails(fault.Detail{Field: tool.CredentialField, Code: "not_taken", Message: "a call with no " + tool.MetaCredential})
}

// beforeCaller is the check made before every gated operation, ahead of any
// git: a credential the call carries is judged whether or not the remote
// would ask for it, so that one that is wrong is refused at once.
func (d *Daemon) beforeCaller(r *engine.Remote) func(context.Context) error {
	return func(ctx context.Context) error {
		cred, supplied := tool.CallOf(ctx).CallerCredential()
		switch {
		case !supplied:
			return nil
		case !d.cfg.Git.CallerCredential:
			return notTaken()
		}
		return d.checkCaller(ctx, r, cred)
	}
}

// callerCredential is the Remote's Credential in this mode: asked only
// when git asks, it answers the token the call carries, judged once more
// for the operation that asks. It is the func seam of
// docs/decisions/secrets.md §3: where that page's Source.Secret(ctx, Need)
// is built, this becomes its adapter, with the Need for this remote and
// gitws.OperationOf(ctx), and the answer's token.
func (d *Daemon) callerCredential(r *engine.Remote) func(context.Context) (string, error) {
	return func(ctx context.Context) (string, error) {
		cred, supplied := tool.CallOf(ctx).CallerCredential()
		if !supplied {
			return "", fault.New(gitws.CodeCallerCredentialMissing, "the remote asked for a credential, and the call carried none").WithRetryable(false)
		}
		if err := d.checkCaller(ctx, r, cred); err != nil {
			return "", err
		}
		return cred.Token, nil
	}
}
