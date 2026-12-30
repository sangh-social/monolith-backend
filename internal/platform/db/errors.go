package db

import (
	"context"
	"errors"
	"io"
	"net"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"
)

// Postgres error codes: https://www.postgresql.org/docs/17/errcodes-appendix.html
const (
	classConnection    = "08"
	classConstraint    = "23"
	classLogin         = "28"
	codeNoDatabase     = "3D000"
	codeSerialization  = "40001"
	codeDeadlock       = "40P01"
	codeUndefinedTable = "42P01"
	codeLocked         = "55P03"
	codeTooManyClients = "53300"
	codeAdminShutdown  = "57P01"
	codeCrashShutdown  = "57P02"
	codeCannotConnect  = "57P03"
)

// Unreachable reports whether err means the database could not be reached, as
// opposed to a query that failed. Trying again later may work. A refused login or
// a missing database is not that: only a change of settings fixes it.
func Unreachable(err error) bool {
	var lost *lostError
	if errors.As(err, &lost) {
		return true
	}
	switch code := sqlState(err); {
	case code == codeTooManyClients, code == codeAdminShutdown, code == codeCrashShutdown,
		code == codeCannotConnect, strings.HasPrefix(code, classConnection):
		return true
	case code == codeNoDatabase, strings.HasPrefix(code, classLogin):
		return false
	}
	var connect *pgconn.ConnectError
	return errors.As(err, &connect)
}

// lostError marks a connection that dropped during a query. It is marked here,
// because later a plain "unexpected EOF" could come from any other service.
type lostError struct{ err error }

func (e *lostError) Error() string { return "database connection lost: " + e.err.Error() }
func (e *lostError) Unwrap() error { return e.err }

// markLost marks err if it means the connection dropped. When ctx has ended, we
// closed the connection ourselves.
func markLost(ctx context.Context, err error) error {
	var network *net.OpError
	if err == nil || ctx.Err() != nil ||
		(!errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.As(err, &network)) {
		return err
	}
	return &lostError{err}
}

// Constraint returns the name of the constraint that refused a write, such as
// uq_users_handle, or "" if err is something else. Modules turn it into their
// own error.
func Constraint(err error) string {
	var pg *pgconn.PgError
	if errors.As(err, &pg) && strings.HasPrefix(pg.Code, classConstraint) {
		return pg.ConstraintName
	}
	return ""
}

// Locked reports whether err means someone else holds the lock: at once with
// NOWAIT, otherwise after the lock timeout.
func Locked(err error) bool { return sqlState(err) == codeLocked }

func isDeadlock(err error) bool {
	code := sqlState(err)
	return code == codeDeadlock || code == codeSerialization
}

func sqlState(err error) string {
	var pg *pgconn.PgError
	if errors.As(err, &pg) {
		return pg.Code
	}
	return ""
}
