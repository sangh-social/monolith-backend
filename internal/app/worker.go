package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"sync"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"

	"github.com/sangh-social/monolith-backend/internal/api"
	"github.com/sangh-social/monolith-backend/internal/authn"
	"github.com/sangh-social/monolith-backend/internal/platform/clock"
	"github.com/sangh-social/monolith-backend/internal/platform/config"
	"github.com/sangh-social/monolith-backend/internal/platform/db"
	"github.com/sangh-social/monolith-backend/internal/platform/httpx"
	"github.com/sangh-social/monolith-backend/internal/platform/idempotency"
	"github.com/sangh-social/monolith-backend/internal/platform/outbox"
	"github.com/sangh-social/monolith-backend/internal/platform/ratelimit"
)

const (
	// workerTimeout leaves time to report back before Lambda ends the batch at
	// 60 s. The SQS trigger sends at most 5 messages (set in Terraform), so each
	// handler can use its full 10 s.
	workerTimeout = 50 * time.Second

	eventsPath = "/internal/events"

	// taskSweep is the daily clean-up, sent by EventBridge Scheduler.
	taskSweep = "sweep.daily"
)

// batch is what Lambda sends for SQS messages, and answer what it expects back.
type batch struct {
	Records []record `json:"Records"`
}

type record struct {
	MessageID     string `json:"messageId"`
	ReceiptHandle string `json:"receiptHandle"`
	Body          string `json:"body"`
	Attributes    struct {
		ReceiveCount string `json:"ApproximateReceiveCount"`
	} `json:"attributes"`
}

// tries counts the deliveries of this message, this one included.
func (r record) tries() int {
	n, err := strconv.Atoi(r.Attributes.ReceiveCount)
	if err != nil {
		return 1
	}
	return n
}

// message is one job: a handler to run for an event, or a scheduled task.
type message struct {
	outbox.Message
	Task string `json:"task"`
}

// batchResult names the messages SQS must deliver again. SQS deletes the others.
type batchResult struct {
	Failures []itemFailure `json:"batchItemFailures"`
}

type itemFailure struct {
	MessageID string `json:"itemIdentifier"`
}

// delayer sets how long SQS waits before it delivers a failed message again.
type delayer interface {
	Delay(ctx context.Context, receipt string, tries int) error
}

// sweepStep is one part of the daily sweep. It returns how many rows it handled
// and can run again at any time.
type sweepStep struct {
	name string
	run  func(context.Context) (int, error)
}

type worker struct {
	jobs  *outbox.Outbox
	delay delayer // nil without SQS
	sweep []sweepStep
	log   *slog.Logger
}

// Worker returns the server that runs background jobs. It has no public address:
// on AWS only SQS starts it.
func Worker(ctx context.Context, cfg config.Config, log *slog.Logger, version string, database *db.DB) (*fiber.App, error) {
	var queue outbox.Queue
	var delay delayer
	if cfg.QueueURL != "" {
		q, err := outbox.NewSQS(ctx, cfg.QueueURL)
		if err != nil {
			return nil, err
		}
		queue, delay = q, q
	}
	// Modules' handlers are registered here, and in the API, from the first module
	// that has one.
	jobs := outbox.New(database, queue, clock.System, log)
	limiter := ratelimit.New(database, clock.System, ratelimit.DefaultRules())
	accounts := newAccounts(cfg, log, database, limiter, nil, nil) // it sends no email and signs nobody in
	return newWorker(jobs, delay, sweepSteps(jobs, database, clock.System, limiter, accounts), log, version), nil
}

// sweepSteps lists the daily sweep. Each module adds a step for its own tables.
func sweepSteps(jobs *outbox.Outbox, database *db.DB, now clock.Clock, limiter *ratelimit.Limiter, accounts *authn.Service) []sweepStep {
	return []sweepStep{
		{"events_given_up", jobs.GiveUp}, // first, so they are not resent
		{"events_resent", jobs.Resend},
		{"events_deleted", jobs.Clean},
		{"idempotency_keys_deleted", func(ctx context.Context) (int, error) {
			return idempotency.Clean(ctx, database, now())
		}},
		{"rate_limits_deleted", limiter.Clean},
		{"sessions_deleted", accounts.CleanSessions},
		{"login_codes_deleted", accounts.CleanLoginCodes},
	}
}

