package httpx

import (
	"net/http"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/stretchr/testify/require"

	"github.com/sangh-social/monolith-backend/internal/platform/appversion"
)

func TestRequireVersion(t *testing.T) {
	t.Parallel()
	android, err := appversion.Parse("1.10.0")
	require.NoError(t, err)
	ios, err := appversion.Parse("2.0.0")
	require.NoError(t, err)
	for name, tc := range map[string]struct {
		path, platform, version string
		status                  int
	}{
		"below":              {"/me", "android", "1.9.0", 426},
		"below, with build":  {"/me", "android", "1.9.0+34", 426},
		"equal":              {"/me", "android", "1.10.0", 204},
		"above":              {"/me", "android", "1.11.0", 204},
		"own minimum":        {"/me", "ios", "1.10.0", 426},
		"no headers":         {"/me", "", "", 204},
		"no platform":        {"/me", "", "1.0.0", 204},
		"unknown platform":   {"/me", "web", "1.0.0", 204},
		"unreadable version": {"/me", "android", "one", 204},
		"app config":         {AppConfigPath, "android", "1.0.0", 204},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newServer()
			s.Use(RequireVersion(android, ios))
			s.Get(tc.path, func(c fiber.Ctx) error { return c.SendStatus(http.StatusNoContent) })
			res := s.do(t, http.MethodGet, tc.path, map[string]string{"X-Platform": tc.platform, "X-App-Version": tc.version})
			require.Equal(t, tc.status, res.status)
			if tc.status == http.StatusUpgradeRequired {
				require.Equal(t, "app_update_required", res.error.Code)
			}
		})
	}
}
