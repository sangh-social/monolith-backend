package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/sangh-social/monolith-backend/internal/platform/clock"
	"github.com/sangh-social/monolith-backend/internal/platform/config"
	"github.com/sangh-social/monolith-backend/internal/platform/db"
	"github.com/sangh-social/monolith-backend/internal/platform/httpx"
	"github.com/sangh-social/monolith-backend/internal/platform/logging"
	"github.com/sangh-social/monolith-backend/internal/platform/outbox"
	"github.com/sangh-social/monolith-backend/internal/platform/testdb"
)

var errBoom = errors.New("boom")

// fakeSQS holds sent messages, and the delay asked for each receipt.
type fakeSQS struct {
	sent   []outbox.Message
	mu     sync.Mutex
	delays map[string]int
}

func (q *fakeSQS) Send(_ context.Context, m []outbox.Message) error {
	q.sent = append(q.sent, m...)
	return nil
}

func (q *fakeSQS) Delay(_ context.Context, receipt string, tries int) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.delays[receipt] = tries
	return nil
}

type workerServer struct {
	*fiber.App
	jobs  *outbox.Outbox
	db    *db.DB
	queue *fakeSQS
	logs  *bytes.Buffer
}

func startWorker(t *testing.T, sweep []sweepStep, subs ...outbox.Subscription) workerServer {
	t.Helper()
	s := workerServer{db: testdb.New(t), queue: &fakeSQS{delays: map[string]int{}}, logs: &bytes.Buffer{}}
	log := logging.New(s.logs, slog.LevelDebug, "json", version)
	s.jobs = outbox.New(s.db, s.queue, clock.System, log)
	require.NoError(t, s.jobs.Register(subs...))
	s.App = newWorker(s.jobs, s.queue, sweep, log, version)
	return s
}

// add saves an event and returns its message.
func (s workerServer) add(t *testing.T, event string) outbox.Message {
	t.Helper()
	before := len(s.queue.sent)
	require.NoError(t, s.db.InTx(t.Context(), func(tx *db.Tx) error {
		return s.jobs.Add(t.Context(), tx, event, map[string]int{"v": 1})
	}))
	require.Len(t, s.queue.sent, before+1)
	return s.queue.sent[before]
}

// sqsRecord has the fields Lambda sends that we do not read, too.
func sqsRecord(t *testing.T, id string, tries int, body any) map[string]any {
	t.Helper()
	text, ok := body.(string)
	if !ok {
		b, err := json.Marshal(body)
		require.NoError(t, err)
		text = string(b)
	}
	return map[string]any{
		"messageId": id, "receiptHandle": "receipt-" + id, "body": text,
		"attributes":  map[string]string{"ApproximateReceiveCount": strconv.Itoa(tries), "SentTimestamp": "1798600000000"},
		"eventSource": "aws:sqs", "awsRegion": "ap-southeast-1",
	}
}

func post(t *testing.T, app *fiber.App, body []byte) (int, string) {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, eventsPath, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	res, err := app.Test(req, fiber.TestConfig{Timeout: 20 * time.Second})
	require.NoError(t, err)
	defer func() { require.NoError(t, res.Body.Close()) }()
	b, err := io.ReadAll(res.Body)
	require.NoError(t, err)
	return res.StatusCode, string(b)
}

func postRecords(t *testing.T, app *fiber.App, records ...map[string]any) string {
	t.Helper()
	body, err := json.Marshal(map[string]any{"Records": records})
	require.NoError(t, err)
	status, answer := post(t, app, body)
	require.Equal(t, http.StatusOK, status, answer)
	return answer
}

func (s workerServer) finished(t *testing.T) int {
	t.Helper()
	var n int
	require.NoError(t, s.db.QueryRow(t.Context(), "SELECT count(*) FROM platform.outbox_deliveries WHERE done_at IS NOT NULL").Scan(&n))
	return n
}