func newWorker(jobs *outbox.Outbox, delay delayer, sweep []sweepStep, log *slog.Logger, version string) *fiber.App {
	w := worker{jobs: jobs, delay: delay, sweep: sweep, log: log}
	server := httpx.New(log, clock.System, workerTimeout)
	server.Get(httpx.HealthPath, func(c fiber.Ctx) error {
		return c.JSON(api.Health{Status: "ok", Version: version})
	})
	server.Post(eventsPath, w.handle)
	return server
}

// handle runs a batch, one message after another. One that fails never affects
// the rest.
func (w worker) handle(c fiber.Ctx) error {
	var b batch
	if err := json.Unmarshal(c.Body(), &b); err != nil {
		return fmt.Errorf("read batch: %w", err)
	}
	if len(b.Records) == 0 {
		// A plain error gives a 500. Success would make SQS delete the messages.
		return errors.New("read batch: it has no records")
	}
	ctx := c.Context()
	result := batchResult{Failures: []itemFailure{}} // null would also mean success, but be clear
	var failed []record
	for _, r := range b.Records {
		if ctx.Err() != nil {
			w.logNotStarted(ctx, r)
			failed = append(failed, r)
		} else if w.run(ctx, r) != nil {
			failed = append(failed, r)
		}
	}
	// All at once, because the time may be up already.
	var delays sync.WaitGroup
	for _, r := range failed {
		result.Failures = append(result.Failures, itemFailure{r.MessageID})
		delays.Go(func() { w.setDelay(ctx, r) })
	}
	delays.Wait()
	return c.JSON(result)
}

// logNotStarted reports a message the batch had no time for. SQS counts it as a
// try, so without this a job could reach the dead-letter queue unseen.
func (w worker) logNotStarted(ctx context.Context, r record) {
	var m message
	_ = json.Unmarshal([]byte(r.Body), &m) // only for the log line
	level, text := slog.LevelWarn, "job not started in time, will be retried"
	if r.tries() >= outbox.MaxTries {
		level, text = slog.LevelError, "job not started in time on its last try"
	}
	w.log.Log(ctx, level, text, "message_id", r.MessageID, "event_id", m.EventID, "handler", m.Handler, "task", m.Task)
}

// run runs one message. An error means it must be delivered again, and is already
// logged.
func (w worker) run(ctx context.Context, r record) error {
	lastTry := r.tries() >= outbox.MaxTries
	var m message
	err := json.Unmarshal([]byte(r.Body), &m)
	switch {
	case err == nil && m.Task == taskSweep:
		return w.runSweep(ctx, lastTry)
	case err == nil && m.Task == "" && m.EventID != uuid.Nil && m.Handler != "":
		return w.jobs.Run(ctx, m.Message, lastTry)
	}
	// Trying again cannot fix it.
	w.log.ErrorContext(ctx, "unreadable message dropped", "message_id", r.MessageID, "task", m.Task, "err", err)
	return nil
}

func (w worker) setDelay(ctx context.Context, r record) {
	if w.delay == nil {
		return
	}
	if err := w.delay.Delay(ctx, r.ReceiptHandle, r.tries()); err != nil {
		// Not serious: the queue's own delay applies.
		w.log.WarnContext(ctx, "retry delay not set", "message_id", r.MessageID, "err", err)
	}
}

// runSweep runs every step, even after one fails.
func (w worker) runSweep(ctx context.Context, lastTry bool) error {
	var errs []error
	var attrs []any
	for _, s := range w.sweep {
		n, err := s.run(ctx)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", s.name, err))
		}
		attrs = append(attrs, s.name, n)
	}
	err := errors.Join(errs...)
	switch {
	case err == nil:
		w.log.InfoContext(ctx, "daily sweep", attrs...)
	case lastTry:
		w.log.ErrorContext(ctx, "daily sweep failed its last try", append(attrs, "err", err)...)
	default:
		w.log.WarnContext(ctx, "daily sweep failed, will be retried", append(attrs, "err", err)...)
	}
	return err
}
