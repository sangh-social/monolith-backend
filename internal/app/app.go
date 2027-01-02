// Package app builds the program from its settings. It is the only package that
// may import every module.
package app

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/gofiber/fiber/v3"

	"github.com/sangh-social/monolith-backend/internal/api"
	"github.com/sangh-social/monolith-backend/internal/authn"
	"github.com/sangh-social/monolith-backend/internal/platform/apperr"
	"github.com/sangh-social/monolith-backend/internal/platform/clock"
	"github.com/sangh-social/monolith-backend/internal/platform/config"
	"github.com/sangh-social/monolith-backend/internal/platform/db"
	"github.com/sangh-social/monolith-backend/internal/platform/httpx"
	"github.com/sangh-social/monolith-backend/internal/platform/mail"
	"github.com/sangh-social/monolith-backend/internal/platform/outbox"
	"github.com/sangh-social/monolith-backend/internal/platform/ratelimit"
)

// requestTimeout leaves time to answer before Lambda ends the request at 10 s.
const requestTimeout = 8 * time.Second

// deepHealthPath checks the database too. Only our own tools can reach it.
const deepHealthPath = "/internal/health/deep"

type deepHealth struct {
	api.Health
	Migration int64 `json:"migration"`
}

// API returns the public API. Routes added after RequireOrigin answer only to
// CloudFront. web carries our requests to Google and Apple.
func API(cfg config.Config, log *slog.Logger, version string, database *db.DB, mailer mail.Mailer, queue outbox.Queue, web http.RoundTripper) (*fiber.App, error) {
	spec, err := api.GetSpec()
	if err != nil {
		return nil, fmt.Errorf("load the API spec: %w", err)
	}
	limiter := ratelimit.New(database, clock.System, ratelimit.DefaultRules())
	_, accounts, err := newModules(cfg, log, database, queue, limiter, mailer, web)
	if err != nil {
		return nil, err
	}
	validate, err := httpx.Validate(spec, accounts.Authenticate)
	if err != nil {
		return nil, err
	}
	handlers := api.NewStrictHandler(&server{
		authnHandlers: authn.NewHandlers(accounts), cfg: cfg, version: version,
	}, nil)
	router := httpx.New(log, clock.System, requestTimeout)

	// Before the origin check, because uptime and warm-up calls skip CloudFront.
	// It checks nothing, so it never wakes the database.
	router.Get(httpx.HealthPath, handlers.GetHealth)

	// Also before it: the smoke test skips CloudFront and has its own secret.
	router.Get(deepHealthPath, httpx.RequireInternal(cfg.InternalSecret.Reveal()), checkDeep(database, version))

	router.Use(httpx.RequireOrigin(cfg.OriginSecret.Reveal(), cfg.OriginSecretPrevious.Reveal()))
	router.Use(httpx.RequireVersion(cfg.AndroidMinVersion, cfg.IOSMinVersion))
	router.Use(validate) // also checks the session, which LimitWrites needs
	router.Use(httpx.LimitWrites(limiter))
	api.RegisterHandlers(router, handlers)
	return router, nil
}

// newModules returns the modules, and the outbox with all their handlers. The API and
// the worker both use it: the API saves a delivery for each handler it knows, and
// the worker runs it. A nil queue runs handlers in this process.
func newModules(cfg config.Config, log *slog.Logger, database *db.DB, queue outbox.Queue, limiter *ratelimit.Limiter, mailer mail.Mailer, web http.RoundTripper) (*outbox.Outbox, *authn.Service, error) {
	jobs := outbox.New(database, queue, clock.System, log)
	accounts := newAccounts(cfg, log, database, jobs, limiter, mailer, web)
	return jobs, accounts, jobs.Register(accounts.Subscriptions()...)
}

func newAccounts(cfg config.Config, log *slog.Logger, database *db.DB, jobs *outbox.Outbox, limiter *ratelimit.Limiter, mailer mail.Mailer, web http.RoundTripper) *authn.Service {
	return authn.New(authn.Deps{
		DB: database, Now: clock.System, Log: log, Limiter: limiter, Mailer: mailer, Jobs: jobs,
		Key: cfg.JWTKey, PreviousKey: cfg.JWTKeyPrevious,
		ReviewEmail: cfg.ReviewAccountEmail, ReviewCode: cfg.ReviewAccountCode,
		GoogleClientIDs: cfg.GoogleClientIDs,
		Apple: authn.AppleSettings{
			ClientID: cfg.AppleClientID, TeamID: cfg.AppleTeamID, KeyID: cfg.AppleKeyID, PrivateKey: cfg.ApplePrivateKey,
			TokenKey: cfg.AppleTokenKey, PreviousTokenKey: cfg.AppleTokenKeyPrevious,
		},
		Web: web,
	})
}

// NewMailer returns the mailer the settings ask for.
func NewMailer(ctx context.Context, cfg config.Config, log *slog.Logger) (mail.Mailer, error) {
	if cfg.MailFrom == "" {
		return mail.Log{Logger: log}, nil
	}
	return mail.NewSES(ctx, cfg.MailFrom)
}

// NewQueue returns SQS, or nil if no queue is set.
func NewQueue(ctx context.Context, cfg config.Config) (outbox.Queue, error) {
	if cfg.QueueURL == "" {
		return nil, nil //nolint:nilnil // no queue is a valid setting
	}
	return outbox.NewSQS(ctx, cfg.QueueURL)
}

// DevToken returns an access token for email, creating the account if needed.
func DevToken(ctx context.Context, cfg config.Config, log *slog.Logger, database *db.DB, email string) (string, error) {
	if !cfg.AllowsDevToken() {
		return "", fmt.Errorf("tokens without a login code are not allowed in %s", cfg.Env)
	}
	result, err := newAccounts(cfg, log, database, nil, nil, nil, nil).SignInForDev(ctx, email)
	return result.Tokens.Access, err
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
		return c.JSON(deepHealth{api.Health{Status: "ok", Version: version}, got})
	}
}