func TestWorkerReportsOnlyWhatFailed(t *testing.T) {
	t.Parallel()
	s := startWorker(
		t, nil,
		outbox.Subscription{Event: "a.ok", Name: "ok", Handler: func(context.Context, *db.Tx, outbox.Event) error { return nil }},
		outbox.Subscription{Event: "a.bad", Name: "bad", Handler: func(context.Context, *db.Tx, outbox.Event) error { return errBoom }},
	)
	answer := postRecords(
		t, s.App,
		sqsRecord(t, "one", 1, s.add(t, "a.ok")),
		sqsRecord(t, "two", 3, s.add(t, "a.bad")),
		sqsRecord(t, "three", 1, s.add(t, "a.ok")),
	)
	require.JSONEq(t, `{"batchItemFailures":[{"itemIdentifier":"two"}]}`, answer)
	require.Equal(t, 2, s.finished(t))
	require.Equal(t, map[string]int{"receipt-two": 3}, s.queue.delays)
	require.NotContains(t, s.logs.String(), `"level":"ERROR"`)

	postRecords(t, s.App, sqsRecord(t, "two", outbox.MaxTries, s.add(t, "a.bad")))
	require.Contains(t, s.logs.String(), "job failed its last try")
}

func TestWorkerDropsUnreadableMessages(t *testing.T) {
	t.Parallel()
	s := startWorker(t, nil)
	answer := postRecords(
		t, s.App,
		sqsRecord(t, "not-json", 1, "hunter2"),
		sqsRecord(t, "empty", 1, "{}"),
		sqsRecord(t, "no-handler", 1, map[string]any{"event_id": uuid.New()}),
		sqsRecord(t, "unknown-task", 1, map[string]any{"task": "nope"}),
	)
	require.JSONEq(t, `{"batchItemFailures":[]}`, answer)
	require.Equal(t, 4, bytes.Count(s.logs.Bytes(), []byte("unreadable message dropped")))
	require.NotContains(t, s.logs.String(), "hunter2")
}

// The adapter turns a 5xx into a failed Lambda call, so SQS keeps the messages.
func TestWorkerRefusesWhatIsNotABatch(t *testing.T) {
	t.Parallel()
	s := startWorker(t, nil)
	for _, body := range []string{"", "nope", "{}", `{"Records":[]}`} {
		status, _ := post(t, s.App, []byte(body))
		require.Equal(t, http.StatusInternalServerError, status, body)
	}
}

func TestWorkerOutOfTime(t *testing.T) {
	t.Parallel()
	s := startWorker(t, nil, outbox.Subscription{
		Event: "a.slow", Name: "slow",
		Handler: func(ctx context.Context, _ *db.Tx, _ outbox.Event) error { <-ctx.Done(); return ctx.Err() },
	})
	first, second, third := s.add(t, "a.slow"), s.add(t, "a.slow"), s.add(t, "a.slow")
	log := logging.New(s.logs, slog.LevelDebug, "json", version)
	server := httpx.New(log, clock.System, time.Second)
	server.Post(eventsPath, worker{jobs: s.jobs, delay: s.queue, log: log}.handle)

	answer := postRecords(t, server, sqsRecord(t, "one", 1, first), sqsRecord(t, "two", 2, second), sqsRecord(t, "three", outbox.MaxTries, third))
	require.JSONEq(t, `{"batchItemFailures":[{"itemIdentifier":"one"},{"itemIdentifier":"two"},{"itemIdentifier":"three"}]}`, answer)
	attempts := func(m outbox.Message) (n int) {
		require.NoError(t, s.db.QueryRow(t.Context(), "SELECT attempts FROM platform.outbox_deliveries WHERE event_id = $1", m.EventID).Scan(&n))
		return n
	}
	require.Equal(t, 1, attempts(first), "saved although time was up")
	require.Zero(t, attempts(second), "never started")
	require.Zero(t, attempts(third))
	require.Equal(t, map[string]int{"receipt-one": 1, "receipt-two": 2, "receipt-three": outbox.MaxTries}, s.queue.delays)
	require.Equal(t, 1, strings.Count(s.logs.String(), "job not started in time, will be retried"))
	require.Equal(t, 1, strings.Count(s.logs.String(), "job not started in time on its last try"))
	require.Contains(t, s.logs.String(), third.EventID.String())
}

