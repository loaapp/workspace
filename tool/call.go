package tool

import (
	"context"
	"fmt"
	"sync"
)

// The keys of a call's `_meta` and its result's that the tool layer reads
// and writes (docs/workspace-1.md §3.7).
const (
	// MetaCall is where a caller puts an id of its own choosing for a call.
	MetaCall = "run.loa.workspace/call"
	// MetaRepeated marks the answer to a call whose id was seen before.
	MetaRepeated = "run.loa.workspace/repeated"
)

// MaxCallID is the longest id a caller may give a call.
const MaxCallID = 128

// Call is what is known of one call beside its arguments: what the caller
// put in its `_meta`, and the ways the call's handler speaks to the
// transport that carries it. A transport makes one for each call and puts
// it in the handler's context (WithCall); a handler reads it with CallOf.
type Call struct {
	// ID is the id the caller gave the call, "" when it gave none. A tool
	// that changes something does nothing twice for one id (§3.7).
	ID string
	// Meta is the call's `_meta` as the caller sent it, the id included. A
	// handler reads it and does not change it.
	Meta map[string]any
	// Progress tells the caller that the call is still at work, with one
	// plain sentence. Nil when the caller asked for no progress (§3.9).
	Progress func(message string)

	mu       sync.Mutex
	repeated bool
	// credential is what the caller supplied with the call
	// (MetaCredential), taken out of Meta at the door so that nothing that
	// logs, hashes, records or repeats Meta can see it. A pointer, so that
	// printing a call prints no token.
	credential *CallerCredential
	// env is what the caller supplied for this call alone (MetaEnv), taken
	// out of Meta at the door as the credential is, behind a pointer and a
	// type that prints and marshals no value.
	env *callEnv
}

type callKey struct{}

// WithCall puts a call in a context for its handler.
func WithCall(ctx context.Context, c *Call) context.Context {
	return context.WithValue(ctx, callKey{}, c)
}

// CallOf is the call a handler runs for. It is never nil: a handler called
// with none (a caller in process that made no Call) gets an empty one.
func CallOf(ctx context.Context) *Call {
	if c, ok := ctx.Value(callKey{}).(*Call); ok && c != nil {
		return c
	}
	return &Call{}
}

// NewCall makes a call from the `_meta` a caller sent. An id that is not a
// string, or is longer than MaxCallID, is refused: a caller that names one
// means it to be honoured, and one that cannot be is said, not dropped.
func NewCall(tool string, meta map[string]any) (*Call, *Refusal) {
	c := &Call{Meta: meta}
	// a credential is moved out of the call's `_meta`, whatever else is
	// wrong with the call: nothing downstream sees it there
	if raw, has := meta[MetaCredential]; has {
		delete(meta, MetaCredential)
		cred, ref := parseCredential(tool, raw)
		if ref != nil {
			return nil, ref
		}
		c.credential = cred
	}
	if raw, has := meta[MetaEnv]; has {
		delete(meta, MetaEnv)
		env, ref := parseEnv(tool, raw)
		if ref != nil {
			return nil, ref
		}
		c.env = env
	}
	v, has := meta[MetaCall]
	if !has || v == nil {
		return c, nil
	}
	id, ok := v.(string)
	if !ok || id == "" || len(id) > MaxCallID {
		return nil, &Refusal{
			Code:    "req.invalid.params",
			Reason:  fmt.Sprintf("the call's id (`_meta`, %s) is not a string of 1 to %d characters", MetaCall, MaxCallID),
			Now:     "nothing was done",
			Next:    fmt.Sprintf("call %s again with an id that is one, or with none", tool),
			Retry:   RetryNo,
			Details: map[string]any{"field": "_meta." + MetaCall},
		}
	}
	c.ID = id
	return c, nil
}

// Repeat marks the call's answer as the answer to an earlier call of the
// same id: nothing was done this time. The transport says so in the
// result's `_meta`.
func (c *Call) Repeat() {
	c.mu.Lock()
	c.repeated = true
	c.mu.Unlock()
}

// Repeated says the handler marked the answer as a repeat.
func (c *Call) Repeated() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.repeated
}

// Tell sends the caller a sentence of progress, when it asked for progress.
func (c *Call) Tell(message string) {
	if c.Progress != nil {
		c.Progress(message)
	}
}
