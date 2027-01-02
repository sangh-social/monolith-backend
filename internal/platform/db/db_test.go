package db_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/require"

	"github.com/sangh-social/monolith-backend/internal/platform/db"
	"github.com/sangh-social/monolith-backend/internal/platform/testdb"
)

const (
	codeInsufficientPrivilege = "42501"
	insertUser                = "INSERT INTO authn.users (id) VALUES ($1)"
)

func addUser(t *testing.T, d *db.DB) uuid.UUID {
	t.Helper()
	id := uuid.New()
	_, err := d.Exec(t.Context(), insertUser, id)
	require.NoError(t, err)
	return id
}

func countUsers(t *testing.T, d *db.DB) int {
	t.Helper()
	var n int
	require.NoError(t, d.QueryRow(t.Context(), "SELECT count(*) FROM authn.users").Scan(&n))
	return n
}

func texts(t *testing.T, d *db.DB, sql string) []string {
	t.Helper()
	rows, err := d.Query(t.Context(), sql)
	require.NoError(t, err)
	list, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	return list
}

func requireRefused(t *testing.T, err error) {
	t.Helper()
	var pg *pgconn.PgError
	require.ErrorAs(t, err, &pg)
	require.Equal(t, codeInsufficientPrivilege, pg.Code, pg.Message)
}

func TestMigrationsUpDownUp(t *testing.T) {
	t.Parallel()
	created := testdb.CreateEmpty(t)
	m, err := db.NewMigrator(created.Migrator, slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, m.Close()) })
	owner := testdb.Open(t, created.Migrator)
	want, err := db.BuildVersion()
	require.NoError(t, err)
	require.Positive(t, want)

	version := func() int64 {
		v, err := owner.SchemaVersion(t.Context())
		require.NoError(t, err)
		return v
	}
	// Everything of ours, leaving out goose's own table.
	leftovers := func() []string {
		return texts(t, owner, `
			SELECT nspname::text FROM pg_namespace
			WHERE nspname NOT LIKE 'pg\_%' AND nspname NOT IN ('public', 'information_schema')
			UNION ALL SELECT relname::text FROM pg_class
			WHERE relnamespace = 'public'::regnamespace AND relname NOT LIKE 'goose\_db\_version%'
			UNION ALL SELECT extname::text FROM pg_extension WHERE extname <> 'plpgsql'`)
	}

	require.Zero(t, version(), "a database that was never migrated")
	require.NoError(t, m.Up(t.Context()))
	require.Equal(t, want, version())
	require.NoError(t, m.Up(t.Context()), "a second run does nothing")

	for version() > 0 {
		require.NoError(t, m.Down(t.Context()))
	}
	require.Empty(t, leftovers())
	require.NoError(t, m.Down(t.Context()), "nothing left to undo")

	require.NoError(t, m.Up(t.Context()))
	require.Equal(t, want, version())
}

func TestAppPermissions(t *testing.T) {
	t.Parallel()
	d := testdb.New(t)
	addUser(t, d)

	for name, sql := range map[string]string{
		"delete a user":       "DELETE FROM authn.users",
		"delete an identity":  "DELETE FROM authn.auth_identities",
		"truncate":            "TRUNCATE authn.users CASCADE",
		"create a table":      "CREATE TABLE authn.extra (id int)",
		"create in public":    "CREATE TABLE public.extra (id int)",
		"create a schema":     "CREATE SCHEMA extra",
		"change an event":     "UPDATE platform.outbox SET event = 'x'",
		"rewrite the version": "UPDATE public.goose_db_version SET version_id = 99",
	} {
		_, err := d.Exec(t.Context(), sql)
		require.Error(t, err, name)
		requireRefused(t, err)
	}
	require.Equal(t, 1, countUsers(t, d))

	// A new table here needs a reason: user content is only ever soft-deleted.
	deletable := texts(t, d, `
		SELECT schemaname || '.' || tablename FROM pg_tables
		WHERE schemaname NOT IN ('pg_catalog', 'information_schema')
		  AND has_table_privilege('sangh_app', format('%I.%I', schemaname, tablename), 'DELETE')`)
	require.ElementsMatch(t, []string{
		"authn.login_codes", "authn.sessions", "authn.devices",
		"platform.outbox", "platform.outbox_deliveries",
		"platform.idempotency_keys", "platform.rate_limits",
	}, deletable)
}