func TestWorkerSweep(t *testing.T) {
	t.Parallel()
	broken := true
	ran := 0
	s := startWorker(t, []sweepStep{
		{"first", func(context.Context) (int, error) {
			if broken {
				return 0, errBoom
			}
			return 0, nil
		}},
		{"second", func(context.Context) (int, error) { ran++; return 7, nil }},
	})
	sweep := sqsRecord(t, "sweep", 1, map[string]string{"task": "sweep.daily"})

	require.JSONEq(t, `{"batchItemFailures":[{"itemIdentifier":"sweep"}]}`, postRecords(t, s.App, sweep))
	require.Equal(t, 1, ran, "one failed step does not stop the rest")
	require.Contains(t, s.logs.String(), "first: boom")

	broken = false
	require.JSONEq(t, `{"batchItemFailures":[]}`, postRecords(t, s.App, sweep))
	require.Contains(t, s.logs.String(), `"second":7`)
}

// The worker as the program builds it, without SQS.
func TestWorkerSweepsEveryTable(t *testing.T) {
	t.Parallel()
	d := testdb.New(t)
	logs := &bytes.Buffer{}
	server, err := Worker(t.Context(), config.Config{}, logging.New(logs, slog.LevelDebug, "json", version), version, d, nil)
	require.NoError(t, err)
	old := time.Now().Add(-8 * 24 * time.Hour) //nolint:forbidigo // the worker uses the real clock
	_, err = d.Exec(t.Context(), `
		WITH e AS (INSERT INTO platform.outbox (id, event, payload, created_at)
		           VALUES (gen_random_uuid(), 'x.done', '{}', $1), (gen_random_uuid(), 'x.stuck', '{}', $1) RETURNING id, event)
		INSERT INTO platform.outbox_deliveries (event_id, handler, done_at)
		SELECT id, 'h', CASE WHEN event = 'x.done' THEN $1::timestamptz END FROM e`, old)
	require.NoError(t, err)
	_, err = d.Exec(t.Context(), `
		WITH u AS (INSERT INTO authn.users (id) VALUES (gen_random_uuid()) RETURNING id),
		     s AS (INSERT INTO authn.sessions (id, user_id, refresh_token_hash, expires_at) SELECT id, id, '', $1 FROM u),
		     c AS (INSERT INTO authn.login_codes (id, email_hash, code_hash, expires_at) SELECT id, '', '', $1 FROM u),
		     r AS (INSERT INTO platform.rate_limits (bucket, window_start) VALUES ('x', $1))
		INSERT INTO platform.idempotency_keys (user_id, key, request_hash, result, created_at)
		SELECT id, 'k', '', '{}', $1 FROM u`, old)
	require.NoError(t, err)

	postRecords(t, server, sqsRecord(t, "sweep", 1, map[string]string{"task": "sweep.daily"}))
	require.Contains(t, logs.String(), `"events_given_up":1,"events_resent":0,"events_deleted":1,"idempotency_keys_deleted":1,"rate_limits_deleted":1,"sessions_deleted":1,"login_codes_deleted":1`)
}

func TestWorkerHealth(t *testing.T) {
	t.Parallel()
	server, err := Worker(t.Context(), config.Config{QueueURL: "https://queue"}, slog.New(slog.DiscardHandler), version, unreachable(t), nil)
	require.NoError(t, err)
	res := workerHealth(t, server)
	require.Equal(t, http.StatusOK, res, "it does not need the database")
}

func workerHealth(t *testing.T, app *fiber.App) int {
	t.Helper()
	res, err := app.Test(httptest.NewRequestWithContext(t.Context(), http.MethodGet, httpx.HealthPath, http.NoBody))
	require.NoError(t, err)
	require.NoError(t, res.Body.Close())
	return res.StatusCode
}

func TestAPIDoesNotServeEvents(t *testing.T) {
	t.Parallel()
	s := newServer(t, unreachable(t), internalSecret)
	for name, headers := range map[string]map[string]string{
		"direct":             {"X-Internal-Secret": internalSecret},
		"through CloudFront": {"X-Origin-Secret": originSecret},
	} {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, eventsPath, bytes.NewReader([]byte(`{"Records":[]}`)))
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		res, err := s.api.Test(req)
		require.NoError(t, err)
		require.NoError(t, res.Body.Close())
		require.Contains(t, []int{http.StatusForbidden, http.StatusNotFound}, res.StatusCode, name)
	}
}
