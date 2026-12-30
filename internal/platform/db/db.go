// Package db connects to Postgres, runs transactions and runs migrations.
//
// Neon's pooler hands the connection to someone else after each transaction, so
// code must not rely on session state: no LISTEN, SET or session advisory locks.
// Row locks inside a transaction work normally.
package db

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// PoolSize is how many connections one instance opens. A Lambda instance serves
// one request at a time; the second is for work started inside that request.
const PoolSize = 2

const (
	// connectTimeout is for each address the host name has, not for all of them;
	// the request's own deadline limits the total.
	connectTimeout = 5 * time.Second
	// pingTimeout limits the check of a connection that has been idle. One that
	// died while Lambda was frozen never answers, and is then replaced.
	pingTimeout = time.Second
)

// DB is the shared connection pool. It satisfies the DBTX interface that sqlc
// generates; use InTx for anything that writes more than one row.
type DB struct {
	pool *pgxpool.Pool
}

// Open prepares the pool but does not connect: the first query does. So neither
// starting the program nor /healthz wakes a sleeping database.
func Open(ctx context.Context, address string, poolSize int32) (*DB, error) {
	cfg, err := pgxpool.ParseConfig(address)
	if err != nil {
		// Its text can quote the address, which holds a password.
		return nil, errors.New("the database address is not valid")
	}
	cfg.MaxConns = poolSize
	cfg.ConnConfig.ConnectTimeout = connectTimeout
	cfg.PingTimeout = pingTimeout
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	return &DB{pool: pool}, nil
}

// Close waits for running queries, then closes every connection.
func (d *DB) Close() { d.pool.Close() }

// Exec runs a statement that returns no rows.
func (d *DB) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	tag, err := d.pool.Exec(ctx, sql, args...)
	return tag, markLost(ctx, err)
}

// Query runs a statement that returns rows.
func (d *DB) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	r, err := d.pool.Query(ctx, sql, args...)
	return rows{r, ctx}, markLost(ctx, err)
}

// QueryRow runs a statement that returns at most one row.
func (d *DB) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return row{d.pool.QueryRow(ctx, sql, args...), ctx}
}

// rows and row report a lost connection while results are being read.
type rows struct {
	pgx.Rows
	ctx context.Context
}

func (r rows) Err() error { return markLost(r.ctx, r.Rows.Err()) }

type row struct {
	pgx.Row
	ctx context.Context
}

func (r row) Scan(dest ...any) error { return markLost(r.ctx, r.Row.Scan(dest...)) }
