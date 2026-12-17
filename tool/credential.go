package tool

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
)

// MetaCredential is the key of a call's `_meta` that carries a git
// credential the caller supplies with the call (docs/workspace-1.md §3.7):
// an object `{remote, token, operations, expires_at}`. It rides beside a
// tool call and is in no tool's arguments.
const MetaCredential = "run.loa.workspace/credential"

// CredentialField is the name a refusal gives the key, and, with a part's
// name after a dot, a part of it.
const CredentialField = "_meta." + MetaCredential

// The most a part of a credential may be.
const (
	maxCredentialToken  = 4 << 10
	maxCredentialRemote = 2 << 10
)

// credentialParts are the parts of the object, and no others.
var credentialParts = []string{"remote", "token", "operations", "expires_at"}

// CredentialOperations are the operations a credential may be offered for:
// the two gated git tools (docs/workspace-1.md §6.5), by name.
func CredentialOperations() []string { return []string{"git_fetch", "git_push"} }

// CallerCredential is a git credential the caller supplied with one call: a
// bare token for one remote, for the operations it lists, good until
// ExpiresAt. It prints and marshals without its token, so that nothing that
// logs or records it can hold the token by mistake; a handler that is
// allowed to use it reads Token.
type CallerCredential struct {
	// Remote is the URL the token is for.
	Remote string
	// Token is the bare token, sent to git as x-access-token's password.
	Token string
	// Operations is a non-empty subset of CredentialOperations.
	Operations []string
	// ExpiresAt is when the token ends, as the caller says.
	ExpiresAt time.Time
}

func (c CallerCredential) String() string {
	return fmt.Sprintf("a credential for %s until %s", c.Remote, c.ExpiresAt.UTC().Format(time.RFC3339))
}

// GoString is String: %#v prints no token either.
func (c CallerCredential) GoString() string { return c.String() }

// MarshalJSON writes everything but the token.
func (c CallerCredential) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		Remote     string    `json:"remote"`
		Operations []string  `json:"operations"`
		ExpiresAt  time.Time `json:"expires_at"`
	}{c.Remote, c.Operations, c.ExpiresAt})
}

// credentialRefusal is the refusal of a credential that is not well formed:
// it names the part, never what it held.
func credentialRefusal(tool, part, reason string) *Refusal {
	field := CredentialField
	if part != "" {
		field += "." + part
	}
	return &Refusal{
		Code:    "req.invalid.params",
		Reason:  reason,
		Now:     "nothing was done",
		Next:    fmt.Sprintf("call %s again with `%s` in `_meta` as an object {remote, token, operations, expires_at} that fits, or without it", tool, MetaCredential),
		Retry:   RetryNo,
		Details: map[string]any{"field": field},
	}
}

// parseCredential reads what a caller put under MetaCredential.
func parseCredential(tool string, v any) (*CallerCredential, *Refusal) {
	obj, ok := v.(map[string]any)
	if !ok {
		return nil, credentialRefusal(tool, "", fmt.Sprintf("the call's credential (`_meta`, %s) is not an object {remote, token, operations, expires_at}", MetaCredential))
	}
	for k := range obj {
		if !slices.Contains(credentialParts, k) {
			return nil, credentialRefusal(tool, "", fmt.Sprintf("the call's credential (`_meta`, %s) has a part this contract does not name; its parts are %s", MetaCredential, strings.Join(credentialParts, ", ")))
		}
	}
	text := func(part string, most int) (string, *Refusal) {
		raw, has := obj[part]
		s, isText := raw.(string)
		switch {
		case !has:
			return "", credentialRefusal(tool, part, fmt.Sprintf("the call's credential has no `%s`", part))
		case !isText || s == "":
			return "", credentialRefusal(tool, part, fmt.Sprintf("the credential's `%s` is not a string of at least one character", part))
		case len(s) > most:
			return "", credentialRefusal(tool, part, fmt.Sprintf("the credential's `%s` is longer than %d bytes", part, most))
		}
		for _, r := range s {
			// by Unicode's definition, not a trim: what git is given is what was sent
			if r < 0x21 || unicode.IsSpace(r) || unicode.IsControl(r) {
				return "", credentialRefusal(tool, part, fmt.Sprintf("the credential's `%s` has a space or a control character in it", part))
			}
		}
		return s, nil
	}
	c := &CallerCredential{}
	var ref *Refusal
	if c.Remote, ref = text("remote", maxCredentialRemote); ref != nil {
		return nil, ref
	}
	if c.Token, ref = text("token", maxCredentialToken); ref != nil {
		return nil, ref
	}
	if strings.Contains(c.Token, ":") {
		return nil, credentialRefusal(tool, "token", "the credential's `token` is a bare token: no user, and no colon")
	}
	list, isList := obj["operations"].([]any)
	if _, has := obj["operations"]; !has {
		return nil, credentialRefusal(tool, "operations", "the call's credential has no `operations`")
	}
	if !isList || len(list) == 0 {
		return nil, credentialRefusal(tool, "operations", fmt.Sprintf("the credential's `operations` is not a list of at least one of %s", strings.Join(CredentialOperations(), ", ")))
	}
	for _, o := range list {
		op, isText := o.(string)
		if !isText || !slices.Contains(CredentialOperations(), op) {
			return nil, credentialRefusal(tool, "operations", fmt.Sprintf("the credential's `operations` names only %s", strings.Join(CredentialOperations(), " and ")))
		}
		if !slices.Contains(c.Operations, op) {
			c.Operations = append(c.Operations, op)
		}
	}
	when, ref := text("expires_at", 64)
	if ref != nil {
		return nil, ref
	}
	at, err := time.Parse(time.RFC3339, when)
	if err != nil {
		return nil, credentialRefusal(tool, "expires_at", "the credential's `expires_at` is not a time in RFC 3339, such as 2026-12-15T10:00:00Z")
	}
	c.ExpiresAt = at
	return c, nil
}

// CallerCredential is what the caller supplied with this call, and whether
// it supplied any. Only a handler of a tool that takes one asks (the
// registry refuses the key on every other); what it reads is the call's own
// and ends with it (Release).
func (c *Call) CallerCredential() (CallerCredential, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.credential == nil {
		return CallerCredential{}, false
	}
	return *c.credential, true
}

// Release drops what the call holds of a credential. The transport calls it
// when the call ends, whatever its outcome; a call whose handler is still
// at work on a goroutine of its own has none by then.
func (c *Call) Release() {
	c.mu.Lock()
	c.credential = nil
	if c.env != nil {
		clear(c.env.vars)
	}
	c.env = nil
	c.mu.Unlock()
}
