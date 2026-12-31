package httpx

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/sangh-social/monolith-backend/internal/platform/apperr"
	"github.com/sangh-social/monolith-backend/internal/platform/caller"
	"github.com/sangh-social/monolith-backend/internal/platform/clock"
	"github.com/sangh-social/monolith-backend/internal/platform/logging"
)

// server is an app whose log lines can be read back.
type server struct {
	*fiber.App
	logs *bytes.Buffer
}

func newServer() server {
	logs := &bytes.Buffer{}
	at := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	// Each look at the clock is 5 ms after the last.
	now := func() time.Time { at = at.Add(5 * time.Millisecond); return at }
	return server{New(logging.New(logs, slog.LevelDebug, "json", "abc123"), now, time.Minute), logs}
}

type response struct {
	status int
	header http.Header
	error  errorBody
	raw    string
}

func (s server) do(t *testing.T, method, path string, headers map[string]string) response {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), method, path, http.NoBody)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	res, err := s.Test(req)
	require.NoError(t, err)
	return read(t, res)
}

func read(t *testing.T, res *http.Response) response {
	t.Helper()
	raw, err := io.ReadAll(res.Body)
	require.NoError(t, err)
	require.NoError(t, res.Body.Close())
	var body errorResponse
	if res.StatusCode >= http.StatusBadRequest {
		require.NoError(t, json.Unmarshal(raw, &body), string(raw))
	}
	return response{res.StatusCode, res.Header, body.Error, string(raw)}
}

func (s server) lines(t *testing.T) []map[string]any {
	t.Helper()
	var lines []map[string]any
	for line := range strings.Lines(s.logs.String()) {
		var m map[string]any
		require.NoError(t, json.Unmarshal([]byte(line), &m))
		lines = append(lines, m)
	}
	return lines
}

func TestRequestLineAndHeaders(t *testing.T) {
	t.Parallel()
	s := newServer()
	s.Get("/invites/:code", func(c fiber.Ctx) error { return c.SendString("ok") })
	res := s.do(t, http.MethodGet, "/invites/LIVECODE?q=private", map[string]string{
		"X-Request-Id": "chosen-by-client", "X-App-Version": strings.Repeat("9", 100), "X-Platform": "android",
	})

	require.Equal(t, http.StatusOK, res.status)
	id := res.header.Get("X-Request-Id")
	parsed, err := uuid.Parse(id)
	require.NoError(t, err)
	require.Equal(t, uuid.Version(7), parsed.Version())
	require.Equal(t, "no-store", res.header.Get("Cache-Control"))
	require.Equal(t, "nosniff", res.header.Get("X-Content-Type-Options"))

	lines := s.lines(t)
	require.Len(t, lines, 1)
	line := lines[0]
	require.Equal(t, "request", line["msg"])
	require.Equal(t, id, line["request_id"])
	require.Equal(t, "GET", line["method"])
	require.Equal(t, "/invites/:code", line["path"])
	require.InEpsilon(t, 200, line["status"], 0)
	require.InEpsilon(t, 5, line["ms"], 0)
	require.Equal(t, strings.Repeat("9", 32), line["app_version"])
	require.Equal(t, "android", line["platform"])
	require.Contains(t, line, "ip")
	require.NotContains(t, s.logs.String(), "LIVECODE")
	require.NotContains(t, s.logs.String(), "private")
}

func TestPanicIsLoggedUnderItsRequestID(t *testing.T) {
	t.Parallel()
	s := newServer()
	s.Get("/boom", func(fiber.Ctx) error {
		panic("db password is hunter2") //nolint:forbidigo // the point of the test
	})
	res := s.do(t, http.MethodGet, "/boom", nil)

	require.Equal(t, http.StatusInternalServerError, res.status)
	require.Equal(t, "internal", res.error.Code)
	require.NotContains(t, res.raw, "hunter2")
	require.Equal(t, res.header.Get("X-Request-Id"), res.error.RequestID)

	lines := s.lines(t)
	require.Len(t, lines, 2)
	failure, request := lines[0], lines[1]
	require.Equal(t, "ERROR", failure["level"])
	require.Equal(t, res.error.RequestID, failure["request_id"])
	require.Contains(t, failure["err"], "hunter2")
	require.Contains(t, failure["stack"], "TestPanicIsLoggedUnderItsRequestID")
	require.Equal(t, res.error.RequestID, request["request_id"])
	require.InEpsilon(t, 500, request["status"], 0)
}

