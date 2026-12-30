package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/sangh-social/monolith-backend/migrations"
)

// Migrator runs the migrations built into the program. It signs in as
// sangh_migrator, the only user that may change the schema.
type Migrator struct {
	conn  *sql.DB
	goose *goose.Provider
	log   *slog.Logger
}

// NewMigrator prepares the migrations; it does not connect yet.
func NewMigrator(address string, log *slog.Logger) (*Migrator, error) {
	cfg, err := pgx.ParseConfig(address)
	if err != nil {
		// Its text can quote the address, which holds a password.
		return nil, errors.New("the database address is not valid")
	}
	cfg.ConnectTimeout = connectTimeout
	conn := stdlib.OpenDB(*cfg)
	provider, err := goose.NewProvider(goose.DialectPostgres, conn, migrations.FS)
	if err != nil {
		return nil, errors.Join(fmt.Errorf("read migrations: %w", err), conn.Close())
	}
	return &Migrator{conn: conn, goose: provider, log: log}, nil
}

// Close closes the connection.
func (m *Migrator) Close() error { return m.conn.Close() }

// Up runs every migration that has not run yet.
func (m *Migrator) Up(ctx context.Context) error {
	results, err := m.goose.Up(ctx)
	for _, r := range results {
		m.logResult(ctx, r)
	}
	if err != nil {
		return fmt.Errorf("migrate up: %w", err)
	}
	if len(results) == 0 {
		m.log.InfoContext(ctx, "nothing to migrate")
	}
	return nil
}

// Down undoes the newest migration, and its data with it.
func (m *Migrator) Down(ctx context.Context) error {
	result, err := m.goose.Down(ctx)
	if errors.Is(err, goose.ErrNoNextVersion) {
		m.log.InfoContext(ctx, "nothing to undo")
		return nil
	}
	if err != nil {
		return fmt.Errorf("migrate down: %w", err)
	}
	m.logResult(ctx, result)
	return nil
}

// Status logs whether each migration has run.
func (m *Migrator) Status(ctx context.Context) error {
	statuses, err := m.goose.Status(ctx)
	if err != nil {
		return fmt.Errorf("migrate status: %w", err)
	}
	for _, s := range statuses {
		m.log.InfoContext(ctx, "migration", "file", s.Source.Path, "state", string(s.State))
	}
	return nil
}

func (m *Migrator) logResult(ctx context.Context, r *goose.MigrationResult) {
	m.log.InfoContext(ctx, "migrated", "file", r.Source.Path, "direction", r.Direction, "ms", r.Duration.Milliseconds())
}
