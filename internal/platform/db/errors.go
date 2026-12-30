package db

import (
	"errors"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"
)

// Postgres error codes: https://www.postgresql.org/docs/17/errcodes-appendix.html
const (
	classConnection    = "08"
	classConstraint    = "23"
	codeSerialization  = "40001"
	codeDeadlock       = "40P01"
	codeUndefinedTable = "42P01"
	codeTooManyClients = "53300"
	codeAdminShutdown  = "57P01"
	codeCrashShutdown  = "57P02"
	codeCannotConnect  = "57P03"
)

// Unreachable reports whether err means the database could not be reached, as
// opposed to a query that failed. Trying again later may work.
func Unreachable(err error) bool {
	var connect *pgconn.ConnectError
	if errors.As(err, &connect) {
		return true
	}
	switch code := sqlState(err); code {
	case codeTooManyClients, codeAdminShutdown, codeCrashShutdown, codeCannotConnect:
		return true
	default:
		return strings.HasPrefix(code, classConnection)
	}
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
