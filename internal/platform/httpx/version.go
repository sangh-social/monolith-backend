package httpx

import (
	"github.com/gofiber/fiber/v3"

	"github.com/sangh-social/monolith-backend/internal/platform/apperr"
	"github.com/sangh-social/monolith-backend/internal/platform/appversion"
)

// AppConfigPath tells the app which versions exist. An app of any version may read
// it, or one that is too old could not learn that it must update.
const AppConfigPath = "/app-config"

// RequireVersion refuses apps older than the minimum for their platform. Requests
// without a readable version pass: anyone can fake the header, so this protects
// users of old apps, not the server.
func RequireVersion(android, ios appversion.Version) fiber.Handler {
	minimums := map[string]appversion.Version{"android": android, "ios": ios}
	return func(c fiber.Ctx) error {
		if c.Path() == AppConfigPath {
			return c.Next()
		}
		minimum, known := minimums[c.Get(headerPlatform)]
		v, err := appversion.Parse(c.Get(headerAppVersion))
		if known && err == nil && v.Less(minimum) {
			return apperr.Outdated()
		}
		return c.Next()
	}
}
