// Package testdb gives each test its own Postgres database, so tests can run in
// parallel. It uses the postgres-test service that `make test` starts.
//
// The migrations run once, in a template database; each test gets a copy, which
// takes milliseconds.
package testdb

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"log/slog"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/sangh-social/monolith-backend/internal/platform/db"
	"github.com/sangh-social/monolith-backend/migrations"
)

const (
	host     = "127.0.0.1:5433"
	admin    = "sangh"
	migrator = "sangh_migrator"
	app      = "sangh_app"

	// poolSize is larger than in production, so a test can run several
	// transactions at once.
	poolSize = 10
	// templateLock stops two test programs building the template together.
	templateLock = 7264201
)

// Database holds the addresses of one test's database.
type Database struct {
	App      string // signs in as the API does
	Migrator string // may change the schema
}

// New returns a connection to a fresh, migrated database, with the permissions
// the API has. The test is skipped with -short.
func New(t testing.TB) *db.DB {
	t.Helper()
	return Open(t, Create(t).App)
}

// Open connects to a test database and closes it when the test ends.
func Open(t testing.TB, address string) *db.DB {
	t.Helper()
	d, err := db.Open(t.Context(), address, poolSize)
	require.NoError(t, err)
	t.Cleanup(d.Close)
	return d
}

// Create makes a fresh, migrated database.
func Create(t testing.TB) Database {
	t.Helper()
	skipShort(t)
	name, err := template()
	require.NoError(t, err)
	return create(t, name)
}

// CreateEmpty makes a database in which no migration has run.
func CreateEmpty(t testing.TB) Database {
	t.Helper()
	skipShort(t)
	return create(t, "template1")
}

func skipShort(t testing.TB) {
	t.Helper()
	if testing.Short() {
		t.Skip("needs Postgres")
	}
}

func create(t testing.TB, template string) Database {
	t.Helper()
	name := "test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	require.NoError(t, asAdmin(t.Context(), func(ctx context.Context, c *pgx.Conn) error {
		return createDatabase(ctx, c, name, template)
	}))
	t.Cleanup(func() {
		// t.Context has already ended here.
		require.NoError(t, asAdmin(context.Background(), func(ctx context.Context, c *pgx.Conn) error {
			_, err := c.Exec(ctx, "DROP DATABASE "+name+" WITH (FORCE)")
			return err
		}))
	})
	return Database{App: address(app, name), Migrator: address(migrator, name)}
}

// template returns the name of the migrated database, building it if needed. The
// name has a hash of the migrations, so changing one builds a new template.
var template = sync.OnceValues(func() (string, error) {
	hash, err := migrationsHash()
	if err != nil {
		return "", err
	}
	name := "template_" + hash
	return name, asAdmin(context.Background(), func(ctx context.Context, c *pgx.Conn) error {
		// Released when this connection closes.
		if _, err := c.Exec(ctx, "SELECT pg_advisory_lock($1)", templateLock); err != nil {
			return err
		}
		var exists bool
		err := c.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM pg_database WHERE datname = $1)", name).Scan(&exists)
		if err != nil || exists {
			return err
		}
		// Renamed only once it is complete, so a failure leaves nothing that
		// looks ready.
		building := name + "_building"
		if _, err := c.Exec(ctx, "DROP DATABASE IF EXISTS "+building+" WITH (FORCE)"); err != nil {
			return err
		}
		if err := createDatabase(ctx, c, building, "template1"); err != nil {
			return err
		}
		if err := migrate(ctx, address(migrator, building)); err != nil {
			return err
		}
		_, err = c.Exec(ctx, "ALTER DATABASE "+building+" RENAME TO "+name)
		return err
	})
})

func migrate(ctx context.Context, address string) error {
	m, err := db.NewMigrator(address, slog.New(slog.DiscardHandler))
	if err != nil {
		return err
	}
	if err := m.Up(ctx); err != nil {
		_ = m.Close()
		return err
	}
	return m.Close()
}

func migrationsHash() (string, error) {
	files, err := fs.Glob(migrations.FS, "*.sql")
	if err != nil {
		return "", err
	}
	h := sha256.New()
	for _, file := range files {
		content, err := fs.ReadFile(migrations.FS, file)
		if err != nil {
			return "", err
		}
		_, _ = fmt.Fprintf(h, "%s %d\n%s", file, len(content), content)
	}
	return hex.EncodeToString(h.Sum(nil))[:16], nil
}

func createDatabase(ctx context.Context, c *pgx.Conn, name, template string) error {
	_, err := c.Exec(ctx, "CREATE DATABASE "+name+" OWNER "+migrator+" TEMPLATE "+template)
	return err
}

func asAdmin(ctx context.Context, f func(context.Context, *pgx.Conn) error) error {
	c, err := pgx.Connect(ctx, address(admin, admin))
	if err != nil {
		return fmt.Errorf("the test database is not running; start it with `make test-db`: %w", err)
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	return f(ctx, c)
}

// address returns a local address. Each local user's password is its own name.
func address(user, database string) string {
	u := url.URL{Scheme: "postgres", User: url.UserPassword(user, user), Host: host, Path: database, RawQuery: "sslmode=disable"}
	return u.String()
}
