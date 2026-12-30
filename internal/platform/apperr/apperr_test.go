package apperr

import (
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCopiesLeaveTheOriginalAlone(t *testing.T) {
	t.Parallel()
	taken := Conflict("handle_taken", "That handle is taken.")
	cause := errors.New("unique violation")
	err := fmt.Errorf("save: %w", taken.WithDetails(map[string]any{"handle": "asha"}).WithCause(cause))

	require.ErrorIs(t, err, taken)
	require.ErrorIs(t, err, cause)
	require.NotErrorIs(t, err, Conflict("seat_taken", "Taken."))
	require.EqualError(t, err, "save: handle_taken: That handle is taken.: unique violation")

	e, ok := As(err)
	require.True(t, ok)
	require.Equal(t, "asha", e.Details["handle"])
	require.Nil(t, taken.Details)
	require.NoError(t, taken.Unwrap())
}

func TestAsIgnoresOtherErrors(t *testing.T) {
	t.Parallel()
	_, ok := As(errors.New("boom"))
	require.False(t, ok)
	_, ok = As(nil)
	require.False(t, ok)
}

func TestNilErrorIsSafeToInspect(t *testing.T) {
	t.Parallel()
	var none *Error
	var err error = none
	_, ok := As(err)
	require.False(t, ok)
	require.NotErrorIs(t, err, NotFound())
	require.NotErrorIs(t, NotFound(), err)
	require.NotEmpty(t, err.Error())
}
