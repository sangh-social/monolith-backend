// Package outbox runs work after a request, without losing any.
//
// A module saves an event in the transaction of the change that caused it (Add).
// Each handler registered for the event gets its own delivery row and its own
// message, so handlers succeed, fail and retry on their own. A handler's database
// changes and its delivery's done_at commit together, so they happen once even
// when a message arrives twice. A handler that calls an outside service is a Call
// instead: it holds no locks, and may rarely run twice.
package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sangh-social/monolith-backend/internal/platform/clock"
	"github.com/sangh-social/monolith-backend/internal/platform/db"
	"github.com/sangh-social/monolith-backend/internal/platform/logging"
	"github.com/sangh-social/monolith-backend/internal/platform/outbox/internal/store"
)

const (
	// handlerTimeout is for one run of one handler.
	handlerTimeout = 10 * time.Second
	// recordTimeout is for saving a failure, which must work after a timeout.
	recordTimeout = 2 * time.Second
	// maxError is how many bytes of an error are saved. The log has all of it.
	maxError = 1000
)

// ErrBusy means another worker is running the same delivery. Its message must be
// kept, because that run may still fail.
var ErrBusy = errors.New("the delivery is already running")

var errUnknownHandler = errors.New("this build has no such handler")

// Event is something that happened, as a handler receives it.
type Event struct {
	ID      uuid.UUID
	Name    string // such as post.created; the publishing module owns it
	Payload json.RawMessage
}

// Decode reads the payload into v. A payload that does not fit never will, so the
// error is permanent.
func (e Event) Decode(v any) error {
	if err := json.Unmarshal(e.Payload, v); err != nil {
		return Permanent(fmt.Errorf("decode payload: %w", err))
	}
	return nil
}

// Handler reacts to an event. It may run again after a failure or a deadlock, so
// it must change nothing except through tx: no email, push or HTTP call, which need a Call. Events
// can arrive in any order; load the current state, and return nil if there is
// nothing left to do. Any error is retried, unless it is Permanent.
type Handler func(ctx context.Context, tx *db.Tx, e Event) error

// Call is the kind of handler that calls an outside service: a push, an email, an
// HTTP request. It runs outside any transaction, and its delivery is marked done
// afterwards. If that fails, or a message arrives twice, it runs again, even at the
// same time, so a repeat must do no harm. Otherwise the rules of Handler apply.
type Call func(ctx context.Context, e Event) error

// Subscription connects a handler to an event. Name is saved with every event,
// so renaming one leaves its unfinished deliveries without a handler.
type Subscription struct {
	Event string
	Name  string // such as notification.push

	// Exactly one of the two.
	Handler Handler
	Call    Call
}

// Message tells the worker to run one handler for one event.
type Message struct {
	EventID uuid.UUID `json:"event_id"`
	Handler string    `json:"handler"`
}

// Queue carries messages to the worker.
type Queue interface {
	Send(ctx context.Context, messages []Message) error
}

// Outbox saves events and runs their handlers.
type Outbox struct {
	db    *db.DB
	queue Queue
	now   clock.Clock
	log   *slog.Logger
	subs  map[string][]Subscription // by event
}

// New returns an Outbox. With a nil queue, handlers run in this process right
// after the commit, once; the sweep retries those that fail.
func New(d *db.DB, queue Queue, now clock.Clock, log *slog.Logger) *Outbox {
	return &Outbox{db: d, queue: queue, now: now, log: log, subs: map[string][]Subscription{}}
}

// Register adds handlers. Call it at startup only, in the API as well as the
// worker: the API saves a delivery for each handler it knows.
func (o *Outbox) Register(subs ...Subscription) error {
	for _, s := range subs {
		if s.Event == "" || s.Name == "" || (s.Handler == nil) == (s.Call == nil) {
			return fmt.Errorf("incomplete subscription %q to event %q", s.Name, s.Event)
		}
		if _, found := o.subscription(s.Event, s.Name); found {
			return fmt.Errorf("handler %q is registered twice for event %q", s.Name, s.Event)
		}
		o.subs[s.Event] = append(o.subs[s.Event], s)
	}
	return nil
}

func (o *Outbox) subscription(event, name string) (Subscription, bool) {
	for _, s := range o.subs[event] {
		if s.Name == name {
			return s, true
		}
	}
	return Subscription{}, false
}

// Add saves an event in tx and sends its messages once tx commits. The payload
// holds ids and a version, never personal data or content.
func (o *Outbox) Add(ctx context.Context, tx *db.Tx, event string, payload any) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("encode event %s: %w", event, err)
	}
	id, err := uuid.NewV7()
	if err != nil {
		return fmt.Errorf("event id: %w", err)
	}
	row := store.AddEventParams{ID: id, Event: event, Payload: body, CreatedAt: o.now()}
	if r := logging.RequestID(ctx); r != "" {
		row.RequestID = &r
	}
	q := store.New(tx)
	if err := q.AddEvent(ctx, row); err != nil {
		return fmt.Errorf("save event %s: %w", event, err)
	}
	subs := o.subs[event]
	if len(subs) == 0 {
		return nil
	}
	handlers := make([]string, len(subs))
	messages := make([]Message, len(subs))
	for i, s := range subs {
		handlers[i] = s.Name
		messages[i] = Message{EventID: id, Handler: s.Name}
	}
	if err := q.AddDeliveries(ctx, store.AddDeliveriesParams{EventID: id, Handlers: handlers}); err != nil {
		return fmt.Errorf("save deliveries of event %s: %w", event, err)
	}
	tx.AfterCommit(func(ctx context.Context) {
		// The change is saved, so the request must not fail now.
		if err := o.send(ctx, messages); err != nil {
			o.log.ErrorContext(ctx, "event not queued; the daily sweep will resend it", "event", event, "event_id", id, "err", err)
		}
	})
	return nil
}

