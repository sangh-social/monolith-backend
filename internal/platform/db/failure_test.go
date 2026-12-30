package db_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sangh-social/monolith-backend/internal/platform/db"
	"github.com/sangh-social/monolith-backend/internal/platform/testdb"
)

// proxy sits between a test and Postgres, so the test can break connections.
type proxy struct {
	address string
	mu      sync.Mutex
	links   []*link
}

type link struct {
	client, server net.Conn
	frozen         atomic.Bool
}

// throughProxy returns a pool whose connections go through a proxy.
func throughProxy(t *testing.T) (*db.DB, *proxy) {
	t.Helper()
	u, err := url.Parse(testdb.Create(t).App)
	require.NoError(t, err)
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	p := &proxy{}
	target := u.Host
	t.Cleanup(func() { _ = ln.Close(); p.cut() })
	go func() {
		for {
			client, err := ln.Accept()
			if err != nil {
				return
			}
			var dialer net.Dialer
			server, err := dialer.DialContext(context.Background(), "tcp", target)
			if err != nil {
				_ = client.Close()
				return
			}
			l := &link{client: client, server: server}
			p.mu.Lock()
			p.links = append(p.links, l)
			p.mu.Unlock()
			go l.copy(server, client)
			go l.copy(client, server)
		}
	}()
	u.Host = ln.Addr().String()
	d := testdb.Open(t, u.String())
	// Runs before the pool closes, which would wait for silent connections.
	t.Cleanup(p.cut)
	return d, p
}

func (l *link) copy(to io.Writer, from io.Reader) {
	buffer := make([]byte, 4096)
	for {
		n, err := from.Read(buffer)
		if err != nil {
			_ = l.client.Close()
			_ = l.server.Close()
			return
		}
		if !l.frozen.Load() {
			_, _ = to.Write(buffer[:n])
		}
	}
}

// freeze makes the open connections go silent, as when a network drops them
// without telling anyone. New ones work.
func (p *proxy) freeze() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, l := range p.links {
		l.frozen.Store(true)
	}
}

// cut closes the open connections.
func (p *proxy) cut() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, l := range p.links {
		_ = l.client.Close()
	}
}

func TestDeadIdleConnectionIsReplaced(t *testing.T) {
	t.Parallel()
	d, p := throughProxy(t)
	countUsers(t, d)
	p.freeze()
	time.Sleep(1100 * time.Millisecond) // pgx checks connections idle for over 1 s

	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	_, err := d.SchemaVersion(ctx)
	require.NoError(t, err)
}

func TestInTxGivesUpOnASilentConnection(t *testing.T) {
	t.Parallel()
	d, p := throughProxy(t)
	boom := errors.New("boom")
	done := make(chan error, 1)
	go func() {
		done <- d.InTx(t.Context(), func(*db.Tx) error {
			p.freeze()
			return boom
		})
	}()
	select {
	case err := <-done:
		require.ErrorIs(t, err, boom)
	case <-time.After(5 * time.Second):
		t.Fatal("the rollback has no limit")
	}
}

func TestLostConnectionIsUnreachable(t *testing.T) {
	t.Parallel()
	const slow = "SELECT pg_sleep(3)::text"
	for name, run := range map[string]func(*testing.T, *db.DB, func()) error{
		"exec": func(t *testing.T, d *db.DB, cut func()) error {
			time.AfterFunc(200*time.Millisecond, cut)
			_, err := d.Exec(t.Context(), slow)
			return err
		},
		"row": func(t *testing.T, d *db.DB, cut func()) error {
			time.AfterFunc(200*time.Millisecond, cut)
			var s string
			return d.QueryRow(t.Context(), slow).Scan(&s)
		},
		"rows": func(t *testing.T, d *db.DB, cut func()) error {
			time.AfterFunc(200*time.Millisecond, cut)
			rows, err := d.Query(t.Context(), slow)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				t.Error("no row should arrive")
			}
			return rows.Err()
		},
		"transaction": func(t *testing.T, d *db.DB, cut func()) error {
			return d.InTx(t.Context(), func(tx *db.Tx) error {
				cut()
				_, err := tx.Exec(t.Context(), "SELECT 1")
				return err
			})
		},
		"commit": func(t *testing.T, d *db.DB, cut func()) error {
			return d.InTx(t.Context(), func(*db.Tx) error { cut(); return nil })
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d, p := throughProxy(t)
			countUsers(t, d)
			err := run(t, d, p.cut)
			require.Error(t, err)
			require.True(t, db.Unreachable(err), "%v", err)
		})
	}

	t.Run("another service failing in a transaction is not the database", func(t *testing.T) {
		t.Parallel()
		err := testdb.New(t).InTx(t.Context(), func(*db.Tx) error { return io.ErrUnexpectedEOF })
		require.ErrorIs(t, err, io.ErrUnexpectedEOF)
		require.False(t, db.Unreachable(err))
	})
}

func TestRefusedLoginIsNotUnreachable(t *testing.T) {
	t.Parallel()
	u, err := url.Parse(testdb.Create(t).App)
	require.NoError(t, err)
	wrongPassword, noDatabase := *u, *u
	wrongPassword.User = url.UserPassword("sangh_app", "wrong")
	noDatabase.Path = "/missing"
	for _, address := range []url.URL{wrongPassword, noDatabase} {
		_, err := testdb.Open(t, address.String()).SchemaVersion(t.Context())
		require.Error(t, err)
		require.False(t, db.Unreachable(err), "%v", err)
	}
}

func TestMigrationsTakeTurns(t *testing.T) {
	t.Parallel()
	address := testdb.CreateEmpty(t).Migrator
	const deploys = 4
	results := make(chan error, deploys)
	for range deploys {
		go func() {
			m, err := db.NewMigrator(address, slog.New(slog.DiscardHandler))
			if err != nil {
				results <- err
				return
			}
			results <- errors.Join(m.Up(t.Context()), m.Close())
		}()
	}
	for range deploys {
		require.NoError(t, <-results)
	}
}

func TestFailedMigrationLogsWhatWasApplied(t *testing.T) {
	t.Parallel()
	files := fstest.MapFS{
		"00001_good.sql": {Data: []byte("-- +goose Up\nCREATE SCHEMA good;\n")},
		"00002_bad.sql":  {Data: []byte("-- +goose Up\nSELECT nonsense;\n")},
	}
	var logs bytes.Buffer
	m, err := db.NewMigratorFS(testdb.CreateEmpty(t).Migrator, files, slog.New(slog.NewTextHandler(&logs, nil)))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, m.Close()) })
	require.ErrorContains(t, m.Up(t.Context()), "nonsense")
	require.Contains(t, logs.String(), "file=00001_good.sql")
	require.NotContains(t, logs.String(), "00002_bad.sql")
}
