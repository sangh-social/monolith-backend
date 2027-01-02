// Command sangh is the whole backend: one program, one Docker image.
//
//	sangh api                      serve the API
//	sangh worker                   run background jobs, one queue batch per request
//	sangh migrate up|down|status   change the database schema
//	sangh token <email>            print an access token, for local work only
//	sangh version                  print the build version
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"

	"github.com/gofiber/fiber/v3"

	"github.com/sangh-social/monolith-backend/internal/app"
	"github.com/sangh-social/monolith-backend/internal/platform/config"
	"github.com/sangh-social/monolith-backend/internal/platform/db"
	"github.com/sangh-social/monolith-backend/internal/platform/httpx"
	"github.com/sangh-social/monolith-backend/internal/platform/logging"
)

// version is the git commit, set at build time with -ldflags.
var version = "dev"

var errUsage = errors.New("usage: sangh api | worker | migrate up|down|status | token <email> | version")

func main() {
	// Lambda, Docker and air stop the program with SIGTERM or an interrupt.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, os.Args[1:], os.Stdout)
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, "sangh:", err)
		os.Exit(1)
	}
}

// run holds the program's logic so tests can call it without starting a process.
func run(ctx context.Context, args []string, out io.Writer) error {
	if len(args) == 2 && args[0] == "migrate" {
		return runMigrate(ctx, args[1], out)
	}
	if len(args) == 2 && args[0] == "token" {
		return runToken(ctx, args[1], out)
	}
	if len(args) != 1 {
		return errUsage
	}
	switch args[0] {
	case "api":
		return serve(ctx, out, func(ctx context.Context, cfg config.Config, log *slog.Logger, version string, database *db.DB) (*fiber.App, error) {
			mailer, err := app.NewMailer(ctx, cfg, log)
			if err != nil {
				return nil, err
			}
			queue, err := app.NewQueue(ctx, cfg)
			if err != nil {
				return nil, err
			}
			return app.API(cfg, log, version, database, mailer, queue, http.DefaultTransport) //nolint:contextcheck // each request brings its own
		})
	case "worker":
		return serve(ctx, out, func(ctx context.Context, cfg config.Config, log *slog.Logger, version string, database *db.DB) (*fiber.App, error) {
			return app.Worker(ctx, cfg, log, version, database, http.DefaultTransport)
		})
	case "version":
		_, err := fmt.Fprintln(out, version)
		return err
	default:
		return fmt.Errorf("unknown command %q: %w", args[0], errUsage)
	}
}

// builder makes the API or the worker.
type builder func(context.Context, config.Config, *slog.Logger, string, *db.DB) (*fiber.App, error)

// serve runs the API or the worker until ctx ends.
func serve(ctx context.Context, out io.Writer, build builder) error {
	cfg, err := config.Load(ctx)
	if err != nil {
		return fmt.Errorf("settings:\n%w", err)
	}
	log := logging.New(out, cfg.LogLevel, string(cfg.LogFormat), version)

	database, err := db.Open(ctx, cfg.DatabaseURL.Reveal(), db.PoolSize)
	if err != nil {
		return fmt.Errorf("DATABASE_URL: %w", err)
	}
	defer database.Close() // after Serve, so running requests can finish

	server, err := build(ctx, cfg, log, version, database)
	if err != nil {
		return err
	}
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", net.JoinHostPort(cfg.Host, strconv.Itoa(int(cfg.Port))))
	if err != nil {
		return err
	}
	return httpx.Serve(ctx, server, ln, log)
}

// runToken prints only the token, so a script can use it. It signs in as anyone,
// so it works only in dev.
func runToken(ctx context.Context, email string, out io.Writer) error {
	cfg, err := config.Load(ctx)
	if err != nil {
		return fmt.Errorf("settings:\n%w", err)
	}
	database, err := db.Open(ctx, cfg.DatabaseURL.Reveal(), db.PoolSize)
	if err != nil {
		return fmt.Errorf("DATABASE_URL: %w", err)
	}
	defer database.Close()
	token, err := app.DevToken(ctx, cfg, slog.New(slog.DiscardHandler), database, email)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(out, token)
	return err
}

// runMigrate changes the database schema. A deploy runs it before the new code
// goes live; the API never does.
func runMigrate(ctx context.Context, command string, out io.Writer) (err error) {
	var action func(*db.Migrator, context.Context) error
	switch command {
	case "up":
		action = (*db.Migrator).Up
	case "down":
		action = (*db.Migrator).Down
	case "status":
		action = (*db.Migrator).Status
	default:
		return fmt.Errorf("unknown migrate command %q: %w", command, errUsage)
	}

	cfg, err := config.LoadMigrate()
	if err != nil {
		return fmt.Errorf("settings:\n%w", err)
	}
	if command == "down" && !cfg.AllowsDown() {
		return fmt.Errorf("migrate down is not allowed in %s; write a new migration instead", cfg.Env)
	}
	m, err := db.NewMigrator(cfg.DatabaseURL.Reveal(), logging.New(out, cfg.LogLevel, string(cfg.LogFormat), version))
	if err != nil {
		return fmt.Errorf("MIGRATOR_DATABASE_URL: %w", err)
	}
	defer func() { err = errors.Join(err, m.Close()) }()
	return action(m, ctx)
}
