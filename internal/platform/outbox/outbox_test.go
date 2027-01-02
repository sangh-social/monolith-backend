package outbox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/sangh-social/monolith-backend/internal/platform/db"
	"github.com/sangh-social/monolith-backend/internal/platform/logging"
	"github.com/sangh-social/monolith-backend/internal/platform/testdb"
)

const event = "thing.happened"

var errBoom = errors.New("boom")

// payload is what the test event carries.
type payload struct {
	V int `json:"v"`
}

// fakeQueue records messages, or refuses them while err is set.
type fakeQueue struct {
	sent []Message
	err  error
}

func (q *fakeQueue) Send(_ context.Context, m []Message) error {
	if q.err != nil {
		return q.err
	}
	q.sent = append(q.sent, m...)
	return nil
}

func (q *fakeQueue) take() []Message {
	sent := q.sent
	q.sent = nil
	return sent
}

// lockedBuffer lets two jobs log at once.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

type fixture struct {
	*Outbox
	queue *fakeQueue
	time  time.Time // change it only while no job runs
	logs  *lockedBuffer
}

// setup returns an outbox with a fake queue and the given handlers for event.
func setup(t *testing.T, handlers map[string]Handler) *fixture {
	t.Helper()
	f := &fixture{queue: &fakeQueue{}, time: time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC), logs: &lockedBuffer{}}
	f.Outbox = New(testdb.New(t), f.queue, func() time.Time { return f.time }, logging.New(f.logs, slog.LevelDebug, "json", "test"))
	for name, h := range handlers {
		require.NoError(t, f.Register(Subscription{Event: event, Name: name, Handler: h}))
	}
	return f
}

// add saves the event as a service would.
func (f *fixture) add(t *testing.T) {
	t.Helper()
	require.NoError(t, f.db.InTx(t.Context(), func(tx *db.Tx) error {
		return f.Add(t.Context(), tx, event, payload{V: 1})
	}))
}

type delivery struct {
	Attempts  int
	LastError string
	Done      bool
	Failed    bool
}

func (f *fixture) delivery(t *testing.T, handler string) delivery {
	t.Helper()
	var d delivery
	require.NoError(t, f.db.QueryRow(t.Context(), `
		SELECT attempts, coalesce(last_error, ''), done_at IS NOT NULL, failed_at IS NOT NULL
		FROM platform.outbox_deliveries WHERE handler = $1`, handler).
		Scan(&d.Attempts, &d.LastError, &d.Done, &d.Failed))
	return d
}

func (f *fixture) count(t *testing.T, table string) int {
	t.Helper()
	var n int
	require.NoError(t, f.db.QueryRow(t.Context(), "SELECT count(*) FROM "+table).Scan(&n))
	return n
}

// written counts the rows made by write.
func (f *fixture) written(t *testing.T) int { return f.count(t, "authn.users") }

// write stands for a handler's own database change.
func write(ctx context.Context, tx *db.Tx, _ Event) error {
	_, err := tx.Exec(ctx, "INSERT INTO authn.users (id) VALUES ($1)", uuid.New())
	return err
}

func TestFailingHandlerNeitherBlocksNorRepeatsAnother(t *testing.T) {
	t.Parallel()
	for name, order := range map[string][]string{
		"failing one first": {"bad", "good"},
		"failing one last":  {"good", "bad"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			broken := true
			f := setup(t, map[string]Handler{
				"good": write,
				"bad": func(ctx context.Context, tx *db.Tx, e Event) error {
					if err := write(ctx, tx, e); err != nil {
						return err
					}
					if broken {
						return errBoom
					}
					return nil
				},
			})
			f.add(t)
			id := f.queue.take()[0].EventID
			run := func() map[string]error {
				got := map[string]error{}
				for _, h := range order {
					got[h] = f.Run(t.Context(), Message{id, h}, false)
				}
				return got
			}

			got := run()
			require.NoError(t, got["good"], "not blocked")
			require.ErrorIs(t, got["bad"], errBoom)
			require.Equal(t, delivery{Attempts: 1, Done: true}, f.delivery(t, "good"))
			require.Equal(t, delivery{Attempts: 1, LastError: "boom"}, f.delivery(t, "bad"))
			require.Equal(t, 1, f.written(t), "what the failed handler wrote is gone")

			broken = false
			got = run()
			require.NoError(t, got["good"])
			require.NoError(t, got["bad"])
			require.Equal(t, delivery{Attempts: 1, Done: true}, f.delivery(t, "good"), "not repeated")
			require.Equal(t, delivery{Attempts: 2, Done: true}, f.delivery(t, "bad"))
			require.Equal(t, 2, f.written(t), "each handler's change happened once")
		})
	}
}