func TestAppTimeouts(t *testing.T) {
	t.Parallel()
	d := testdb.New(t)
	for setting, want := range map[string]string{
		"statement_timeout":                   "5s",
		"lock_timeout":                        "3s",
		"idle_in_transaction_session_timeout": "10s",
	} {
		var got string
		require.NoError(t, d.QueryRow(t.Context(), "SELECT current_setting($1)", setting).Scan(&got))
		require.Equal(t, want, got, setting)
	}
}

// Modules turn constraint names into error codes, so each must be chosen by us.
func TestConstraintAndIndexNames(t *testing.T) {
	t.Parallel()
	d := testdb.New(t)
	names := texts(t, d, `
		SELECT CASE c.contype WHEN 'p' THEN 'pk' WHEN 'u' THEN 'uq' WHEN 'f' THEN 'fk' WHEN 'c' THEN 'ck' ELSE '?' END
		       || ' ' || c.conname
		FROM pg_constraint c JOIN pg_namespace n ON n.oid = c.connamespace
		WHERE n.nspname NOT IN ('pg_catalog', 'information_schema', 'public')
		  AND c.contype <> 'n' -- NOT NULL, which Postgres names by itself
		UNION ALL
		SELECT CASE WHEN i.indisunique THEN 'uq' ELSE 'ix' END || ' ' || r.relname
		FROM pg_index i JOIN pg_class r ON r.oid = i.indexrelid JOIN pg_namespace n ON n.oid = r.relnamespace
		WHERE n.nspname NOT IN ('pg_catalog', 'pg_toast', 'information_schema', 'public')
		  AND NOT EXISTS (SELECT 1 FROM pg_constraint c WHERE c.conindid = i.indexrelid)`)
	require.NotEmpty(t, names)
	for _, line := range names {
		prefix, name, _ := strings.Cut(line, " ")
		require.True(t, strings.HasPrefix(name, prefix+"_"), "%s should start with %s_", name, prefix)
	}
}

func TestConstraint(t *testing.T) {
	t.Parallel()
	d := testdb.New(t)
	id := addUser(t, d)
	_, err := d.Exec(t.Context(), insertUser, id)
	require.Equal(t, "pk_users", db.Constraint(fmt.Errorf("add user: %w", err)))
	_, err = d.Exec(t.Context(), "UPDATE authn.users SET handle = 'Capital'")
	require.Equal(t, "ck_users_handle", db.Constraint(err))
	_, err = d.Exec(t.Context(), "SELECT nonsense")
	require.Error(t, err)
	require.Empty(t, db.Constraint(err))
	require.Empty(t, db.Constraint(nil))
}

func TestInTxCommitsOrRollsBack(t *testing.T) {
	t.Parallel()
	d := testdb.New(t)
	var after, seen int
	add := func(result error) error {
		return d.InTx(t.Context(), func(tx *db.Tx) error {
			tx.AfterCommit(func(ctx context.Context) {
				after++
				_ = d.QueryRow(ctx, "SELECT count(*) FROM authn.users").Scan(&seen)
			})
			_, err := tx.Exec(t.Context(), insertUser, uuid.New())
			return errors.Join(err, result)
		})
	}
	boom := errors.New("boom")
	require.ErrorIs(t, add(boom), boom)
	require.Zero(t, countUsers(t, d))
	require.Zero(t, after)

	require.NoError(t, add(nil))
	require.Equal(t, 1, countUsers(t, d))
	require.Equal(t, 1, after)
	require.Equal(t, 1, seen, "it runs once the change is visible")
}

