package app

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/sangh-social/monolith-backend/internal/authn"
	"github.com/sangh-social/monolith-backend/internal/platform/clock"
	"github.com/sangh-social/monolith-backend/internal/platform/config"
	"github.com/sangh-social/monolith-backend/internal/platform/db"
	"github.com/sangh-social/monolith-backend/internal/platform/testdb"
)

var jwtKey = config.NewKey(bytes.Repeat([]byte("k"), 32))

// signIn opens a session for a new account. Signing in arrives with B9.
func signIn(t *testing.T, d *db.DB) (uuid.UUID, authn.Tokens) {
	t.Helper()
	user := uuid.New()
	accounts := authn.New(d, clock.System, slog.New(slog.DiscardHandler), jwtKey, config.Key{})
	var tokens authn.Tokens
	require.NoError(t, d.InTx(t.Context(), func(tx *db.Tx) (err error) {
		if _, err := tx.Exec(t.Context(), "INSERT INTO authn.users (id) VALUES ($1)", user); err != nil {
			return err
		}
		tokens, err = accounts.StartSession(t.Context(), tx, user)
		return err
	}))
	return user, tokens
}

func withToken(token string) map[string]string {
	headers := throughCloudFront("", "")
	headers["Authorization"] = "Bearer " + token
	return headers
}

func TestSession(t *testing.T) {
	t.Parallel()
	d := testdb.New(t)
	s := newServer(t, d, internalSecret)
	user, tokens := signIn(t, d)

	body, err := json.Marshal(map[string]string{"refresh_token": tokens.Refresh})
	require.NoError(t, err)
	res := s.do(t, http.MethodPost, "/auth/refresh", string(body), throughCloudFront("", ""))
	require.Equal(t, http.StatusOK, res.status, res.body)
	access, ok := res.body["access_token"].(string)
	require.True(t, ok)

	s.logs.Reset()
	res = s.do(t, http.MethodPost, "/auth/logout", "", withToken(access))
	require.Equal(t, http.StatusNoContent, res.status)
	require.Contains(t, s.logs.String(), `"user_id":"`+user.String()+`"`)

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
	_, tokens := signIn(t, testdb.New(t))
	s := newServer(t, unreachable(t), internalSecret)
	res := s.get(t, "/me", withToken(tokens.Access))
	require.Equal(t, http.StatusServiceUnavailable, res.status, "a 401 would sign the user out")
}
