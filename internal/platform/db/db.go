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

// connectTimeout leaves time to answer before the API's own 10 s limit.
const connectTimeout = 5 * time.Second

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
	return d.pool.Exec(ctx, sql, args...)
}

// Query runs a statement that returns rows.
func (d *DB) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	return d.pool.Query(ctx, sql, args...)
}

// QueryRow runs a statement that returns at most one row.
func (d *DB) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return d.pool.QueryRow(ctx, sql, args...)
}
