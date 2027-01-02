package outbox

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sangh-social/monolith-backend/internal/platform/db"
	"github.com/sangh-social/monolith-backend/internal/platform/logging"
)

func setupCall(t *testing.T, call Call) *fixture {
	t.Helper()
	f := setup(t, nil)
	require.NoError(t, f.Register(Subscription{Event: event, Name: "call", Call: call}))
	return f
}

func TestCallRunsOutsideTheTransaction(t *testing.T) {
	t.Parallel()
	var f *fixture
	calls := 0
	f = setupCall(t, func(ctx context.Context, e Event) error {
		calls++
		require.Equal(t, "the-request", logging.RequestID(ctx))
		require.Equal(t, event, e.Name)
		require.JSONEq(t, `{"v":1}`, string(e.Payload))
		_, hasDeadline := ctx.Deadline()
		require.True(t, hasDeadline)
		// This fails if Run still holds the row.
		_, err := f.db.Exec(ctx, "SELECT 1 FROM platform.outbox_deliveries FOR UPDATE NOWAIT")
		require.NoError(t, err)
		return nil
	})
	require.NoError(t, f.db.InTx(t.Context(), func(tx *db.Tx) error {
		return f.Add(logging.WithRequestID(t.Context(), "the-request"), tx, event, payload{V: 1})
	}))
	require.NoError(t, f.Run(t.Context(), f.queue.sent[0], false))
	require.NoError(t, f.Run(t.Context(), f.queue.sent[0], false))
	require.Equal(t, 1, calls, "done, so a repeat skips it")
	require.Equal(t, delivery{Attempts: 1, Done: true}, f.delivery(t, "call"))
}

func TestCallFailures(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		call    Call
		retried bool
		logged  string
	}{
		"temporary": {func(context.Context, Event) error { return errBoom }, true, "job failed, will be retried"},
		"permanent": {func(context.Context, Event) error { return Permanent(errBoom) }, false, "job failed for good"},
		"panic":     {func(context.Context, Event) error { panic("boom") }, true, `"stack":"goroutine`}, //nolint:forbidigo // the bug under test
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			broken := true
			f := setupCall(t, func(ctx context.Context, e Event) error {
				if broken {
					return tc.call(ctx, e)
				}
				return nil
			})
			f.add(t)
			m := f.queue.sent[0]
			require.Equal(t, tc.retried, f.Run(t.Context(), m, false) != nil)
			d := f.delivery(t, "call")
			require.Contains(t, d.LastError, "boom")
			require.Equal(t, !tc.retried, d.Failed)
			require.Contains(t, f.logs.String(), tc.logged)

			broken = false
			require.NoError(t, f.Run(t.Context(), m, false))
			require.Equal(t, tc.retried, f.delivery(t, "call").Done)
		})
	}
}

// The call was made, so running out of time afterwards must not repeat it.
func TestCallIsRecordedAfterItsTime(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	f := setupCall(t, func(context.Context, Event) error { cancel(); return nil })
	f.add(t)
	require.NoError(t, f.Run(ctx, f.queue.sent[0], false))
	require.True(t, f.delivery(t, "call").Done)
}

// Two messages for one delivery can run at once. Success counts, whichever ends first.
func TestRepeatedCallAtTheSameTime(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		second error
		want   delivery
	}{
		"both succeed":     {nil, delivery{Attempts: 1, Done: true}},
		"one is given up":  {Permanent(errBoom), delivery{Attempts: 2, Done: true}},
		"one fails, later": {errBoom, delivery{Attempts: 2, Done: true}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var f *fixture
			calls := 0
			f = setupCall(t, func(ctx context.Context, _ Event) error {
				if calls++; calls == 2 {
					return tc.second
				}
				_ = f.Run(ctx, f.queue.sent[0], false) // the repeat starts and ends in the meantime
				return nil
			})
			f.add(t)
			require.NoError(t, f.Run(t.Context(), f.queue.sent[0], false))
			require.Equal(t, 2, calls)
			require.Equal(t, tc.want, f.delivery(t, "call"))
		})
	}
}

func TestCallGivenUpWhileItRuns(t *testing.T) {
	t.Parallel()
	for name, result := range map[string]error{"succeeds": nil, "fails": errBoom} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var f *fixture
			f = setupCall(t, func(ctx context.Context, _ Event) error {
				n, err := f.GiveUp(ctx)
				require.NoError(t, err)
				require.Equal(t, 1, n)
				return result
			})
			f.add(t)
			f.time = f.time.Add(keep + time.Second)
			require.ErrorIs(t, f.Run(t.Context(), f.queue.sent[0], false), result)
			d := f.delivery(t, "call")
			require.Equal(t, result == nil, d.Done)
			require.Equal(t, result != nil, d.Failed)
		})
	}
}
