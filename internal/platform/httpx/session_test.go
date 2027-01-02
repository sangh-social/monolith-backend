package httpx

import (
	"context"
	"net/http"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/sangh-social/monolith-backend/internal/platform/apperr"
	"github.com/sangh-social/monolith-backend/internal/platform/caller"
)

const securedSpec = `
openapi: 3.0.3
info: {title: test, version: 1.0.0}
security: [{bearerAuth: []}]
components: {securitySchemes: {bearerAuth: {type: http, scheme: bearer}}}
paths:
  /default: {get: {operationId: a, responses: {"200": {description: ok}}}}
  /open: {get: {operationId: b, security: [], responses: {"200": {description: ok}}}}
`

func TestValidateChecksTheSession(t *testing.T) {
	t.Parallel()
	spec, err := openapi3.NewLoader().LoadFromData([]byte(securedSpec))
	require.NoError(t, err)
	user := uuid.New()
	validate, err := Validate(spec, func(ctx context.Context, operation, token string) (context.Context, error) {
		require.Equal(t, "a", operation)
		if token != "good" {
			return nil, apperr.Unauthenticated("unauthenticated", "Sign in.")
		}
		return caller.WithUser(ctx, user), nil
	})
	require.NoError(t, err)
	s := newServer()
	s.Use(validate)
	s.Get("/*", func(c fiber.Ctx) error {
		id, _ := caller.User(c.Context())
		return c.JSON(id)
	})

	for header, want := range map[string]int{
		"Bearer good": http.StatusOK,
		"bearer good": http.StatusOK,
		"Bearer bad":  http.StatusUnauthorized,
		"Basic good":  http.StatusUnauthorized,
		"good":        http.StatusUnauthorized,
		"":            http.StatusUnauthorized,
	} {
		res := s.do(t, http.MethodGet, "/default", map[string]string{"Authorization": header})
		require.Equal(t, want, res.status, header)
		if want == http.StatusOK {
			require.Contains(t, res.raw, user.String())
		}
		res = s.do(t, http.MethodGet, "/open", map[string]string{"Authorization": header})
		require.Equal(t, http.StatusOK, res.status, "an open operation ignores the token")
	}
	require.Equal(t, http.StatusNotFound, s.do(t, http.MethodGet, "/nowhere", nil).status)
}
