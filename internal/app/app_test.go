package app

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sangh-social/monolith-backend/internal/platform/config"
	"github.com/sangh-social/monolith-backend/internal/platform/logging"
)

func TestHealth(t *testing.T) {
	t.Parallel()
	var logs bytes.Buffer
	cfg := config.Config{OriginSecret: config.NewSecret(strings.Repeat("s", 32))}
	api := API(cfg, logging.New(&logs, slog.LevelDebug, "json", "abc123"), "abc123")

	get := func(path string) (*http.Response, map[string]any) {
		res, err := api.Test(httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, http.NoBody))
		require.NoError(t, err)
		defer func() { require.NoError(t, res.Body.Close()) }()
		var body map[string]any
		require.NoError(t, json.NewDecoder(res.Body).Decode(&body))
		return res, body
	}

	res, body := get("/healthz") //nolint:bodyclose // get closes it
	require.Equal(t, http.StatusOK, res.StatusCode)
	require.Equal(t, map[string]any{"status": "ok", "version": "abc123"}, body)
	require.NotEmpty(t, res.Header.Get("X-Request-Id"))
	require.Empty(t, logs.String(), "health checks are not logged")

	res, _ = get("/groups") //nolint:bodyclose // get closes it
	require.Equal(t, http.StatusForbidden, res.StatusCode, "everything else needs the origin secret")
}
