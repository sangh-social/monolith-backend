package httpx

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/gofiber/fiber/v3"

	"github.com/sangh-social/monolith-backend/internal/platform/apperr"
	"github.com/sangh-social/monolith-backend/internal/platform/db"
	"github.com/sangh-social/monolith-backend/internal/platform/logging"
)

// errorResponse is the one shape every error has.
type errorResponse struct {
	Error errorBody `json:"error"`
}

type errorBody struct {
	Code      string         `json:"code"`
	Message   string         `json:"message"`
	Details   map[string]any `json:"details"` // null when empty
	RequestID string         `json:"request_id"`
}

// respond answers with err. A 5xx is logged here with its cause; a 4xx shows
// only in the request line.
func (o observer) respond(c fiber.Ctx, err error) error {
	e := expected(err)
	code := status(e.Kind)
	// A cancelled request has nobody waiting for it, so it is not a failure.
	if code >= http.StatusInternalServerError && !errors.Is(c.Context().Err(), context.Canceled) {
		o.logFailure(c, err, e.Code)
	}
	if e.RetryAfter > 0 {
		// Rounded up, so the client never comes back too early.
		seconds := int64((e.RetryAfter + time.Second - 1) / time.Second)
		c.Set(fiber.HeaderRetryAfter, strconv.FormatInt(seconds, 10))
	}
	return c.Status(code).JSON(errorResponse{errorBody{
		Code:      e.Code,
		Message:   e.Message,
		Details:   e.Details,
		RequestID: logging.RequestID(c.Context()),
	}})
}

// expected returns the error to show the client. Anything that is not a known
// failure becomes a generic internal error.
func expected(err error) *apperr.Error {
	if e, ok := apperr.As(err); ok && e.Kind != apperr.KindInternal {
		return e
	}
	// Here and not in each module, so none can forget it.
	if db.Unreachable(err) || errors.Is(err, context.DeadlineExceeded) {
		return apperr.Unavailable("service_unavailable", "Sangh is not available right now. Please try again.")
	}
	var fe *fiber.Error
	if errors.As(err, &fe) && fe.Code < http.StatusInternalServerError {
		return fromFiber(fe)
	}
	return &apperr.Error{Code: "internal", Message: "Something went wrong. Please try again."}
}

// fromFiber translates Fiber's own 4xx errors. Their text is dropped, because it
// can quote the request.
func fromFiber(fe *fiber.Error) *apperr.Error {
	switch fe.Code {
	case http.StatusNotFound, http.StatusMethodNotAllowed:
		return apperr.NotFound()
	case http.StatusRequestEntityTooLarge, http.StatusRequestHeaderFieldsTooLarge:
		return apperr.Invalid("invalid_input", "The request is too large.")
	default:
		return apperr.Invalid("invalid_input", "The request could not be read.")
	}
}

// unreadable is the answer to a request Fiber refused. That is always the
// client's side, even when Fiber suggests a 5xx, such as for a dropped connection.
func unreadable(err error) error {
	var fe *fiber.Error
	if errors.As(err, &fe) {
		return fromFiber(fe)
	}
	return fromFiber(fiber.ErrBadRequest)
}

func status(kind apperr.Kind) int {
	switch kind {
	case apperr.KindInvalid:
		return http.StatusBadRequest
	case apperr.KindUnauthenticated:
		return http.StatusUnauthorized
	case apperr.KindForbidden:
		return http.StatusForbidden
	case apperr.KindNotFound:
		return http.StatusNotFound
	case apperr.KindConflict:
		return http.StatusConflict
	case apperr.KindUnprocessable:
		return http.StatusUnprocessableEntity
	case apperr.KindOutdated:
		return http.StatusUpgradeRequired
	case apperr.KindRateLimited:
		return http.StatusTooManyRequests
	case apperr.KindUnavailable:
		return http.StatusServiceUnavailable
	case apperr.KindInternal:
		return http.StatusInternalServerError
	}
	return http.StatusInternalServerError
}