func TestErrors(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		err        error
		status     int
		code       string
		retryAfter string
	}{
		"invalid":         {apperr.Invalid("invalid_input", "m"), 400, "invalid_input", ""},
		"unauthenticated": {apperr.Unauthenticated("token_expired", "m"), 401, "token_expired", ""},
		"forbidden":       {apperr.Forbidden("muted", "m"), 403, "muted", ""},
		"not found":       {apperr.NotFound(), 404, "not_found", ""},
		"conflict":        {apperr.Conflict("handle_taken", "m"), 409, "handle_taken", ""},
		"unprocessable":   {apperr.Unprocessable("handover_required", "m"), 422, "handover_required", ""},
		"outdated":        {apperr.Outdated(), 426, "app_update_required", ""},
		"rate limited":    {apperr.RateLimited(1500 * time.Millisecond), 429, "rate_limited", "2"},
		"unavailable":     {apperr.Unavailable("service_unavailable", "m"), 503, "service_unavailable", "5"},
		"wrapped":         {fmt.Errorf("save: %w", apperr.Conflict("handle_taken", "m")), 409, "handle_taken", ""},
		"unexpected":      {errors.New("hunter2"), 500, "internal", ""},
		"no kind":         {&apperr.Error{Code: "oops", Message: "hunter2"}, 500, "internal", ""},
		"fiber 4xx":       {fiber.NewError(415, "hunter2"), 400, "invalid_input", ""},
		"fiber 5xx":       {fiber.NewError(502, "hunter2"), 500, "internal", ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newServer()
			s.Get("/", func(fiber.Ctx) error { return tc.err })
			res := s.do(t, http.MethodGet, "/", nil)
			require.Equal(t, tc.status, res.status)
			require.Equal(t, tc.code, res.error.Code)
			require.NotEmpty(t, res.error.Message)
			require.NotContains(t, res.raw, "hunter2")
			require.Contains(t, res.raw, `"details":null`)
			require.Equal(t, tc.retryAfter, res.header.Get("Retry-After"))

			lines := s.lines(t)
			if tc.status < 500 {
				require.Len(t, lines, 1, "a 4xx has only its request line")
				return
			}
			require.Len(t, lines, 2)
			require.Equal(t, "ERROR", lines[0]["level"])
			require.Equal(t, tc.code, lines[0]["error_code"])
			require.Equal(t, tc.err.Error(), lines[0]["err"])
		})
	}
}

// Mistakes in a handler's error must still give a logged 500.
func TestBrokenErrors(t *testing.T) {
	t.Parallel()
	var none *apperr.Error
	for name, tc := range map[string]struct {
		err    error
		logged string
	}{
		"details JSON cannot hold": {
			apperr.Conflict("seat_taken", "m").WithDetails(map[string]any{"f": func() {}}), "unsupported type",
		},
		"nil *apperr.Error": {none, "nil *apperr.Error"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newServer()
			s.Get("/", func(fiber.Ctx) error { return tc.err })
			res := s.do(t, http.MethodGet, "/", nil)
			require.Equal(t, http.StatusInternalServerError, res.status)
			require.Equal(t, "internal", res.error.Code)

			lines := s.lines(t)
			require.Len(t, lines, 2)
			require.Equal(t, "ERROR", lines[0]["level"])
			require.Equal(t, res.error.RequestID, lines[0]["request_id"])
			require.Contains(t, lines[0]["err"], tc.logged)
			require.InEpsilon(t, 500, lines[1]["status"], 0)
		})
	}
}

func TestDetailsAreSent(t *testing.T) {
	t.Parallel()
	s := newServer()
	s.Get("/", func(fiber.Ctx) error {
		return apperr.Conflict("seat_taken", "m").WithDetails(map[string]any{"role": "secretary"})
	})
	require.Equal(t, map[string]any{"role": "secretary"}, s.do(t, http.MethodGet, "/", nil).error.Details)
}

func TestUnknownPathAndWrongMethod(t *testing.T) {
	t.Parallel()
	s := newServer()
	s.Get("/groups", func(c fiber.Ctx) error { return c.SendStatus(http.StatusNoContent) })
	for _, req := range [][2]string{{http.MethodGet, "/secret-path"}, {http.MethodPost, "/groups"}} {
		res := s.do(t, req[0], req[1], nil)
		require.Equal(t, http.StatusNotFound, res.status)
		require.Equal(t, "not_found", res.error.Code)
	}
	for _, line := range s.lines(t) {
		require.Equal(t, "unmatched", line["path"])
	}
}

