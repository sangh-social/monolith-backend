package app

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"regexp"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sangh-social/monolith-backend/internal/authn"
	"github.com/sangh-social/monolith-backend/internal/platform/config"
	"github.com/sangh-social/monolith-backend/internal/platform/testdb"
)

var jwtKey = config.NewKey(bytes.Repeat([]byte("k"), 32))

// codeInLog finds the login code in the email that local work logs.
var codeInLog = regexp.MustCompile(`"subject":"([0-9]{6}) is your Sangh code"`)

// signIn signs up through the API, as the app does.
func signIn(t *testing.T, s testServer, email string) (answer, authn.Tokens) {
	t.Helper()
	res := s.do(t, http.MethodPost, "/auth/email/start", `{"email":"`+email+`"}`, throughCloudFront("", ""))
	require.Equal(t, http.StatusNoContent, res.status, res.body)
	codes := codeInLog.FindAllStringSubmatch(s.logs.String(), -1)
	require.NotEmpty(t, codes)
	body := `{"email":"` + email + `","code":"` + codes[len(codes)-1][1] + `"}`
	res = s.do(t, http.MethodPost, "/auth/email/verify", body, throughCloudFront("", ""))
	require.Equal(t, http.StatusOK, res.status, res.body)
	access, ok := res.body["access_token"].(string)
	require.True(t, ok)
	refresh, ok := res.body["refresh_token"].(string)
	require.True(t, ok)
	return res, authn.Tokens{Access: access, Refresh: refresh}
}

func TestEmailSignIn(t *testing.T) {
	t.Parallel()
	s := newServer(t, testdb.New(t), internalSecret)
	res, _ := signIn(t, s, " Asha@example.com ")
	require.Equal(t, true, res.body["onboarding_required"])
	require.Equal(t, false, res.body["restored"])
	user, ok := res.body["user"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "asha@example.com", user["email"])
	require.Equal(t, []any{"email"}, user["sign_in_methods"])
	require.Nil(t, user["handle"])

	body := `{"email":"asha@example.com","code":"000000"}`
	res = s.do(t, http.MethodPost, "/auth/email/verify", body, throughCloudFront("", ""))
	require.Equal(t, http.StatusBadRequest, res.status, "the code is used")
	require.Equal(t, "invalid_code", res.error(t)["code"])

	res = s.do(t, http.MethodPost, "/auth/email/start", `{"email":"asha@example.com"}`, throughCloudFront("", ""))
	require.Equal(t, http.StatusTooManyRequests, res.status)
	require.NotEmpty(t, res.header.Get("Retry-After"))

	res = s.do(t, http.MethodPost, "/auth/email/start", `{"email":"asha@localhost"}`, throughCloudFront("", ""))
	require.Equal(t, http.StatusBadRequest, res.status)
	require.Equal(t, map[string]any{"fields": []any{
		map[string]any{"field": "email", "reason": "must be an email address"},
	}}, res.error(t)["details"])
}

func TestDevToken(t *testing.T) {
	t.Parallel()
	d := testdb.New(t)
	log := slog.New(slog.DiscardHandler)
	cfg := config.Config{Env: config.Dev, JWTKey: jwtKey}
	token, err := DevToken(t.Context(), cfg, log, d, "asha@example.com")
	require.NoError(t, err)
	res := newServer(t, d, internalSecret).do(t, http.MethodPost, "/auth/logout", "", withToken(token))
	require.Equal(t, http.StatusNoContent, res.status)

	for _, e := range []config.Environment{config.Staging, config.Production, ""} {
		cfg.Env = e
		_, err := DevToken(t.Context(), cfg, log, d, "asha@example.com")
		require.ErrorContains(t, err, "not allowed")
	}
}

func withToken(token string) map[string]string {
	headers := throughCloudFront("", "")
	headers["Authorization"] = "Bearer " + token
	return headers
}

func TestSession(t *testing.T) {
	t.Parallel()
	s := newServer(t, testdb.New(t), internalSecret)
	res, tokens := signIn(t, s, "asha@example.com")
	user, ok := res.body["user"].(map[string]any)["id"].(string)
	require.True(t, ok)

	body, err := json.Marshal(map[string]string{"refresh_token": tokens.Refresh})
	require.NoError(t, err)
	res = s.do(t, http.MethodPost, "/auth/refresh", string(body), throughCloudFront("", ""))
	require.Equal(t, http.StatusOK, res.status, res.body)
	access, ok := res.body["access_token"].(string)
	require.True(t, ok)

	s.logs.Reset()
	res = s.do(t, http.MethodPost, "/auth/logout", "", withToken(access))
	require.Equal(t, http.StatusNoContent, res.status)
	require.Contains(t, s.logs.String(), `"user_id":"`+user+`"`)

	res = s.do(t, http.MethodPost, "/auth/logout", "", withToken(access))
	require.Equal(t, http.StatusUnauthorized, res.status, "signing out applies at once")
	require.Equal(t, "unauthenticated", res.error(t)["code"])
	res = s.do(t, http.MethodPost, "/auth/refresh", string(body), throughCloudFront("", ""))
	require.Equal(t, http.StatusUnauthorized, res.status)
	require.Equal(t, "unauthenticated", res.error(t)["code"])
}

func TestSessionIsCheckedBeforeFields(t *testing.T) {
	t.Parallel()
	s := newServer(t, unreachable(t), internalSecret)
	for _, headers := range []map[string]string{
		throughCloudFront("", ""),
		withToken("x"),
		{"X-Origin-Secret": originSecret, "Authorization": "Basic eDp5"},
	} {
		res := s.do(t, http.MethodPatch, "/me", `{"nope":1}`, headers)
		require.Equal(t, http.StatusUnauthorized, res.status)
		require.Equal(t, "unauthenticated", res.error(t)["code"])
		require.Nil(t, res.error(t)["details"])
	}
	res := s.do(t, http.MethodPost, "/auth/refresh", `{}`, throughCloudFront("", ""))
	require.Equal(t, http.StatusBadRequest, res.status, "refreshing needs no session")
}

func TestSessionCheckNeedsTheDatabase(t *testing.T) {
	t.Parallel()
	_, tokens := signIn(t, newServer(t, testdb.New(t), internalSecret), "asha@example.com")
	s := newServer(t, unreachable(t), internalSecret)
	res := s.get(t, "/me", withToken(tokens.Access))
	require.Equal(t, http.StatusServiceUnavailable, res.status, "a 401 would sign the user out")
}
