-- name: AddEvent :exec
INSERT INTO platform.outbox (id, event, payload, request_id, created_at)
VALUES (@id, @event, @payload, @request_id, @created_at);

-- name: AddDeliveries :exec
INSERT INTO platform.outbox_deliveries (event_id, handler)
SELECT @event_id, unnest(@handlers::text[]);

-- name: LockDelivery :one
-- Fails at once when another worker holds the row, so handlers never queue up.
SELECT o.event, o.payload, o.request_id
FROM platform.outbox_deliveries d
JOIN platform.outbox o ON o.id = d.event_id
WHERE d.event_id = @event_id AND d.handler = @handler AND d.done_at IS NULL AND d.failed_at IS NULL
FOR UPDATE OF d NOWAIT;

-- name: FinishDelivery :exec
-- A Call holds no lock, so a repeat may have finished first, and the delivery may
-- have been given up in the meantime. Once the work is done, done is the truth.
UPDATE platform.outbox_deliveries
SET attempts = attempts + 1, done_at = @done_at, failed_at = NULL, last_error = NULL
WHERE event_id = @event_id AND handler = @handler AND done_at IS NULL;

-- name: RecordFailure :exec
-- failed_at stays null when the delivery will be tried again.
UPDATE platform.outbox_deliveries
SET attempts = attempts + 1, last_error = @last_error, failed_at = @failed_at
WHERE event_id = @event_id AND handler = @handler AND done_at IS NULL AND failed_at IS NULL;

-- name: PendingDeliveries :many
SELECT d.event_id, d.handler
FROM platform.outbox_deliveries d
JOIN platform.outbox o ON o.id = d.event_id
WHERE d.done_at IS NULL AND d.failed_at IS NULL AND o.created_at < @created_before
  AND (d.event_id, d.handler) > (@after_event_id::uuid, @after_handler::text)
ORDER BY d.event_id, d.handler
LIMIT @page_size;

-- name: GiveUp :many
-- Skips a Handler that is running right now. A running Call holds no lock, so it may
-- be given up; FinishDelivery corrects that if it then succeeds.
UPDATE platform.outbox_deliveries d
SET failed_at = @failed_at
FROM (
  SELECT p.event_id, p.handler, o.event, o.request_id
  FROM platform.outbox_deliveries p
  JOIN platform.outbox o ON o.id = p.event_id
  WHERE p.done_at IS NULL AND p.failed_at IS NULL AND o.created_at < @created_before
  ORDER BY p.event_id, p.handler
  LIMIT @page_size
  FOR UPDATE OF p SKIP LOCKED
) old
WHERE d.event_id = old.event_id AND d.handler = old.handler
RETURNING d.event_id, d.handler, d.attempts, d.last_error, old.event, old.request_id;

-- name: FinishedEvents :many
-- Events whose last delivery finished before the given time.
SELECT o.id
FROM platform.outbox o
WHERE o.created_at < @finished_before
  AND NOT EXISTS (
    SELECT 1 FROM platform.outbox_deliveries d
    WHERE d.event_id = o.id
      AND (coalesce(d.done_at, d.failed_at) IS NULL OR coalesce(d.done_at, d.failed_at) >= @finished_before)
  )
ORDER BY o.id
LIMIT @page_size;

-- name: DeleteDeliveries :exec
DELETE FROM platform.outbox_deliveries WHERE event_id = ANY(@event_ids::uuid[]);

-- name: DeleteEvents :exec
DELETE FROM platform.outbox WHERE id = ANY(@event_ids::uuid[]);
