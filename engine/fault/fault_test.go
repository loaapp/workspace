package fault_test

import (
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/loaapp/workspace/engine/fault"
)

func TestAnErrorCarriesItsCodeReasonAndDetails(t *testing.T) {
	err := fault.Invalid("the path leaves the root", fault.FieldDetail("path", "outside_root", "resolves outside it"))
	fe := fault.As(fmt.Errorf("read: %w", err))
	require.NotNil(t, fe)
	assert.Equal(t, fault.CodeInvalidParams, fe.Code)
	assert.Equal(t, "the path leaves the root", fe.Reason)
	assert.Equal(t, []fault.Detail{{Field: "path", Code: "outside_root", Message: "resolves outside it"}}, fe.Details)
	assert.False(t, fe.Retryable)
	assert.Equal(t, "req.invalid.params: the path leaves the root", err.Error())
}

func TestHasCodeMatchesBySegment(t *testing.T) {
	err := fault.NotFound("file", "a.go")
	assert.Equal(t, "not_found.file", fault.CodeOf(err))
	assert.True(t, fault.HasCode(err, "not_found"))
	assert.True(t, fault.HasCode(err, "not_found.file"))
	assert.False(t, fault.HasCode(err, "not_"), "by segment, never by substring")
	assert.Equal(t, "", fault.CodeOf(nil))
	assert.Equal(t, fault.CodeInternal, fault.CodeOf(errors.New("plain")))
	assert.False(t, fault.IsRetryable(errors.New("plain")))
}

func TestTheConstructorsHints(t *testing.T) {
	assert.True(t, fault.IsRetryable(fault.Conflict("conflict.busy", "another change holds the lock")))
	assert.True(t, fault.IsRetryable(fault.Unavailable("the store", nil)))
	assert.False(t, fault.IsRetryable(fault.Internal("a bug", nil)))
	assert.False(t, fault.IsRetryable(fault.New("unavailable.git", "git is not installed")))
	assert.False(t, fault.IsRetryable(fault.Conflict("conflict.closed", "ended").WithRetryable(false)))
	root := errors.New("disk")
	assert.ErrorIs(t, fault.Unavailable("the store", root), root)
	assert.ErrorIs(t, fault.New("internal.git", "git failed").WithCause(root), root)
}

// foreign is an embedder's error: a type of its own that carries the
// envelope by the four methods and names nothing of this package's.
type foreign struct {
	code, reason string
	retryable    bool
	details      [][4]string
	cause        error
}

func (e *foreign) Error() string                { return "theirs " + e.code + ": " + e.reason }
func (e *foreign) Unwrap() error                { return e.cause }
func (e *foreign) EnvelopeCode() string         { return e.code }
func (e *foreign) EnvelopeReason() string       { return e.reason }
func (e *foreign) EnvelopeRetryable() bool      { return e.retryable }
func (e *foreign) EnvelopeDetails() [][4]string { return e.details }

// An embedder's error crosses into the engine intact: one that carries the
// envelope is read by As with its code, reason, retryable hint and details,
// its cause still wrapped. Neither package imports the other.
func TestAnEmbeddersErrorIsRead(t *testing.T) {
	root := errors.New("connection refused")
	theirs := &foreign{code: "unavailable", reason: "the secret plane", retryable: true, cause: root,
		details: [][4]string{{"ref", "unresolved", "no such secret", "secret:gh_token"}, {"", "", "set it first", ""}}}
	err := fmt.Errorf("resolve: %w", theirs)

	fe := fault.As(err)
	require.NotNil(t, fe)
	assert.Equal(t, "unavailable", fe.Code)
	assert.Equal(t, "the secret plane", fe.Reason)
	assert.True(t, fe.Retryable)
	assert.Equal(t, []fault.Detail{
		{Field: "ref", Code: "unresolved", Message: "no such secret", Value: "secret:gh_token"},
		{Message: "set it first"},
	}, fe.Details)
	assert.ErrorIs(t, fe, root, "the cause stays wrapped")
	assert.True(t, fault.HasCode(err, "unavailable"))
	assert.True(t, fault.IsRetryable(err))
}

// The outermost envelope in a chain is the one read, whichever package
// made it.
func TestTheOutermostEnvelopeIsRead(t *testing.T) {
	inner := &foreign{code: "not_found.secret", reason: "no such secret"}
	outer := fault.New("unavailable.coding_credential", "the repository's credential does not resolve").WithCause(inner)
	assert.Same(t, outer, fault.As(fmt.Errorf("open: %w", outer)))

	wraps := &foreign{code: "conflict.held", reason: "held", cause: fault.NotFound("file", "a.go")}
	assert.Equal(t, "conflict.held", fault.CodeOf(wraps))
}

// An error carries the envelope itself, by the same four methods, so an
// embedder reads one without this package's type.
func TestAnErrorCarriesTheEnvelope(t *testing.T) {
	var carrier interface {
		EnvelopeCode() string
		EnvelopeReason() string
		EnvelopeRetryable() bool
		EnvelopeDetails() [][4]string
	} = fault.Conflict("conflict.git", "the push was refused").WithDetails(
		fault.Detail{Field: "remote", Code: "refused", Message: "non-fast-forward", Value: "origin"})
	assert.Equal(t, "conflict.git", carrier.EnvelopeCode())
	assert.Equal(t, "the push was refused", carrier.EnvelopeReason())
	assert.True(t, carrier.EnvelopeRetryable())
	assert.Equal(t, [][4]string{{"remote", "refused", "non-fast-forward", "origin"}}, carrier.EnvelopeDetails())
}

// An embedder's error that carries the envelope with no code is read as
// internal, its reason and cause kept.
func TestAnEmbeddersErrorWithNoCodeIsInternal(t *testing.T) {
	root := errors.New("nil map")
	err := fmt.Errorf("op: %w", &foreign{reason: "built without a code", cause: root})
	fe := fault.As(err)
	require.NotNil(t, fe)
	assert.Equal(t, fault.CodeInternal, fe.Code)
	assert.Equal(t, "built without a code", fe.Reason)
	assert.ErrorIs(t, fe, root)
	assert.True(t, fault.HasCode(err, "internal"))
}
