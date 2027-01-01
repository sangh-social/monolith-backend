package app

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/stretchr/testify/require"

	"github.com/sangh-social/monolith-backend/internal/api/apitest"
	"github.com/sangh-social/monolith-backend/internal/authn/authntest"
	"github.com/sangh-social/monolith-backend/internal/platform/appversion"
	"github.com/sangh-social/monolith-backend/internal/platform/config"
	"github.com/sangh-social/monolith-backend/internal/platform/db"
	"github.com/sangh-social/monolith-backend/internal/platform/logging"
	"github.com/sangh-social/monolith-backend/internal/platform/testdb"
)

const version = "abc123"

var (
	originSecret   = strings.Repeat("o", 32)
	internalSecret = strings.Repeat("i", 32)
)

type testServer struct {
	api  *fiber.App
	logs *bytes.Buffer
	web  *authntest.Providers
}

func newServer(t *testing.T, database *db.DB, internal string) testServer {
	t.Helper()
	return newServerWith(t, database, internal, func(*config.Config) {})
}

func newServerWith(t *testing.T, database *db.DB, internal string, change func(*config.Config)) testServer {
	t.Helper()
	logs := &bytes.Buffer{}
	cfg := config.Config{
		OriginSecret: config.NewSecret(originSecret), InternalSecret: config.NewSecret(internal), JWTKey: jwtKey,
		AndroidMinVersion: appVersion(t, "1.2.0"), AndroidLatestVersion: appVersion(t, "1.4.0"),
		IOSMinVersion: appVersion(t, "1.3.0"), IOSLatestVersion: appVersion(t, "1.4.1"),
	}
	change(&cfg)
	log := logging.New(logs, slog.LevelDebug, "json", version)
	web := authntest.New(t)
	mailer, err := NewMailer(t.Context(), cfg, log)
	require.NoError(t, err)
	app, err := API(cfg, log, version, database, mailer, web)
	require.NoError(t, err)
	return testServer{app, logs, web}
}

func appVersion(t *testing.T, s string) appversion.Version {
	t.Helper()
	v, err := appversion.Parse(s)
	require.NoError(t, err)
	return v
}

type answer struct {
	status int
	header http.Header
	body   map[string]any
}

func (s testServer) get(t *testing.T, path string, headers map[string]string) answer {
	t.Helper()
	return s.do(t, http.MethodGet, path, "", headers)
}

// do sends a request and checks the answer against the API spec. The internal
// routes are not in it.
func (s testServer) do(t *testing.T, method, path, body string, headers map[string]string) answer {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	res, err := s.api.Test(req, fiber.TestConfig{Timeout: 10 * time.Second})
	require.NoError(t, err)
	defer func() { require.NoError(t, res.Body.Close()) }()
	if !strings.HasPrefix(path, "/internal/") {
		apitest.Require(t, req, res)
	}
	var got map[string]any
	if res.StatusCode == http.StatusNoContent {
		return answer{res.StatusCode, res.Header, got}
	}
	require.NoError(t, json.NewDecoder(res.Body).Decode(&got))
	return answer{res.StatusCode, res.Header, got}
}

func (a answer) error(t *testing.T) map[string]any {
	t.Helper()
	body, ok := a.body["error"].(map[string]any)
	require.True(t, ok, a.body)
	return body
}

// unreachable is a database where nothing listens: port 1 is reserved.
func unreachable(t *testing.T) *db.DB {
	t.Helper()
	return testdb.Open(t, "postgres://u:hunter2@127.0.0.1:1/x?sslmode=disable")
}

func TestHealth(t *testing.T) {
	t.Parallel()
	s := newServer(t, unreachable(t), internalSecret)

	res := s.get(t, "/healthz", nil)
	require.Equal(t, http.StatusOK, res.status, "it does not need the database")
	require.Equal(t, map[string]any{"status": "ok", "version": version}, res.body)
	require.NotEmpty(t, res.header.Get("X-Request-Id"))
	require.Empty(t, s.logs.String(), "health checks are not logged")

	res = s.get(t, "/groups", nil)
	require.Equal(t, http.StatusForbidden, res.status, "everything else needs the origin secret")
}

// throughCloudFront returns the headers of a request that CloudFront passed on.
func throughCloudFront(platform, version string) map[string]string {
	return map[string]string{"X-Origin-Secret": originSecret, "X-Platform": platform, "X-App-Version": version, "CloudFront-Viewer-Address": "203.0.113.7:4711"}
}

func TestAppConfig(t *testing.T) {
	t.Parallel()
	s := newServer(t, unreachable(t), internalSecret)
	res := s.get(t, "/app-config", throughCloudFront("android", "0.0.1"))
	require.Equal(t, http.StatusOK, res.status, "an app that is too old can read it")
	require.Equal(t, map[string]any{
		"android": map[string]any{"min_version": "1.2.0", "latest_version": "1.4.0"},
		"ios":     map[string]any{"min_version": "1.3.0", "latest_version": "1.4.1"},
	}, res.body)
	require.Contains(t, s.logs.String(), `"operation":"getAppConfig"`)
}

