package httpx

import (
	"crypto/subtle"

	"github.com/gofiber/fiber/v3"

	"github.com/sangh-social/monolith-backend/internal/platform/apperr"
)

const headerInternalSecret = "X-Internal-Secret" //nolint:gosec // a header name, not a secret

// RequireInternal hides a route from everyone but our own tools, such as the
// smoke test after a deploy. They call the function's own address with the
// secret. A request with the origin secret header came through CloudFront, so
// from outside, and is refused even if it knows the secret. With no secret set,
// nobody gets in.
func RequireInternal(secret string) fiber.Handler {
	return func(c fiber.Ctx) error {
		match := subtle.ConstantTimeCompare([]byte(c.Get(headerInternalSecret)), []byte(secret)) == 1
		if secret == "" || !match || c.Get(headerOriginSecret) != "" {
			return apperr.NotFound()
		}
		return c.Next()
	}
}
