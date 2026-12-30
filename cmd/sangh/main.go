// Command sangh is the whole backend: one program, one Docker image.
//
//	sangh api       serve the API
//	sangh version   print the build version
//
// The migrate and worker commands arrive with tasks B4 and B6.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"strconv"
	"syscall"

	"github.com/sangh-social/monolith-backend/internal/app"
	"github.com/sangh-social/monolith-backend/internal/platform/config"
	"github.com/sangh-social/monolith-backend/internal/platform/httpx"
	"github.com/sangh-social/monolith-backend/internal/platform/logging"
)

// version is the git commit, set at build time with -ldflags.
var version = "dev"

var errUsage = errors.New("usage: sangh api | version")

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
	if len(args) != 1 {
		return errUsage
	}
	switch args[0] {
	case "api":
		return runAPI(ctx, out)
	case "version":
		_, err := fmt.Fprintln(out, version)
		return err
	default:
		return fmt.Errorf("unknown command %q: %w", args[0], errUsage)
	}
}

// runAPI serves the API until ctx ends.
func runAPI(ctx context.Context, out io.Writer) error {
	cfg, err := config.Load(ctx)
	if err != nil {
		return fmt.Errorf("settings:\n%w", err)
	}
	log := logging.New(out, cfg.LogLevel, string(cfg.LogFormat), version)

	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", net.JoinHostPort(cfg.Host, strconv.Itoa(int(cfg.Port))))
	if err != nil {
		return err
	}
	return httpx.Serve(ctx, app.API(cfg, log, version), ln, log)
}
