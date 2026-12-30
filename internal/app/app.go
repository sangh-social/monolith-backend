// Package app builds the program from its settings. It is the only package that
// may import every module.
package app

import (
	"log/slog"
	"time"

	"github.com/gofiber/fiber/v3"

	"github.com/sangh-social/monolith-backend/internal/platform/apperr"
	"github.com/sangh-social/monolith-backend/internal/platform/clock"
	"github.com/sangh-social/monolith-backend/internal/platform/config"
	"github.com/sangh-social/monolith-backend/internal/platform/db"
	"github.com/sangh-social/monolith-backend/internal/platform/httpx"
)

// requestTimeout leaves time to answer before Lambda ends the request at 10 s.
const requestTimeout = 8 * time.Second

type health struct {
	Status  string `json:"status"`
	Version string `json:"version"`
}

// deepHealthPath checks the database too. Only our own tools can reach it.
const deepHealthPath = "/internal/health/deep"

type deepHealth struct {
	health
	Migration int64 `json:"migration"`
}

// API returns the public API. Routes added after RequireOrigin answer only to
// CloudFront.
func API(cfg config.Config, log *slog.Logger, version string, database *db.DB) *fiber.App {
	api := httpx.New(log, clock.System, requestTimeout)

	// Before the origin check, because uptime and warm-up calls skip CloudFront.
	// It checks nothing, so it never wakes the database.
	api.Get(httpx.HealthPath, func(c fiber.Ctx) error {
		return c.JSON(health{Status: "ok", Version: version})
	})

	// Also before it: the smoke test skips CloudFront and has its own secret.
	api.Get(deepHealthPath, httpx.RequireInternal(cfg.InternalSecret.Reveal()), checkDeep(database, version))

	api.Use(httpx.RequireOrigin(cfg.OriginSecret.Reveal(), cfg.OriginSecretPrevious.Reveal()))
	return api
}

// checkDeep fails unless the database answers and its newest migration is the one
// this build was made with. After a code rollback they differ, because migrations
// stay.
func checkDeep(database *db.DB, version string) fiber.Handler {
	return func(c fiber.Ctx) error {
		want, err := db.BuildVersion()
		if err != nil {
			return err
		}
		got, err := database.SchemaVersion(c.Context())
		if err != nil {
			return err
		}
		if got != want {
			return apperr.Unavailable("migration_mismatch", "The database and the build have different migrations.").
				WithDetails(map[string]any{"database": got, "build": want})
		}
		return c.JSON(deepHealth{health{Status: "ok", Version: version}, got})
	}
}
