package app

import (
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sangh-social/monolith-backend/internal/api"
	"github.com/sangh-social/monolith-backend/internal/platform/testdb"
)

const devicePath = "/me/devices/0192f3a1-7c4e-7b21-9d53-2f6a8c1e4b70"

// user returns the profile in an answer.
func (a answer) user(t *testing.T) map[string]any {
	t.Helper()
	require.Equal(t, http.StatusOK, a.status, a.body)
	user, ok := a.body["user"].(map[string]any)
	require.True(t, ok, a.body)
	return user
}

func TestOnboarding(t *testing.T) {
	t.Parallel()
	s := newServer(t, testdb.New(t), internalSecret)
	_, tokens := signIn(t, s, "asha@example.com")
	send := func(method, path, body string) answer {
		t.Helper()
		return s.do(t, method, path, body, withToken(tokens.Access))
	}
	device := func() answer {
		t.Helper()
		return send(http.MethodPut, devicePath, `{"fcm_token":"token","platform":"android"}`)
	}

	require.Equal(t, false, send(http.MethodGet, "/me", "").user(t)["onboarded"])
	res := device()
	require.Equal(t, http.StatusForbidden, res.status)
	require.Equal(t, "onboarding_required", res.error(t)["code"])

	res = send(http.MethodPost, "/onboarding/age", `{"age_confirmed":false}`)
	require.Equal(t, http.StatusUnprocessableEntity, res.status)
	require.Equal(t, "age_not_confirmed", res.error(t)["code"])
	require.Equal(t, true, send(http.MethodPost, "/onboarding/age", `{"age_confirmed":true}`).user(t)["age_confirmed"])

	for handle, want := range map[string]map[string]any{
		"Asha.Rao": {"valid": true, "available": true},
		"support":  {"valid": true, "available": false},
		"asha..r":  {"valid": false, "available": false},
		"%20a%00":  {"valid": false, "available": false},
	} {
		res := send(http.MethodGet, "/handles/"+handle+"/available", "")
		require.Equal(t, http.StatusOK, res.status, handle)
		require.Equal(t, want, res.body, handle)
	}
	user := send(http.MethodPatch, "/me", `{"handle":"Asha.Rao","name":" Asha ","bio":"Hi"}`).user(t)
	require.Equal(t, "asha.rao", user["handle"])
	require.Equal(t, "Asha", user["name"])
	require.Equal(t, true, user["onboarded"])
	require.Nil(t, user["handle_changeable_at"])
	require.Equal(t, user, send(http.MethodGet, "/me", "").user(t))

	require.Equal(t, http.StatusNoContent, device().status, "the same token works once onboarding is done")
	require.Equal(t, http.StatusNoContent, send(http.MethodDelete, devicePath, "").status)
	require.Equal(t, http.StatusNoContent, send(http.MethodDelete, "/me/photo", "").status)

	require.NotNil(t, send(http.MethodPatch, "/me", `{"handle":"asha"}`).user(t)["handle_changeable_at"])
	res = send(http.MethodPatch, "/me", `{"handle":"asha.rao"}`)
	require.Equal(t, http.StatusUnprocessableEntity, res.status)
	require.Equal(t, "handle_change_too_soon", res.error(t)["code"])
}

func TestUpdateMeRefused(t *testing.T) {
	t.Parallel()
	s := newServer(t, testdb.New(t), internalSecret)
	_, first := signIn(t, s, "priya@example.com")
	s.do(t, http.MethodPatch, "/me", `{"handle":"priya"}`, withToken(first.Access)).user(t)
	_, tokens := signIn(t, s, "asha@example.com")
	for _, handle := range []string{"PRIYA", "admin"} {
		res := s.do(t, http.MethodPatch, "/me", `{"handle":"`+handle+`"}`, withToken(tokens.Access))
		require.Equal(t, http.StatusConflict, res.status)
		require.Equal(t, "handle_taken", res.error(t)["code"])
	}
	res := s.do(t, http.MethodPatch, "/me",
		`{"handle":".x","photo_media_id":"0192f3a1-7c4e-7b21-9d53-2f6a8c1e4b70"}`, withToken(tokens.Access))
	require.Equal(t, http.StatusBadRequest, res.status)
	require.Equal(t, "invalid_input", res.error(t)["code"])
	require.Equal(t, map[string]any{"fields": []any{
		map[string]any{"field": "handle", "reason": "must be 3 to 20 letters, digits, underscores or single dots, with no dot at the start or end"},
		map[string]any{"field": "photo_media_id", "reason": "is not a ready photo"},
	}}, res.error(t)["details"])
}

// Every operation that needs a session is closed until onboarding is done, except
// the ones listed here. So a new operation fails this test if it is left open.
func TestOnboardingGate(t *testing.T) {
	t.Parallel()
	open := map[string]bool{
		"GET /me": true, "PATCH /me": true, "DELETE /me/photo": true, "GET /handles/{handle}/available": true,
		"POST /onboarding/age": true, "POST /auth/logout": true, "POST /me/deletion": true,
	}
	s := newServer(t, testdb.New(t), internalSecret)
	_, tokens := signIn(t, s, "asha@example.com")
	spec, err := api.GetSpec()
	require.NoError(t, err)
	checked := 0
	for path, item := range spec.Paths.Map() {
		for method, op := range item.Operations() {
			name := method + " " + path
			if op.Security != nil && len(*op.Security) == 0 {
				continue // needs no session
			}
			checked++
			if name == "POST /auth/logout" {
				continue // it would end the session; checked below
			}
			url := strings.NewReplacer("{handle}", "asha", "{id}", "0192f3a1-7c4e-7b21-9d53-2f6a8c1e4b70").Replace(path)
			res := s.do(t, method, url, "", withToken(tokens.Access)) // the gate comes before the body check
			require.Equal(t, !open[name], res.status == http.StatusForbidden, "%s answered %d", name, res.status)
			if !open[name] {
				require.Equal(t, "onboarding_required", res.error(t)["code"], name)
			}
			delete(open, name)
		}
	}
	require.Greater(t, checked, len(open))
	require.Equal(t, map[string]bool{"POST /auth/logout": true}, open, "the spec has all of them")
	require.Equal(t, http.StatusNoContent, s.do(t, http.MethodPost, "/auth/logout", "", withToken(tokens.Access)).status)
}