func TestRequireOrigin(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		secrets []string
		header  string
		address string
		status  int
		ip      string
	}{
		"current":           {[]string{"new", "old"}, "new", "203.0.113.7:4711", 204, "203.0.113.7"},
		"previous":          {[]string{"new", "old"}, "old", "2001:db8::1:4711", 204, "2001:db8::1"},
		"wrong":             {[]string{"new", "old"}, "bad", "203.0.113.7:4711", 403, "0.0.0.0"},
		"missing":           {[]string{"new", ""}, "", "203.0.113.7:4711", 403, "0.0.0.0"},
		"off in dev":        {[]string{"", ""}, "", "203.0.113.7:4711", 204, "0.0.0.0"},
		"unreadable header": {[]string{"new"}, "new", "nonsense", 204, "0.0.0.0"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newServer()
			s.Use(RequireOrigin(tc.secrets...))
			s.Get("/", func(c fiber.Ctx) error {
				ip, ok := caller.IP(c.Context())
				if tc.address == "nonsense" {
					require.False(t, ok, "or everyone would share the proxy's address")
				} else {
					require.True(t, ok)
					require.Equal(t, tc.ip, ip.String(), "services see the same address")
				}
				return c.SendStatus(http.StatusNoContent)
			})
			res := s.do(t, http.MethodGet, "/", map[string]string{
				"X-Origin-Secret": tc.header, "CloudFront-Viewer-Address": tc.address,
			})
			require.Equal(t, tc.status, res.status)
			require.Equal(t, tc.ip, s.lines(t)[0]["ip"])
		})
	}
}

// listen serves s on a free port and returns its address, a function that starts
// the shutdown, and the channel Serve's result arrives on.
func (s server) listen(t *testing.T) (string, context.CancelFunc, <-chan error) {
	t.Helper()
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- Serve(ctx, s.App, ln, slog.New(slog.DiscardHandler)) }()
	return ln.Addr().String(), cancel, done
}

func wait[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(5 * time.Second):
		require.FailNow(t, "timed out")
		panic("unreachable") //nolint:forbidigo // FailNow does not return
	}
}

// Fiber refuses these before any handler runs, so they need a real connection.
func TestUnreadableRequests(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ request, message string }{
		"body too large":   {"POST /x HTTP/1.1\r\nHost: a\r\nContent-Length: 1048577\r\n\r\n", "The request is too large."},
		"header too large": {"GET /x HTTP/1.1\r\nHost: a\r\nX-Big: " + strings.Repeat("a", 20000) + "\r\n\r\n", "The request is too large."},
		"not HTTP":         {"hunter2\r\n\r\n", "The request could not be read."},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newServer()
			addr, stop, done := s.listen(t)
			var d net.Dialer
			conn, err := d.DialContext(t.Context(), "tcp", addr)
			require.NoError(t, err)
			require.NoError(t, conn.SetDeadline(time.Now().Add(5*time.Second))) //nolint:forbidigo // a real connection
			_, err = io.WriteString(conn, tc.request)
			require.NoError(t, err)
			httpRes, err := http.ReadResponse(bufio.NewReader(conn), nil)
			require.NoError(t, err)
			res := read(t, httpRes)
			require.NoError(t, conn.Close())
			stop()
			require.NoError(t, wait(t, done))

			require.Equal(t, http.StatusBadRequest, res.status)
			require.Equal(t, "invalid_input", res.error.Code)
			require.Equal(t, tc.message, res.error.Message)
			require.Equal(t, "no-store", res.header.Get("Cache-Control"))
			require.Equal(t, res.header.Get("X-Request-Id"), res.error.RequestID)
			lines := s.lines(t)
			require.Len(t, lines, 1)
			require.Equal(t, res.error.RequestID, lines[0]["request_id"])
			require.InEpsilon(t, 400, lines[0]["status"], 0)
			require.NotContains(t, s.logs.String(), "hunter2")
		})
	}
}

func TestShutdownLetsRunningRequestsFinish(t *testing.T) {
	t.Parallel()
	s := newServer()
	started, release := make(chan struct{}), make(chan struct{})
	s.Get("/slow", func(c fiber.Ctx) error {
		close(started)
		<-release
		return c.SendString("finished")
	})
	addr, stop, done := s.listen(t)

	type result struct {
		body string
		err  error
	}
	got := make(chan result, 1)
	go func() {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+addr+"/slow", http.NoBody)
		if err != nil {
			got <- result{err: err}
			return
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			got <- result{err: err}
			return
		}
		defer func() { _ = res.Body.Close() }()
		body, err := io.ReadAll(res.Body)
		got <- result{string(body), err}
	}()

	wait(t, started)
	stop()
	wait(t, s.ShutdownSignal())
	require.Empty(t, done, "stopped while a request was running")
	close(release)
	r := wait(t, got)
	require.NoError(t, r.err)
	require.Equal(t, "finished", r.body)
	require.NoError(t, wait(t, done))
}

func TestRequestDeadline(t *testing.T) {
	t.Parallel()
	logs := &bytes.Buffer{}
	s := server{New(logging.New(logs, slog.LevelDebug, "json", "abc123"), clock.System, 20*time.Millisecond), logs}
	s.Get("/slow", func(c fiber.Ctx) error {
		<-c.Context().Done()
		return fmt.Errorf("load: %w", c.Context().Err())
	})
	res := s.do(t, http.MethodGet, "/slow", nil)
	require.Equal(t, http.StatusServiceUnavailable, res.status)
	require.Equal(t, "service_unavailable", res.error.Code)
	require.Contains(t, logs.String(), "request failed")
}
