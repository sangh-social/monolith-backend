package main

import (
	"bytes"
	"io"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRunVersion(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	require.NoError(t, run(t.Context(), []string{"version"}, &out))
	require.Equal(t, "dev\n", out.String())
}

func TestRunRejectsBadArguments(t *testing.T) {
	t.Parallel()
	for name, args := range map[string][]string{
		"none":                    nil,
		"unknown":                 {"nope"},
		"too many":                {"version", "extra"},
		"no token email":          {"token"},
		"no migrate command":      {"migrate"},
		"unknown migrate command": {"migrate", "sideways"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var out bytes.Buffer
			require.ErrorIs(t, run(t.Context(), args, &out), errUsage)
			require.Empty(t, out.String())
		})
	}
}

func TestMigrateDownRefusedWhenDeployed(t *testing.T) {
	for _, env := range []string{"staging", "production"} {
		t.Setenv("APP_ENV", env)
		t.Setenv("MIGRATOR_DATABASE_URL", "postgres://u:p@db.invalid/x?sslmode=verify-full")
		err := run(t.Context(), []string{"migrate", "down"}, io.Discard)
		require.EqualError(t, err, "migrate down is not allowed in "+env+"; write a new migration instead")
	}
}