func TestRunningHandlerBlocksOnlyItself(t *testing.T) {
	t.Parallel()
	started, finish := make(chan struct{}), make(chan struct{})
	f := setup(t, map[string]Handler{
		"slow": func(ctx context.Context, tx *db.Tx, e Event) error {
			close(started)
			<-finish
			return write(ctx, tx, e)
		},
		"fast": write,
	})
	f.add(t)
	id := f.queue.take()[0].EventID

	result := make(chan error, 1)
	go func() { result <- f.Run(t.Context(), Message{id, "slow"}, false) }()
	<-started

	require.NoError(t, f.Run(t.Context(), Message{id, "fast"}, false))
	require.True(t, f.delivery(t, "fast").Done, "it did not wait for the slow one")

	require.ErrorIs(t, f.Run(t.Context(), Message{id, "slow"}, false), ErrBusy,
		"the duplicate must stay in the queue, in case the first run fails")
	require.Zero(t, f.delivery(t, "slow").Attempts, "being busy is not a try")

	close(finish)
	require.NoError(t, <-result)
	require.NoError(t, f.Run(t.Context(), Message{id, "slow"}, false))
	require.Equal(t, 2, f.written(t))
}

func TestLostEventIsResent(t *testing.T) {
	t.Parallel()
	f := setup(t, map[string]Handler{"a": write, "b": write})
	f.queue.err = errBoom
	f.add(t) // succeeds: the change is saved
	require.Contains(t, f.logs.String(), "event not queued")
	require.Contains(t, f.logs.String(), `"level":"ERROR"`)
	f.queue.err = nil

	n, err := f.Resend(t.Context())
	require.NoError(t, err)
	require.Zero(t, n, "a new event gets time to finish by itself")

	f.time = f.time.Add(resendAfter + time.Second)
	n, err = f.Resend(t.Context())
	require.NoError(t, err)
	require.Equal(t, 2, n)
	sent := f.queue.take()
	require.Len(t, sent, 2)
	require.NoError(t, f.Run(t.Context(), sent[0], false))

	n, err = f.Resend(t.Context())
	require.NoError(t, err)
	require.Equal(t, 1, n, "only the one that is not done")
	require.Equal(t, sent[1:], f.queue.take())
	require.NoError(t, f.Run(t.Context(), sent[1], false))

	n, err = f.Resend(t.Context())
	require.NoError(t, err)
	require.Zero(t, n)

	f.queue.err = errBoom
	f.add(t)
	f.time = f.time.Add(resendAfter + time.Second)
	_, err = f.Resend(t.Context())
	require.ErrorIs(t, err, errBoom, "so that the sweep itself is retried")
}

func TestResendReadsEveryPage(t *testing.T) {
	t.Parallel()
	f := setup(t, nil)
	_, err := f.db.Exec(t.Context(), `
		WITH e AS (
			INSERT INTO platform.outbox (id, event, payload, created_at)
			SELECT gen_random_uuid(), 'x', '{}', $1 FROM generate_series(1, $2) RETURNING id)
		INSERT INTO platform.outbox_deliveries (event_id, handler) SELECT id, h FROM e, unnest(ARRAY['a', 'b']) h`,
		f.time.Add(-time.Hour), sweepPage+1)
	require.NoError(t, err)
	n, err := f.Resend(t.Context())
	require.NoError(t, err)
	require.Equal(t, 2*(sweepPage+1), n)
	unique := map[Message]bool{}
	for _, m := range f.queue.take() {
		unique[m] = true
	}
	require.Len(t, unique, n)

	f.time = f.time.Add(keep)
	n, err = f.GiveUp(t.Context())
	require.NoError(t, err)
	require.Equal(t, 2*(sweepPage+1), n)
	f.time = f.time.Add(keep + time.Second)
	n, err = f.Clean(t.Context())
	require.NoError(t, err)
	require.Equal(t, sweepPage+1, n)
	require.Zero(t, f.count(t, "platform.outbox"))
}