func TestInTxAfterCommitOutlivesTheRequest(t *testing.T) {
	t.Parallel()
	d := testdb.New(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ran := false
	require.NoError(t, d.InTx(ctx, func(tx *db.Tx) error {
		tx.AfterCommit(func(context.Context) { cancel() })
		tx.AfterCommit(func(ctx context.Context) { ran = ctx.Err() == nil })
		return nil
	}))
	require.True(t, ran)
}

func TestInTxReruns(t *testing.T) {
	t.Parallel()
	d := testdb.New(t)
	for code, want := range map[string]int{
		"40P01": 4, // the first run and 3 more
		"40001": 4,
		"23505": 1,
		"55P03": 1, // lock timeout: waiting again would only be slower
	} {
		runs := 0
		err := d.InTx(t.Context(), func(*db.Tx) error {
			runs++
			return fmt.Errorf("wrapped: %w", &pgconn.PgError{Code: code})
		})
		require.ErrorContains(t, err, code)
		require.Equal(t, want, runs, code)
	}

	t.Run("not after the request ends", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		runs := 0
		err := d.InTx(ctx, func(*db.Tx) error {
			runs++
			cancel()
			return &pgconn.PgError{Code: "40P01"}
		})
		require.Error(t, err)
		require.Equal(t, 1, runs)
	})
}

func TestInTxSurvivesARealDeadlock(t *testing.T) {
	t.Parallel()
	d := testdb.New(t)
	a, b := addUser(t, d), addUser(t, d)

	var runs, after atomic.Int32
	var bothHoldOne sync.WaitGroup
	bothHoldOne.Add(2)
	lockBoth := func(first, second uuid.UUID) error {
		firstRun := true
		return d.InTx(t.Context(), func(tx *db.Tx) error {
			runs.Add(1)
			tx.AfterCommit(func(context.Context) { after.Add(1) })
			const lock = "UPDATE authn.users SET bio = coalesce(bio, '') || 'x' WHERE id = $1"
			if _, err := tx.Exec(t.Context(), lock, first); err != nil {
				return err
			}
			if firstRun {
				firstRun = false
				bothHoldOne.Done()
				bothHoldOne.Wait()
			}
			_, err := tx.Exec(t.Context(), lock, second)
			return err
		})
	}
	results := make(chan error, 2)
	go func() { results <- lockBoth(a, b) }()
	go func() { results <- lockBoth(b, a) }()
	require.NoError(t, <-results)
	require.NoError(t, <-results)

	require.Greater(t, runs.Load(), int32(2), "one of them ran again")
	require.Equal(t, int32(2), after.Load(), "once for each commit")
	require.Equal(t, []string{"xx", "xx"}, texts(t, d, "SELECT bio FROM authn.users"), "each change applied once")
}

func TestUnreachable(t *testing.T) {
	t.Parallel()
	// Opening works although nothing listens there: the pool connects later.
	d, err := db.Open(t.Context(), "postgres://u:hunter2@"+closedPort(t)+"/x?sslmode=disable", db.PoolSize)
	require.NoError(t, err)
	t.Cleanup(d.Close)

	_, err = d.SchemaVersion(t.Context())
	require.True(t, db.Unreachable(err), err)
	require.NotContains(t, err.Error(), "hunter2")
	err = d.InTx(t.Context(), func(*db.Tx) error { return nil })
	require.True(t, db.Unreachable(err), err)

	for code, want := range map[string]bool{"08006": true, "57P01": true, "57P03": true, "53300": true, "57014": false, "23505": false} {
		require.Equal(t, want, db.Unreachable(&pgconn.PgError{Code: code}), code)
	}
	require.False(t, db.Unreachable(errors.New("other")))
	require.False(t, db.Unreachable(nil))
}

func TestBadAddressIsNotPrinted(t *testing.T) {
	t.Parallel()
	const bad = "postgres://u:hunter2@host:notaport/x"
	_, err := db.Open(t.Context(), bad, db.PoolSize)
	require.EqualError(t, err, "the database address is not valid")
	_, err = db.NewMigrator(bad, slog.New(slog.DiscardHandler))
	require.EqualError(t, err, "the database address is not valid")
}

// closedPort returns a local address where nothing listens.
func closedPort(t *testing.T) string {
	t.Helper()
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer func() { require.NoError(t, ln.Close()) }()
	return ln.Addr().String()
}
