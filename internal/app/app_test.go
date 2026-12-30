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

type server struct {
	api  *fiber.App
	logs *bytes.Buffer
}

func newServer(database *db.DB, internal string) server {
	logs := &bytes.Buffer{}
	cfg := config.Config{OriginSecret: config.NewSecret(originSecret), InternalSecret: config.NewSecret(internal)}
	return server{API(cfg, logging.New(logs, slog.LevelDebug, "json", version), version, database), logs}
}

type answer struct {
	status int
	header http.Header
	body   map[string]any
}

func (s server) get(t *testing.T, path string, headers map[string]string) answer {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, http.NoBody)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	res, err := s.api.Test(req, fiber.TestConfig{Timeout: 10 * time.Second})
	require.NoError(t, err)
	defer func() { require.NoError(t, res.Body.Close()) }()
	var body map[string]any
	require.NoError(t, json.NewDecoder(res.Body).Decode(&body))
	return answer{res.StatusCode, res.Header, body}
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
	s := newServer(unreachable(t), internalSecret)

	res := s.get(t, "/healthz", nil)
	require.Equal(t, http.StatusOK, res.status, "it does not need the database")
	require.Equal(t, map[string]any{"status": "ok", "version": version}, res.body)
	require.NotEmpty(t, res.header.Get("X-Request-Id"))
	require.Empty(t, s.logs.String(), "health checks are not logged")

	res = s.get(t, "/groups", nil)
	require.Equal(t, http.StatusForbidden, res.status, "everything else needs the origin secret")
}

func TestDeepHealth(t *testing.T) {
	t.Parallel()
	addresses := testdb.Create(t)
	s := newServer(testdb.Open(t, addresses.App), internalSecret)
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
			res := newServer(unreachable(t), tc.secret).get(t, deepHealthPath, tc.headers)
			require.Equal(t, http.StatusNotFound, res.status)
			require.Equal(t, "not_found", res.error(t)["code"])
		})
	}
}

func TestUnreachableDatabase(t *testing.T) {
	t.Parallel()
	s := newServer(unreachable(t), internalSecret)
	res := s.get(t, deepHealthPath, map[string]string{"X-Internal-Secret": internalSecret})
	require.Equal(t, http.StatusServiceUnavailable, res.status)
	require.Equal(t, "service_unavailable", res.error(t)["code"])
	require.Equal(t, "5", res.header.Get("Retry-After"))
	require.Contains(t, s.logs.String(), "read schema version", "the cause is in the log")
	require.Equal(t, 1, strings.Count(s.logs.String(), "request failed"), "and only once")
	require.NotContains(t, s.logs.String(), "hunter2")
}