func TestRolledBackChangeSendsNothing(t *testing.T) {
	t.Parallel()
	f := setup(t, map[string]Handler{"a": write})
	err := f.db.InTx(t.Context(), func(tx *db.Tx) error {
		if err := f.Add(t.Context(), tx, event, payload{V: 1}); err != nil {
			return err
		}
		return errBoom
	})
	require.ErrorIs(t, err, errBoom)
	require.Empty(t, f.queue.sent)
	require.Zero(t, f.count(t, "platform.outbox"))
	require.Zero(t, f.count(t, "platform.outbox_deliveries"))
}

func TestEventWithoutHandlersIsKept(t *testing.T) {
	t.Parallel()
	f := setup(t, nil)
	f.add(t)
	require.Empty(t, f.queue.sent)
	require.Equal(t, 1, f.count(t, "platform.outbox"), "still a record of what happened")
}

func TestInProcessQueue(t *testing.T) {
	t.Parallel()
	f := setup(t, map[string]Handler{
		"good": write,
		"bad":  func(context.Context, *db.Tx, Event) error { return errBoom },
	})
	f.Outbox.queue = nil
	f.add(t)
	require.True(t, f.delivery(t, "good").Done, "it ran before InTx returned")
	require.Equal(t, delivery{Attempts: 1, LastError: "boom"}, f.delivery(t, "bad"))

	f.time = f.time.Add(resendAfter + time.Second)
	_, err := f.Resend(t.Context())
	require.NoError(t, err)
	require.Equal(t, 2, f.delivery(t, "bad").Attempts, "the sweep tried again")
	require.Equal(t, 1, f.written(t))
}

func TestFailures(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		handler Handler
		retried bool
		saved   string
		logged  string
	}{
		"temporary": {
			func(context.Context, *db.Tx, Event) error { return errBoom },
			true, "boom", "job failed, will be retried",
		},
		"permanent": {
			func(context.Context, *db.Tx, Event) error { return Permanent(errBoom) },
			false, "boom", "job failed for good",
		},
		"unreadable payload": {
			func(_ context.Context, _ *db.Tx, e Event) error {
				var wrong struct {
					V string `json:"v"`
				}
				return e.Decode(&wrong)
			},
			false, "decode payload", "job failed for good",
		},
		"panic": {
			func(_ context.Context, _ *db.Tx, e Event) error { _ = e.Payload[len(e.Payload)]; return nil },
			true, "panic: runtime error: index out of range", `"stack":"goroutine`,
		},
		"failed query that the handler ignored": {
			func(ctx context.Context, tx *db.Tx, _ Event) error { _, _ = tx.Exec(ctx, "SELECT 1/0"); return nil },
			true, "finish delivery", "job failed, will be retried",
		},
		"error text the database would refuse": {
			func(context.Context, *db.Tx, Event) error {
				return errors.New("a\x00b" + strings.Repeat("é", maxError))
			},
			true, "abé", "job failed, will be retried",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := setup(t, map[string]Handler{"h": tc.handler})
			f.add(t)
			err := f.Run(t.Context(), f.queue.sent[0], false)
			require.Equal(t, tc.retried, err != nil)
			d := f.delivery(t, "h")
			require.Contains(t, d.LastError, tc.saved)
			require.LessOrEqual(t, len(d.LastError), maxError)
			require.Equal(t, 1, d.Attempts)
			require.False(t, d.Done)
			require.Equal(t, !tc.retried, d.Failed)
			require.Contains(t, f.logs.String(), tc.logged)

			if !tc.retried {
				require.NoError(t, f.Run(t.Context(), f.queue.sent[0], false))
				require.Equal(t, 1, f.delivery(t, "h").Attempts, "given up, so it does not run again")
			}
		})
	}
}

func TestLastTryNeedsAPerson(t *testing.T) {
	t.Parallel()
	f := setup(t, map[string]Handler{"h": func(context.Context, *db.Tx, Event) error { return errBoom }})
	f.add(t)
	require.NotContains(t, f.logs.String(), `"level":"ERROR"`)
	require.ErrorIs(t, f.Run(t.Context(), f.queue.sent[0], true), errBoom, "SQS must move it to the dead-letter queue")
	require.Contains(t, f.logs.String(), "job failed its last try")
	require.Contains(t, f.logs.String(), `"level":"ERROR"`)
	require.False(t, f.delivery(t, "h").Failed, "the sweep still resends it")
}