func TestOldAppMustUpdate(t *testing.T) {
	t.Parallel()
	s := newServer(t, unreachable(t), internalSecret)
	res := s.get(t, "/me", throughCloudFront("ios", "1.2.9"))
	require.Equal(t, http.StatusUpgradeRequired, res.status)
	require.Equal(t, "app_update_required", res.error(t)["code"])
}

func TestBadRequestListsEveryField(t *testing.T) {
	t.Parallel()
	s := newServer(t, unreachable(t), internalSecret)
	const body = `{"email":"nobody","code":"12","extra":1}`
	res := s.do(t, http.MethodPost, "/auth/email/verify", body, throughCloudFront("", ""))
	require.Equal(t, http.StatusBadRequest, res.status)
	require.Equal(t, "invalid_input", res.error(t)["code"])
	require.Equal(t, map[string]any{"fields": []any{
		map[string]any{"field": "code", "reason": "has the wrong format"},
		map[string]any{"field": "email", "reason": "must be an email address"},
		map[string]any{"field": "extra", "reason": "is not a known field"},
	}}, res.error(t)["details"])
	require.Contains(t, s.logs.String(), `"operation":"verifyEmailSignIn"`)

	res = s.do(t, http.MethodPost, "/auth/email/verify", body, nil)
	require.Equal(t, http.StatusForbidden, res.status, "the origin is checked first")
}

func TestNotBuiltYet(t *testing.T) {
	t.Parallel()
	s := newServer(t, testdb.New(t), internalSecret)
	_, tokens := signIn(t, s, "asha@example.com")
	for _, req := range [][3]string{
		{http.MethodGet, "/me", ""},
		{http.MethodPatch, "/me", `{"name":"Asha"}`},
		{http.MethodPut, "/me/devices/0192f3a1-7c4e-7b21-9d53-2f6a8c1e4b70", `{"fcm_token":"t","platform":"ios"}`},
	} {
		res := s.do(t, req[0], req[1], req[2], withToken(tokens.Access))
		require.Equal(t, http.StatusNotFound, res.status)
		require.Equal(t, "not_found", res.error(t)["code"])
	}
}

func TestDeepHealth(t *testing.T) {
	t.Parallel()
	addresses := testdb.Create(t)
	s := newServer(t, testdb.Open(t, addresses.App), internalSecret)
	build, err := db.BuildVersion()
	require.NoError(t, err)

	res := s.get(t, deepHealthPath, map[string]string{"X-Internal-Secret": internalSecret})
	require.Equal(t, http.StatusOK, res.status)
	require.Equal(t, map[string]any{"status": "ok", "version": version, "migration": float64(build)}, res.body)

	// As when new code is live before its migration, or after a code rollback.
	_, err = testdb.Open(t, addresses.Migrator).Exec(t.Context(),
		"INSERT INTO public.goose_db_version (version_id, is_applied) VALUES ($1, true)", build+1)
	require.NoError(t, err)
	res = s.get(t, deepHealthPath, map[string]string{"X-Internal-Secret": internalSecret})
	require.Equal(t, http.StatusServiceUnavailable, res.status)
	require.Equal(t, "migration_mismatch", res.error(t)["code"])
	require.Equal(t, map[string]any{"database": float64(build + 1), "build": float64(build)}, res.error(t)["details"])
}

func TestDeepHealthIsHidden(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		secret  string
		headers map[string]string
	}{
		"no secret sent": {internalSecret, nil},
		"wrong secret":   {internalSecret, map[string]string{"X-Internal-Secret": originSecret}},
		"none is set":    {"", map[string]string{"X-Internal-Secret": ""}},
		"came through CloudFront": {internalSecret, map[string]string{
			"X-Internal-Secret": internalSecret, "X-Origin-Secret": originSecret,
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			res := newServer(t, unreachable(t), tc.secret).get(t, deepHealthPath, tc.headers)
			require.Equal(t, http.StatusNotFound, res.status)
			require.Equal(t, "not_found", res.error(t)["code"])
		})
	}
}

func TestUnreachableDatabase(t *testing.T) {
	t.Parallel()
	s := newServer(t, unreachable(t), internalSecret)
	res := s.get(t, deepHealthPath, map[string]string{"X-Internal-Secret": internalSecret})
	require.Equal(t, http.StatusServiceUnavailable, res.status)
	require.Equal(t, "service_unavailable", res.error(t)["code"])
	require.Equal(t, "5", res.header.Get("Retry-After"))
	require.Contains(t, s.logs.String(), "read schema version", "the cause is in the log")
	require.Equal(t, 1, strings.Count(s.logs.String(), "request failed"), "and only once")
	require.NotContains(t, s.logs.String(), "hunter2")
}
