package db

import (
	"context"
	"fmt"
	"math/rand/v2"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	maxReruns    = 3
	rerunBackoff = 20 * time.Millisecond // doubles on each rerun

	rollbackTimeout = 2 * time.Second
)

// Tx is a running transaction. Pass it to a store's New.
type Tx struct {
	pgx.Tx
	afterCommit []func(context.Context)
}

// AfterCommit runs f once the transaction has committed, and never if it rolls
// back. Use it for what a rollback cannot undo, such as sending an email. f must
// deal with its own failures and never panic: the change is already saved, and an
// error now would make the client repeat it.
func (t *Tx) AfterCommit(f func(context.Context)) {
	t.afterCommit = append(t.afterCommit, f)
}

// InTx runs fn in a transaction. It commits if fn returns nil and rolls back
// otherwise. To keep a write although the request fails, such as counting a
// wrong login code, return nil and report the failure through a variable.
//
// If Postgres ends the transaction to break a deadlock, InTx runs fn again, up to
// 3 times. So fn may only use tx: no email, HTTP call or change to a variable
// that a second run would get wrong. Do not call InTx inside fn; that needs a
// second connection and can wait forever.
//
// Lock order: the group row first, then proposal, then membership and role rows,
// then anything else.
func (d *DB) InTx(ctx context.Context, fn func(tx *Tx) error) error {
	for rerun := 0; ; rerun++ {
		err := d.runTx(ctx, fn)
		if err == nil || rerun == maxReruns || !isDeadlock(err) {
			return err
		}
		if !sleep(ctx, backoff(rerun)) {
			return err
		}
	}
}

func (d *DB) runTx(ctx context.Context, fn func(tx *Tx) error) error {
	ptx, err := d.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin transaction: %w", markLost(ctx, err))
	}
	// After a commit this does nothing. It must also run when ctx has ended, or
	// the connection would go back to the pool with a transaction open.
	// If the server does not answer in time, pgx closes the connection instead.
	defer func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), rollbackTimeout)
		defer cancel()
		_ = ptx.Rollback(ctx)
	}()

	tx := &Tx{Tx: ptx}
	if err := fn(tx); err != nil {
		if ptx.Conn().IsClosed() {
			return markLost(ctx, err)
		}
		return err
	}
	if err := ptx.Commit(ctx); err != nil {
		return fmt.Errorf("commit transaction: %w", markLost(ctx, err))
	}
	// The change is saved, so these run even if the client has gone.
	for _, f := range tx.afterCommit {
		f(context.WithoutCancel(ctx))
	}
	return nil
}

// backoff is random, so two transactions that collided do not collide again.
func backoff(rerun int) time.Duration {
	longest := rerunBackoff << rerun
	return longest/2 + rand.N(longest/2) //nolint:gosec // timing, not security
}

// sleep reports whether it waited the whole time, rather than ctx ending.
func sleep(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-ctx.Done():
		return false
	}
}
