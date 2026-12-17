// Package fault is the workspace engine's error: one type for every
// failure the engine and its packages report, in the shape every interface
// shows (the wire's envelope: a code, a reason, details, a retryable
// hint), with the cause wrapped.
//
// A code is hierarchical and dot-separated, and its first part is its
// kind, which an embedder maps to a status or an exit code: req (the
// caller can fix the request), auth, not_found, conflict, unavailable,
// limit, needs (something a layer in front can supply) and internal. Match
// by prefix (HasCode), never by string comparison.
//
// It imports nothing but the standard library. An embedder with an error
// type of its own (Arbor's domain.Error) crosses into the engine and back
// by the envelope's four methods (EnvelopeCode, EnvelopeReason,
// EnvelopeRetryable, EnvelopeDetails), which both types have: As reads any
// error in a chain that has them, so neither package imports the other.
package fault

import (
	"errors"
	"fmt"
	"strings"
)

// Well-known codes.
const (
	CodeInvalidParams = "req.invalid.params"
	CodeInternal      = "internal"
	CodeUnavailable   = "unavailable"
	// CodeLimitBudget is a budget spent: never retryable.
	CodeLimitBudget = "limit.budget"
)

// Detail is one item of supporting information on an Error. A validation
// detail carries Field, so a client can put it back on a form; Value names
// what the field held when that is the point of the detail.
type Detail struct {
	Field   string `json:"field,omitempty"`
	Code    string `json:"code,omitempty"`
	Message string `json:"message"`
	Value   string `json:"value,omitempty"`
}

// FieldDetail builds a validation Detail bound to a field.
func FieldDetail(field, code, message string) Detail {
	return Detail{Field: field, Code: code, Message: message}
}

// Error is the engine's failure.
type Error struct {
	Code      string
	Reason    string
	Details   []Detail
	Retryable bool
	Cause     error
}

func (e *Error) Error() string {
	if e.Cause != nil {
		return fmt.Sprintf("%s: %s: %v", e.Code, e.Reason, e.Cause)
	}
	return fmt.Sprintf("%s: %s", e.Code, e.Reason)
}

func (e *Error) Unwrap() error { return e.Cause }

// WithDetails returns a copy carrying additional details.
func (e *Error) WithDetails(d ...Detail) *Error {
	c := *e
	c.Details = append(append([]Detail(nil), e.Details...), d...)
	return &c
}

// WithRetryable returns a copy with the retryable hint set.
func (e *Error) WithRetryable(r bool) *Error {
	c := *e
	c.Retryable = r
	return &c
}

// WithCause returns a copy wrapping cause.
func (e *Error) WithCause(cause error) *Error {
	c := *e
	c.Cause = cause
	return &c
}

// New builds an Error with an explicit code.
func New(code, reason string) *Error { return &Error{Code: code, Reason: reason} }

// Invalid reports a request the caller can fix.
func Invalid(reason string, details ...Detail) *Error {
	return &Error{Code: CodeInvalidParams, Reason: reason, Details: details}
}

// NotFound reports a missing thing; the code is "not_found.<entity>".
func NotFound(entity, id string) *Error {
	return &Error{Code: "not_found." + entity, Reason: fmt.Sprintf("%s %q not found", entity, id)}
}

// Conflict reports a conflict of state. Conflicts are retryable by default,
// since the caller usually reads again and tries again.
func Conflict(code, reason string) *Error {
	return &Error{Code: code, Reason: reason, Retryable: true}
}

// Internal reports a failure the caller cannot fix.
func Internal(reason string, cause error) *Error {
	return &Error{Code: CodeInternal, Reason: reason, Cause: cause}
}

// Unavailable reports something the engine depends on that could not be
// reached; retryable by default.
func Unavailable(reason string, cause error) *Error {
	return &Error{Code: CodeUnavailable, Reason: reason, Cause: cause, Retryable: true}
}

// EnvelopeCode is the error's code.
func (e *Error) EnvelopeCode() string { return e.Code }

// EnvelopeReason is the error's reason.
func (e *Error) EnvelopeReason() string { return e.Reason }

// EnvelopeRetryable is the error's retryable hint.
func (e *Error) EnvelopeRetryable() bool { return e.Retryable }

// EnvelopeDetails are the error's details, each as its field, code,
// message and value.
func (e *Error) EnvelopeDetails() [][4]string {
	if len(e.Details) == 0 {
		return nil
	}
	out := make([][4]string, len(e.Details))
	for i, d := range e.Details {
		out[i] = [4]string{d.Field, d.Code, d.Message, d.Value}
	}
	return out
}

// envelope is an error that carries the envelope by method.
type envelope interface {
	error
	EnvelopeCode() string
	EnvelopeReason() string
	EnvelopeRetryable() bool
	EnvelopeDetails() [][4]string
}

// As extracts the *Error from an error chain, or nil: the outermost error
// in it that carries the envelope. One that is an embedder's is read into
// an *Error with its code, reason, retryable hint and details, and its
// cause still wrapped; one with no code is read as internal.
//
// The result is a reading: for an embedder's error it is a fresh *Error,
// not a pointer into the chain, so a caller must not change it in place
// (the With… methods copy).
func As(err error) *Error {
	var env envelope
	if !errors.As(err, &env) {
		return nil
	}
	if fe, ok := env.(*Error); ok {
		return fe
	}
	fe := &Error{Code: env.EnvelopeCode(), Reason: env.EnvelopeReason(), Retryable: env.EnvelopeRetryable(), Cause: errors.Unwrap(env)}
	if fe.Code == "" {
		fe.Code = CodeInternal
	}
	for _, d := range env.EnvelopeDetails() {
		fe.Details = append(fe.Details, Detail{Field: d[0], Code: d[1], Message: d[2], Value: d[3]})
	}
	return fe
}

// CodeOf returns the error's code, "internal" for an error that carries no
// envelope, and "" for nil.
func CodeOf(err error) string {
	if err == nil {
		return ""
	}
	if fe := As(err); fe != nil {
		return fe.Code
	}
	return CodeInternal
}

// HasCode reports whether the error's code equals prefix or begins with
// prefix followed by a dot. Matching is by segment, never by substring.
func HasCode(err error, prefix string) bool {
	code := CodeOf(err)
	return code == prefix || strings.HasPrefix(code, prefix+".")
}

// IsRetryable reports the retryable hint; an error that carries no
// envelope is not retryable.
func IsRetryable(err error) bool {
	if fe := As(err); fe != nil {
		return fe.Retryable
	}
	return false
}