func (o *Outbox) send(ctx context.Context, messages []Message) error {
	if o.queue != nil {
		return o.queue.Send(ctx, messages)
	}
	for _, m := range messages {
		_ = o.Run(ctx, m, false) // logged by Run, and still pending for the sweep
	}
	return nil
}

// Run runs the handler named in m, unless it is already done. An error means the
// message must be tried again; Run has logged it. lastTry says no try follows
// this one, so a failure needs a person.
func (o *Outbox) Run(ctx context.Context, m Message, lastTry bool) error {
	start := o.now()
	var event Event
	var ran bool
	var call Call

	jobCtx, cancel := context.WithTimeout(ctx, handlerTimeout)
	defer cancel()
	err := o.db.InTx(jobCtx, func(tx *db.Tx) error {
		ran, call = false, nil
		q := store.New(tx)
		row, err := q.LockDelivery(jobCtx, store.LockDeliveryParams{EventID: m.EventID, Handler: m.Handler})
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return nil // finished, or already cleaned up
		case db.Locked(err):
			return ErrBusy
		case err != nil:
			return fmt.Errorf("lock delivery: %w", err)
		}
		ran = true
		event = Event{ID: m.EventID, Name: row.Event, Payload: row.Payload}
		if row.RequestID != nil {
			// Log lines name the request that caused the event.
			ctx = logging.WithRequestID(ctx, *row.RequestID)
		}
		jobCtx := logging.WithRequestID(jobCtx, logging.RequestID(ctx))
		sub, found := o.subscription(event.Name, m.Handler)
		if !found {
			return errUnknownHandler
		}
		if sub.Call != nil {
			call = sub.Call // after this transaction, which must not wait for it
			return nil
		}
		if err := safely(func() error { return sub.Handler(jobCtx, tx, event) }); err != nil {
			return err
		}
		return o.finish(jobCtx, q, m)
	})
	if err == nil && call != nil {
		err = o.runCall(logging.WithRequestID(jobCtx, logging.RequestID(ctx)), call, event, m)
	}

	attrs := []any{"event", event.Name, "event_id", m.EventID, "handler", m.Handler, "ms", o.now().Sub(start).Milliseconds()}
	if err == nil {
		if ran {
			o.log.InfoContext(ctx, "job done", attrs...)
		}
		return nil
	}

	attrs = append(attrs, "err", err)
	var p *panicError
	if errors.As(err, &p) {
		attrs = append(attrs, "stack", string(p.stack))
	}
	permanent := isPermanent(err)
	if ran {
		if recordErr := o.recordFailure(ctx, m, err, permanent); recordErr != nil {
			attrs = append(attrs, "record_err", recordErr)
			permanent = false // still pending, so it has to run again
		}
	}
	switch {
	case permanent:
		o.log.ErrorContext(ctx, "job failed for good", attrs...)
		return nil
	case lastTry:
		o.log.ErrorContext(ctx, "job failed its last try", attrs...)
	default:
		o.log.WarnContext(ctx, "job failed, will be retried", attrs...)
	}
	return err
}

func (o *Outbox) runCall(ctx context.Context, call Call, e Event, m Message) error {
	if err := safely(func() error { return call(ctx, e) }); err != nil {
		return err
	}
	// Even when the time is up: the call was made, and must not be repeated.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
	defer cancel()
	return o.finish(ctx, store.New(o.db), m)
}

func (o *Outbox) finish(ctx context.Context, q *store.Queries, m Message) error {
	now := o.now()
	err := q.FinishDelivery(ctx, store.FinishDeliveryParams{DoneAt: &now, EventID: m.EventID, Handler: m.Handler})
	if err != nil {
		return fmt.Errorf("finish delivery: %w", err)
	}
	return nil
}

// recordFailure runs outside the handler's transaction, which has rolled back.
func (o *Outbox) recordFailure(ctx context.Context, m Message, cause error, permanent bool) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
	defer cancel()
	text := errorText(cause)
	row := store.RecordFailureParams{LastError: &text, EventID: m.EventID, Handler: m.Handler}
	if permanent {
		now := o.now()
		row.FailedAt = &now
	}
	return store.New(o.db).RecordFailure(ctx, row)
}

// errorText shortens an error to what the database can hold: whole characters and
// no zero bytes.
func errorText(err error) string {
	s := strings.ReplaceAll(err.Error(), "\x00", "")
	return strings.ToValidUTF8(s[:min(len(s), maxError)], "")
}

type permanentError struct{ err error }

func (e *permanentError) Error() string { return e.err.Error() }
func (e *permanentError) Unwrap() error { return e.err }

// Permanent marks an error that trying again cannot fix. The delivery is given up
// at once and logged as an error. Something that is simply gone, such as a
// deleted post, is not a failure: return nil.
func Permanent(err error) error { return &permanentError{err} }

func isPermanent(err error) bool {
	var p *permanentError
	return errors.As(err, &p)
}

// panicError is a caught panic. It is retried like any other error, so the job
// still runs once the bug is fixed.
type panicError struct {
	value any
	stack []byte
}

func (e *panicError) Error() string { return fmt.Sprintf("panic: %v", e.value) }

func safely(run func() error) (err error) {
	defer func() {
		if v := recover(); v != nil {
			err = &panicError{value: v, stack: debug.Stack()}
		}
	}()
	return run()
}
