// Package apperr defines the error every module returns for an expected failure:
// one the client caused or a business rule refused. Each module lists its own in
// errors.go:
//
//	var ErrHandleTaken = apperr.Conflict("handle_taken", "That handle is taken.")
//
// It says what went wrong, not which HTTP status to send; httpx decides that.
// Any other error is unexpected, and the client sees only a generic message.
package apperr

import (
	"errors"
	"time"
)

// Kind is the category of a failure.
type Kind int

// The kinds. Internal is the zero value, so an Error built without a kind is
// treated as our fault and its message stays private.
const (
	KindInternal Kind = iota
	KindInvalid
	KindUnauthenticated
	KindForbidden
	KindNotFound
	KindConflict
	KindUnprocessable
	KindOutdated
	KindRateLimited
	KindUnavailable
)

// unavailableRetry is how long clients wait after a KindUnavailable error.
const unavailableRetry = 5 * time.Second

// Error is an expected failure. The client sees Code, Message and Details, never
// the cause. The With methods return copies, so shared errors never change.
type Error struct {
	Kind       Kind
	Code       string         // stable snake_case; the app branches on it
	Message    string         // plain English, safe to show
	Details    map[string]any // optional extra fields for the app
	RetryAfter time.Duration  // sent as Retry-After when set
	cause      error
}

// The error methods accept a nil *Error. Returned as an error it is not nil, a
// classic Go trap that must not crash whoever inspects it.

// Error returns the code, the message and the cause, for logs.
func (e *Error) Error() string {
	if e == nil {
		return "nil *apperr.Error returned as an error"
	}
	s := e.Code + ": " + e.Message
	if e.cause != nil {
		s += ": " + e.cause.Error()
	}
	return s
}

// Unwrap returns the cause.
func (e *Error) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.cause
}

// Is matches by code, so errors.Is(err, ErrHandleTaken) also finds copies made
// by the With methods.
func (e *Error) Is(target error) bool {
	t, ok := target.(*Error) //nolint:errorlint // errors.Is already walks the chain
	return ok && e != nil && t != nil && t.Code == e.Code
}

// WithDetails returns a copy that sends details to the client.
func (e *Error) WithDetails(details map[string]any) *Error {
	c := *e
	c.Details = details
	return &c
}

// WithCause returns a copy that keeps the cause for the logs.
func (e *Error) WithCause(cause error) *Error {
	c := *e
	c.cause = cause
	return &c
}

// As returns the Error in err's chain, if there is one. When it reports true, the
// Error is not nil.
func As(err error) (*Error, bool) {
	var e *Error
	ok := errors.As(err, &e)
	return e, ok && e != nil
}

// Invalid is a request that is malformed or has bad values.
func Invalid(code, message string) *Error { return newError(KindInvalid, code, message) }

// Unauthenticated is a missing, wrong or expired sign-in.
func Unauthenticated(code, message string) *Error {
	return newError(KindUnauthenticated, code, message)
}

// Forbidden is a known caller who may not do this.
func Forbidden(code, message string) *Error { return newError(KindForbidden, code, message) }

// NotFound is something that does not exist, or that the caller may not know
// exists. It always looks the same, so it cannot reveal a Hidden group.
func NotFound() *Error { return newError(KindNotFound, "not_found", "Not found.") }

// Conflict is a clash with the current state, such as a taken handle.
func Conflict(code, message string) *Error { return newError(KindConflict, code, message) }

// Unprocessable is a valid request that a business rule refuses.
func Unprocessable(code, message string) *Error { return newError(KindUnprocessable, code, message) }

// Outdated is an app too old to be served. It always looks the same, because the
// app shows its update screen for it.
func Outdated() *Error {
	return newError(KindOutdated, "app_update_required", "Update the app to continue.")
}

// RateLimited is a caller who must wait before trying again.
func RateLimited(retryAfter time.Duration) *Error {
	e := newError(KindRateLimited, "rate_limited", "Too many requests. Try again later.")
	e.RetryAfter = retryAfter
	return e
}

// Unavailable is a dependency, such as the database, that cannot be reached.
func Unavailable(code, message string) *Error {
	e := newError(KindUnavailable, code, message)
	e.RetryAfter = unavailableRetry
	return e
}

func newError(kind Kind, code, message string) *Error {
	return &Error{Kind: kind, Code: code, Message: message}
}