func TestUnknownHandlerIsRetried(t *testing.T) {
	t.Parallel()
	f := setup(t, map[string]Handler{"new": write})
	f.add(t)
	m := f.queue.sent[0]
	older := New(f.db, f.queue, f.now, f.log) // as in the middle of a deploy
	require.ErrorIs(t, older.Run(t.Context(), m, false), errUnknownHandler)
	require.NoError(t, f.Run(t.Context(), m, false))
	require.True(t, f.delivery(t, "new").Done)
}

func TestMessageForACleanedUpEventIsDone(t *testing.T) {
	t.Parallel()
	f := setup(t, map[string]Handler{"h": write})
	require.NoError(t, f.Run(t.Context(), Message{uuid.New(), "h"}, false))
	require.Zero(t, f.written(t))
}

func TestJobLogsTheRequestThatCausedIt(t *testing.T) {
	t.Parallel()
	var inHandler string
	f := setup(t, map[string]Handler{"h": func(ctx context.Context, _ *db.Tx, e Event) error {
		inHandler = logging.RequestID(ctx)
		var p payload
		if err := e.Decode(&p); err != nil {
			return err
		}
		if p.V != 1 || e.Name != event {
			return errBoom
		}
		return nil
	}})
	ctx := logging.WithRequestID(t.Context(), "the-request")
	require.NoError(t, f.db.InTx(ctx, func(tx *db.Tx) error { return f.Add(ctx, tx, event, payload{V: 1}) }))
	require.NoError(t, f.Run(logging.WithRequestID(t.Context(), "the-batch"), f.queue.sent[0], false))
	require.Equal(t, "the-request", inHandler)

	var line map[string]any
	require.NoError(t, json.Unmarshal([]byte(strings.TrimSpace(f.logs.String())), &line))
	require.Equal(t, "job done", line["msg"])
	require.Equal(t, "the-request", line["request_id"])
}

func TestGiveUpAndClean(t *testing.T) {
	t.Parallel()
	f := setup(t, map[string]Handler{
		"good": write,
		"bad":  func(context.Context, *db.Tx, Event) error { return errBoom },
	})
	f.add(t)
	for _, m := range f.queue.take() {
		_ = f.Run(t.Context(), m, false)
	}
	giveUp := func() int {
		n, err := f.GiveUp(t.Context())
		require.NoError(t, err)
		return n
	}
	clean := func() int {
		n, err := f.Clean(t.Context())
		require.NoError(t, err)
		return n
	}

	f.time = f.time.Add(keep - time.Second)
	require.Zero(t, giveUp())
	f.time = f.time.Add(2 * time.Second)
	require.Zero(t, clean(), "one handler is not finished")
	require.Equal(t, 1, giveUp())
	require.Contains(t, f.logs.String(), "job given up after 7 days")
	require.Equal(t, delivery{Attempts: 1, LastError: "boom", Failed: true}, f.delivery(t, "bad"))
	require.Zero(t, clean(), "it failed only now")

	f.add(t) // a new one, which must stay
	f.time = f.time.Add(keep - time.Minute)
	require.Zero(t, clean())
	require.Equal(t, 2, f.count(t, "platform.outbox"))
	f.time = f.time.Add(2 * time.Minute)
	require.Equal(t, 1, clean())
	require.Equal(t, 1, f.count(t, "platform.outbox"))
	require.Equal(t, 2, f.count(t, "platform.outbox_deliveries"))
}

func TestRegisterRefusesMistakes(t *testing.T) {
	t.Parallel()
	o := New(nil, nil, nil, nil)
	ok := Subscription{Event: "a.b", Name: "h", Handler: write}
	require.NoError(t, o.Register(ok, Subscription{Event: "c.d", Name: "h", Handler: write}))
	require.ErrorContains(t, o.Register(ok), "registered twice")
	require.ErrorContains(t, o.Register(Subscription{Event: "a.b", Name: "x"}), "incomplete")
	call := func(context.Context, Event) error { return nil }
	require.ErrorContains(t, o.Register(Subscription{Event: "a.b", Name: "x", Handler: write, Call: call}), "incomplete")
	require.NoError(t, o.Register(Subscription{Event: "a.b", Name: "x", Call: call}))
}
