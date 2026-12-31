package httpx

import (
	"net/http"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/sangh-social/monolith-backend/internal/platform/caller"
	"github.com/sangh-social/monolith-backend/internal/platform/ratelimit"
	"github.com/sangh-social/monolith-backend/internal/platform/testdb"
)

func TestLimitWrites(t *testing.T) {
	t.Parallel()
	rules := ratelimit.DefaultRules()
	rules.Write.Limit = 2
	noon := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	s := newServer()
	s.Use(func(c fiber.Ctx) error { // stands in for the session check
		if id, err := uuid.Parse(c.Get("X-Test-User")); err == nil {
			c.SetContext(caller.WithUser(c.Context(), id))
		}
		return c.Next()
	})
	s.Use(LimitWrites(ratelimit.New(testdb.New(t), func() time.Time { return noon }, rules)))
	s.All("/", func(c fiber.Ctx) error { return c.SendStatus(http.StatusNoContent) })
	send := func(method, user string) response {
		return s.do(t, method, "/", map[string]string{"X-Test-User": user})
	}
	asha, ravi := uuid.NewString(), uuid.NewString()

	for range 3 {
		require.Equal(t, http.StatusNoContent, send(http.MethodGet, asha).status, "reads are not counted")
		require.Equal(t, http.StatusNoContent, send(http.MethodPost, "").status, "nor is anyone signed out")
	}
	require.Equal(t, http.StatusNoContent, send(http.MethodPost, asha).status)
	require.Equal(t, http.StatusNoContent, send(http.MethodDelete, asha).status)
	res := send(http.MethodPatch, asha)
	require.Equal(t, http.StatusTooManyRequests, res.status)
	require.Equal(t, "rate_limited", res.error.Code)
	require.Equal(t, "60", res.header.Get("Retry-After"))
	require.Equal(t, map[string]any{"limit": 2.0, "window": "1m"}, res.error.Details)
	require.Equal(t, http.StatusNoContent, send(http.MethodGet, asha).status, "reading still works")
	require.Equal(t, http.StatusNoContent, send(http.MethodPost, ravi).status)

	lines := s.lines(t)
	require.Equal(t, ravi, lines[len(lines)-1]["user_id"])
}
