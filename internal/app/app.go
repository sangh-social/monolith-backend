// Package app builds the program from its settings. It is the only package that
// may import every module.
package app

import (
	"log/slog"

	"github.com/gofiber/fiber/v3"

	"github.com/sangh-social/monolith-backend/internal/platform/clock"
	"github.com/sangh-social/monolith-backend/internal/platform/config"
	"github.com/sangh-social/monolith-backend/internal/platform/httpx"
)

type health struct {
	Status  string `json:"status"`
	Version string `json:"version"`
}

// API returns the public API. Routes added after RequireOrigin answer only to
// CloudFront.
func API(cfg config.Config, log *slog.Logger, version string) *fiber.App {
	api := httpx.New(log, clock.System)

	// Before the origin check, because uptime and warm-up calls skip CloudFront.
	// It checks nothing, so it never wakes the database.
	api.Get(httpx.HealthPath, func(c fiber.Ctx) error {
		return c.JSON(health{Status: "ok", Version: version})
	})

	api.Use(httpx.RequireOrigin(cfg.OriginSecret.Reveal(), cfg.OriginSecretPrevious.Reveal()))
	return api
}
