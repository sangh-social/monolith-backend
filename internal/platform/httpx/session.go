package httpx

import (
	"context"
	"strings"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/gofiber/fiber/v3"
)

// CheckSession checks an access token, which is empty if none was sent, and that
// its user may call operation, an operationId in the spec. It returns a context
// that carries the user.
type CheckSession func(ctx context.Context, operation, accessToken string) (context.Context, error)

// secured reports whether an operation needs a session. It does unless the spec
// gives it, or by default every operation, an empty list.
func secured(spec *openapi3.T, op *openapi3.Operation) bool {
	if op.Security != nil {
		return len(*op.Security) > 0
	}
	return len(spec.Security) > 0
}

func bearerToken(c fiber.Ctx) string {
	scheme, token, _ := strings.Cut(c.Get(fiber.HeaderAuthorization), " ")
	if !strings.EqualFold(scheme, "Bearer") {
		return ""
	}
	return strings.TrimSpace(token)
}
