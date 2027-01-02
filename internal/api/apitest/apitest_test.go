package apitest

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const (
	notFound = `{"error":{"code":"not_found","message":"Not found.","details":null,"request_id":"0192f3a2-05d8-7c66-8a1f-6e0b3d9c2f14"}}`
	tokens   = `{"access_token":"a","refresh_token":"r","access_token_expires_at":"TIME"}`
)

func TestCheck(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		method, path string
		status       int
		body         string
		problem      string // empty when the answer is fine
	}{
		"right":                 {"GET", "/healthz", 200, `{"status":"ok","version":"1"}`, ""},
		"extra field":           {"GET", "/healthz", 200, `{"status":"ok","version":"1","new":1}`, ""},
		"missing field":         {"GET", "/healthz", 200, `{"status":"ok"}`, "version"},
		"wrong type":            {"GET", "/healthz", 200, `{"status":"ok","version":1}`, "string"},
		"status not listed":     {"GET", "/healthz", 418, `{}`, "status is not supported"},
		"empty body":            {"GET", "/me", 401, ``, "body"},
		"no body needed":        {"DELETE", "/me/photo", 204, ``, ""},
		"unlisted 404":          {"GET", "/me", 404, notFound, "status is not supported"},
		"unknown path":          {"GET", "/nope", 404, notFound, ""},
		"unknown path, broken":  {"GET", "/nope", 404, `{"error":{}}`, "code"},
		"unknown path, success": {"GET", "/nope", 200, `{}`, "no GET /nope"},
		"three decimals":        {"POST", "/auth/refresh", 200, strings.Replace(tokens, "TIME", "2026-12-03T10:00:00.100Z", 1), ""},
		"Go's default time":     {"POST", "/auth/refresh", 200, strings.Replace(tokens, "TIME", "2026-12-03T10:00:00.1Z", 1), "three decimals"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			req := httptest.NewRequestWithContext(t.Context(), tc.method, tc.path, http.NoBody)
			res := &http.Response{
				StatusCode: tc.status,
				Header:     http.Header{"Content-Type": {"application/json; charset=utf-8"}},
				Body:       io.NopCloser(strings.NewReader(tc.body)),
			}
			err := Check(req, res)
			left, readErr := io.ReadAll(res.Body)
			require.NoError(t, readErr)
			require.Equal(t, tc.body, string(left), "the body can be read again")
			if tc.problem == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tc.problem)
		})
	}
}
