package httpx

import (
	"net/http"

	"github.com/gofiber/fiber/v3"

	"github.com/sangh-social/monolith-backend/internal/platform/caller"
	"github.com/sangh-social/monolith-backend/internal/platform/ratelimit"
)

// LimitWrites counts every request that is not a read against the user's write
// limit. Add it after Validate: refusing a bad request costs less than counting
// it. Requests without a user, such as signing in, have limits of their own.
func LimitWrites(l *ratelimit.Limiter) fiber.Handler {
	return func(c fiber.Ctx) error {
		switch c.Method() {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
			return c.Next()
		}
		if user, ok := caller.User(c.Context()); ok {
			if err := l.Hit(c.Context(), l.Rules.Write, user.String()); err != nil {
				return err
			}
		}
		return c.Next()
	}
}
