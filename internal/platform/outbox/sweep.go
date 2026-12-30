package outbox

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/sangh-social/monolith-backend/internal/platform/db"
	"github.com/sangh-social/monolith-backend/internal/platform/logging"
	"github.com/sangh-social/monolith-backend/internal/platform/outbox/internal/store"
)

const (
	// resendAfter leaves a new event time to finish by itself. A message that is
	// waiting for a retry may be sent twice, which is harmless.
	resendAfter = 15 * time.Minute
	// keep is how long an unfinished event is resent, and how long a finished one
	// is stored.
	keep = 7 * 24 * time.Hour
	// sweepPage keeps each statement well under the 5 s limit.
	sweepPage = 1000
)

// The three parts of the daily sweep. Each returns how many rows it handled and
// can run again at any time.

// GiveUp marks deliveries as failed when their event is 7 days old, so that a
// broken one is not resent for ever.
func (o *Outbox) GiveUp(ctx context.Context) (int, error) {
	now := o.now()
	for total := 0; ; {
		rows, err := store.New(o.db).GiveUp(ctx, store.GiveUpParams{FailedAt: &now, CreatedBefore: now.Add(-keep), PageSize: sweepPage})
		if err != nil {
			return total, fmt.Errorf("give up old deliveries: %w", err)
		}
		for _, r := range rows {
			ctx, lastError := ctx, ""
			if r.RequestID != nil {
				ctx = logging.WithRequestID(ctx, *r.RequestID)
			}
			if r.LastError != nil {
				lastError = *r.LastError
			}
			o.log.ErrorContext(ctx, "job given up after 7 days",
				"event", r.Event, "event_id", r.EventID, "handler", r.Handler, "attempts", r.Attempts, "err", lastError)
		}
		total += len(rows)
		if len(rows) < sweepPage {
			return total, nil
		}
	}
}

// Resend sends the message of every unfinished delivery again: those that were
// never queued, and those that used up their tries.
func (o *Outbox) Resend(ctx context.Context) (int, error) {
	page := store.PendingDeliveriesParams{CreatedBefore: o.now().Add(-resendAfter), PageSize: sweepPage}
	for total := 0; ; {
		rows, err := store.New(o.db).PendingDeliveries(ctx, page)
		if err != nil {
			return total, fmt.Errorf("find unfinished deliveries: %w", err)
		}
		if len(rows) == 0 {
			return total, nil
		}
		messages := make([]Message, len(rows))
		for i, r := range rows {
			messages[i] = Message(r)
		}
		if err := o.send(ctx, messages); err != nil {
			return total, fmt.Errorf("resend events: %w", err)
		}
		total += len(rows)
		last := rows[len(rows)-1]
		page.AfterEventID, page.AfterHandler = last.EventID, last.Handler
	}
}

// Clean deletes events, with their deliveries, 7 days after the last one finished
// or failed.
func (o *Outbox) Clean(ctx context.Context) (int, error) {
	before := o.now().Add(-keep)
	for total := 0; ; {
		var ids []uuid.UUID
		err := o.db.InTx(ctx, func(tx *db.Tx) error {
			q := store.New(tx)
			var err error
			ids, err = q.FinishedEvents(ctx, store.FinishedEventsParams{FinishedBefore: before, PageSize: sweepPage})
			if err != nil || len(ids) == 0 {
				return err
			}
			if err := q.DeleteDeliveries(ctx, ids); err != nil {
				return err
			}
			return q.DeleteEvents(ctx, ids)
		})
		if err != nil {
			return total, fmt.Errorf("delete finished events: %w", err)
		}
		total += len(ids)
		if len(ids) < sweepPage {
			return total, nil
		}
	}
}
