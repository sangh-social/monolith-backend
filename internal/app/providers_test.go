package app

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sangh-social/monolith-backend/internal/authn/authntest"
	"github.com/sangh-social/monolith-backend/internal/platform/config"
	"github.com/sangh-social/monolith-backend/internal/platform/testdb"
)

// withProviders turns on Google and Apple sign-in.
func withProviders(t *testing.T) func(*config.Config) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	return func(cfg *config.Config) {
		cfg.GoogleClientIDs = []string{authntest.GoogleClientID}
		cfg.AppleClientID, cfg.AppleTeamID, cfg.AppleKeyID = authntest.AppleClientID, "TEAM123456", "KEY1234567"
		cfg.ApplePrivateKey = config.NewSigningKey(key)
		cfg.AppleTokenKey = config.NewKey(bytes.Repeat([]byte("a"), 32))
	}
}

func (s testServer) post(t *testing.T, path string, body map[string]string) answer {
	t.Helper()
	raw, err := json.Marshal(body)
	require.NoError(t, err)
	return s.do(t, http.MethodPost, path, string(raw), throughCloudFront("ios", "1.4.0"))
}

func TestGoogleSignIn(t *testing.T) {
	t.Parallel()
	s := newServerWith(t, testdb.New(t), internalSecret, withProviders(t))
	token := s.web.GoogleToken(t, time.Now(), nil) //nolint:forbidigo // the server uses the real clock
	res := s.post(t, "/auth/google", map[string]string{"id_token": token, "nonce": authntest.Nonce})
	require.Equal(t, http.StatusOK, res.status, res.body)
	require.Equal(t, true, res.body["onboarding_required"], "a name alone does not finish it")
	user, ok := res.body["user"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "Asha Rao", user["name"])
	require.Equal(t, "https://lh3.googleusercontent.com/a/asha=s96-c", user["photo_url"])
	require.Equal(t, []any{"google"}, user["sign_in_methods"])

	res = s.post(t, "/auth/google", map[string]string{"id_token": token, "nonce": "another nonce of 32 characters..."})
	require.Equal(t, http.StatusUnauthorized, res.status)
	require.Equal(t, "unauthenticated", res.error(t)["code"])
	require.NotContains(t, s.logs.String(), token)
	require.NotContains(t, s.logs.String(), "asha@example.com")
}

func TestAppleSignIn(t *testing.T) {
	t.Parallel()
	s := newServerWith(t, testdb.New(t), internalSecret, withProviders(t))
	body := map[string]string{
		"identity_token":     s.web.AppleToken(t, time.Now(), nil), //nolint:forbidigo // the server uses the real clock
		"authorization_code": "apple-asha", "nonce": authntest.Nonce, "full_name": "Asha Rao",
	}
	res := s.post(t, "/auth/apple", body)
	require.Equal(t, http.StatusOK, res.status, res.body)
	user, ok := res.body["user"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "Asha Rao", user["name"])
	require.Equal(t, []any{"apple"}, user["sign_in_methods"])

	s.web.Break("/auth/token", authntest.Answer{Status: http.StatusBadRequest, Body: `{"error":"invalid_grant"}`})
	res = s.post(t, "/auth/apple", body)
	require.Equal(t, http.StatusBadRequest, res.status)
	require.Equal(t, "invalid_code", res.error(t)["code"])

	s.web.Break("/auth/token", authntest.Answer{})
	res = s.post(t, "/auth/apple", body)
	require.Equal(t, http.StatusServiceUnavailable, res.status)
	require.Equal(t, "provider_unavailable", res.error(t)["code"])
	require.NotEmpty(t, res.header.Get("Retry-After"))
	require.NotContains(t, s.logs.String(), body["identity_token"])
	require.NotContains(t, s.logs.String(), "refresh-apple-asha")
}

func TestProvidersNotSetUp(t *testing.T) {
	t.Parallel()
	s := newServer(t, testdb.New(t), internalSecret)
	res := s.post(t, "/auth/google", map[string]string{"id_token": "x", "nonce": authntest.Nonce})
	require.Equal(t, http.StatusServiceUnavailable, res.status)
	require.Equal(t, "provider_unavailable", res.error(t)["code"])
	require.Contains(t, s.logs.String(), "google sign-in is not set up", "the log says why")
	res = s.post(t, "/auth/apple", map[string]string{"identity_token": "x", "authorization_code": "x", "nonce": authntest.Nonce})
	require.Equal(t, http.StatusServiceUnavailable, res.status)
	require.Equal(t, "provider_unavailable", res.error(t)["code"])
}
