package main

import (
	"bytes"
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
		"none":     nil,
		"unknown":  {"nope"},
		"too many": {"version", "extra"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var out bytes.Buffer
			require.ErrorIs(t, run(t.Context(), args, &out), errUsage)
			require.Empty(t, out.String())
		})
	}
}
