// Package httpx is the HTTP side shared by every module: the Fiber app, request
// ids, request logs, the CloudFront, app version and API spec checks, and the error
// response.
package httpx

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"runtime/debug"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"

	"github.com/sangh-social/monolith-backend/internal/platform/clock"
	"github.com/sangh-social/monolith-backend/internal/platform/logging"
)

// HealthPath is the health check. Successful calls to it are not logged.
const HealthPath = "/healthz"

const (
	bodyLimit       = 1 << 20 // 1 MB; photos never pass through the API
	readTimeout     = 10 * time.Second
	writeTimeout    = 30 * time.Second
	idleTimeout     = time.Minute
	shutdownTimeout = 10 * time.Second

	headerRequestID  = "X-Request-Id"
	headerAppVersion = "X-App-Version"
	headerPlatform   = "X-Platform"
	maxLoggedHeader  = 32
)

// New returns a Fiber app that gives every request an id, turns errors and
// panics into the API's error response, and logs one line per request. A request's
// context ends after timeout, so waiting for the database cannot outlast it.
func New(log *slog.Logger, now clock.Clock, timeout time.Duration) *fiber.App {
	o := observer{log: log, now: now, timeout: timeout}
	app := fiber.New(fiber.Config{
		AppName:              "sangh",
		BodyLimit:            bodyLimit,
		ReadTimeout:          readTimeout,
		WriteTimeout:         writeTimeout,
		IdleTimeout:          idleTimeout,
		DisableFlashMessages: true,
		// Fiber normally reuses the memory behind strings such as c.Params once
		// the request ends. Copying them removes a whole class of bugs.
		Immutable:    true,
		ErrorHandler: o.refused,
	})
	app.Use(o.handle)
	return app
}

// Serve answers requests on ln until ctx ends, then lets running requests finish.
func Serve(ctx context.Context, app *fiber.App, ln net.Listener, log *slog.Logger) error {
	app.Hooks().OnPreShutdown(func() error {
		log.InfoContext(ctx, "shutting down")
		return nil
	})
	app.Hooks().OnPostShutdown(func(err error) error {
		if err != nil {
			log.WarnContext(ctx, "shutdown cut off running requests", "err", err)
		}
		return nil
	})
	log.InfoContext(ctx, "listening", "address", ln.Addr().String())
	err := app.Listener(ln, fiber.ListenConfig{
		GracefulContext:       ctx,
		ShutdownTimeout:       shutdownTimeout,
		DisableStartupMessage: true,
	})
	if err != nil {
		return fmt.Errorf("serve http: %w", err)
	}
	return nil
}

type observer struct {
	log     *slog.Logger
	now     clock.Clock
	timeout time.Duration
}

// handle wraps every other handler. It answers errors itself, so the log line
// below has the final status.
func (o observer) handle(c fiber.Ctx) error {
	// Fiber runs middleware for a request it refused (such as a body over the
	// limit) with the status already set, then calls the ErrorHandler. Leave
	// those to refused.
	if c.Response().StatusCode() != http.StatusOK {
		return nil
	}
	start := o.now()
	begin(c)
	ctx, cancel := context.WithTimeout(c.Context(), o.timeout)
	defer cancel()
	c.SetContext(ctx)
	if err := safely(c.Next); err != nil {
		// respond is guarded too: a panic outside safely stops the whole program.
		failed := safely(func() error { return o.respond(c, err) })
		if failed != nil {
			// Such as details that JSON cannot hold. Not %w for err, or its
			// details would be sent again.
			if err := o.respond(c, fmt.Errorf("answer with %q: %w", err.Error(), failed)); err != nil {
				return err
			}
		}
	}
	o.logRequest(c, start)
	return nil
}

// refused is Fiber's ErrorHandler. Errors from handlers never get here, only
// requests that Fiber could not read.
func (o observer) refused(c fiber.Ctx, err error) error {
	start := o.now()
	begin(c)
	if err := o.respond(c, unreadable(err)); err != nil {
		return err
	}
	o.logRequest(c, start)
	return nil
}

// begin sets the request id and the headers every response carries. The id is
// always ours: one sent by the client could be repeated or faked.
func begin(c fiber.Ctx) {
	id := newRequestID()
	c.SetContext(logging.WithRequestID(c.Context(), id))
	c.Set(headerRequestID, id)
	c.Set(fiber.HeaderCacheControl, "no-store")
	c.Set(fiber.HeaderXContentTypeOptions, "nosniff")
}

// newRequestID returns a UUIDv7, whose order follows time.
func newRequestID() string {
	return uuid.Must(uuid.NewV7()).String()
}

// panicError is a caught panic with the stack where it happened.
type panicError struct {
	value any
	stack []byte
}

func (e *panicError) Error() string { return fmt.Sprintf("panic: %v", e.value) }

// safely runs f and turns a panic into an error.
func safely(f func() error) (err error) {
	defer func() {
		if v := recover(); v != nil {
			err = &panicError{value: v, stack: debug.Stack()}
		}
	}()
	return f()
}

func (o observer) logRequest(c fiber.Ctx, start time.Time) {
	status := c.Response().StatusCode()
	if c.Path() == HealthPath && status < http.StatusBadRequest {
		return
	}
	// The route pattern, not the real path: /invites/{code} holds a live code.
	path := "unmatched"
	op, known := c.Locals(matched{}).(operation)
	if known {
		path = op.path // also when validation refused it, before the route ran
	} else if c.Matched() {
		path = c.FullPath()
	}
	attrs := []any{
		"method", c.Method(),
		"path", path,
		"status", status,
		"ms", o.now().Sub(start).Milliseconds(),
		"ip", clientIP(c),
	}
	if known {
		attrs = append(attrs, "operation", op.id)
	}
	if v := c.Get(headerAppVersion); v != "" {
		attrs = append(attrs, "app_version", shorten(v))
	}
	if v := c.Get(headerPlatform); v != "" {
		attrs = append(attrs, "platform", shorten(v))
	}
	o.log.InfoContext(c.Context(), "request", attrs...)
}

// logFailure logs an unexpected error once, with its whole chain.
func (o observer) logFailure(c fiber.Ctx, err error, code string) {
	attrs := []any{"error_code", code, "err", err}
	var p *panicError
	if errors.As(err, &p) {
		attrs = append(attrs, "stack", string(p.stack))
	}
	o.log.ErrorContext(c.Context(), "request failed", attrs...)
}

// shorten limits text the client controls.
func shorten(s string) string { return s[:min(len(s), maxLoggedHeader)] }
