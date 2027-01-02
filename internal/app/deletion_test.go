package app

import (
	"bytes"
	"log/slog"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/sangh-social/monolith-backend/internal/authn/authntest"
	"github.com/sangh-social/monolith-backend/internal/platform/config"
	"github.com/sangh-social/monolith-backend/internal/platform/logging"
	"github.com/sangh-social/monolith-backend/internal/platform/outbox"
	"github.com/sangh-social/monolith-backend/internal/platform/testdb"
)

func (s testServer) signInWithApple(t *testing.T) answer {
	t.Helper()
	res := s.post(t, "/auth/apple", map[string]string{
		"identity_token":     s.web.AppleToken(t, time.Now(), nil), //nolint:forbidigo // the server uses the real clock
		"authorization_code": "apple-asha", "nonce": authntest.Nonce,
	})
	require.Equal(t, http.StatusOK, res.status, res.body)
	return res
}

func (a answer) text(t *testing.T, field string) string {
	t.Helper()
	s, ok := a.body[field].(string)
	require.True(t, ok, a.body)
	return s
}

func TestDeleteAndReturn(t *testing.T) {
	t.Parallel()
	s := newServerWith(t, testdb.New(t), internalSecret, withProviders(t))
	signedIn := s.signInWithApple(t)
	access, refresh := signedIn.text(t, "access_token"), signedIn.text(t, "refresh_token")
	send := func(method, path, body string) answer {
		t.Helper()
		return s.do(t, method, path, body, withToken(access))
	}
	send(http.MethodPost, "/onboarding/age", `{"age_confirmed":true}`).user(t)
	user := send(http.MethodPatch, "/me", `{"handle":"asha","name":"Asha","bio":"Hi"}`).user(t)
	require.Equal(t, http.StatusNoContent, send(http.MethodPut, devicePath, `{"fcm_token":"token","platform":"ios"}`).status)

	for _, body := range []string{`{}`, `{"confirm":"delete"}`} {
		require.Equal(t, http.StatusBadRequest, send(http.MethodPost, "/me/deletion", body).status)
	}
	require.Equal(t, http.StatusOK, send(http.MethodGet, "/me", "").status, "nothing happened")
	res := send(http.MethodPost, "/me/deletion", `{"confirm":"DELETE","without_handover":true}`)
	require.Equal(t, http.StatusAccepted, res.status, res.body)
	require.Len(t, s.web.Revokes(), 1)

	res = send(http.MethodGet, "/me", "")
	require.Equal(t, http.StatusUnauthorized, res.status)
	require.Equal(t, "unauthenticated", res.error(t)["code"])
	require.Equal(t, http.StatusUnauthorized, send(http.MethodPost, "/me/deletion", `{"confirm":"DELETE"}`).status)
	res = s.post(t, "/auth/refresh", map[string]string{"refresh_token": refresh})
	require.Equal(t, http.StatusUnauthorized, res.status)

	back := s.signInWithApple(t)
	require.Equal(t, true, back.body["restored"])
	require.Equal(t, false, back.body["onboarding_required"])
	require.Equal(t, user, back.user(t))
	require.Equal(t, http.StatusUnauthorized, send(http.MethodGet, "/me", "").status, "the old session stays ended")
	for _, private := range []string{access, refresh, "refresh-apple-asha", "asha@example.com"} {
		require.NotContains(t, s.logs.String(), private)
	}
}

func TestDeleteBeforeOnboarding(t *testing.T) {
	t.Parallel()
	s := newServer(t, testdb.New(t), internalSecret)
	_, tokens := signIn(t, s, "asha@example.com")
	res := s.do(t, http.MethodPost, "/me/deletion", `{"confirm":"DELETE"}`, withToken(tokens.Access))
	require.Equal(t, http.StatusAccepted, res.status, res.body)
}

// The API saves the job, and the worker must know its handler.
func TestWorkerFinishesADeletion(t *testing.T) {
	t.Parallel()
	d, settings := testdb.New(t), withProviders(t)
	s := newServerWith(t, d, internalSecret, settings)
	access := s.signInWithApple(t).text(t, "access_token")
	s.web.Break("/auth/revoke", authntest.Answer{})
	res := s.do(t, http.MethodPost, "/me/deletion", `{"confirm":"DELETE"}`, withToken(access))
	require.Equal(t, http.StatusAccepted, res.status, "deleting never fails because of Apple")
	s.web.Repair("/auth/revoke")

	var cfg config.Config
	settings(&cfg)
	logs := &bytes.Buffer{}
	worker, err := Worker(t.Context(), cfg, logging.New(logs, slog.LevelDebug, "json", version), version, d, s.web)
	require.NoError(t, err)
	var event uuid.UUID
	var handler string
	require.NoError(t, d.QueryRow(t.Context(), "SELECT event_id, handler FROM platform.outbox_deliveries WHERE done_at IS NULL").Scan(&event, &handler))
	message := outbox.Message{EventID: event, Handler: handler}
	require.JSONEq(t, `{"batchItemFailures":[]}`, postRecords(t, worker, sqsRecord(t, "one", 2, message)))
	require.Len(t, s.web.Revokes(), 1)
	require.Contains(t, logs.String(), "job done")
}
