// Package idempotency makes a create endpoint safe to repeat: the app sends the
// same Idempotency-Key when it retries, and gets the first result again.
package idempotency

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sangh-social/monolith-backend/internal/platform/apperr"
	"github.com/sangh-social/monolith-backend/internal/platform/db"
	"github.com/sangh-social/monolith-backend/internal/platform/idempotency/internal/store"
)

// A missing key is refused by the request validation in httpx.
var (
	ErrBadKey     = apperr.Invalid("invalid_input", "The Idempotency-Key must be 1 to 64 printable ASCII characters.")
	ErrKeyReused  = apperr.Unprocessable("idempotency_key_reused", "This Idempotency-Key was used for a different request.")
	ErrInProgress = apperr.Conflict("request_in_progress", "The first request is still running. Try again shortly.")
)

const (
	keep   = 24 * time.Hour
	maxKey = 64
	// sweepPage keeps each statement well under the 5 s limit.
	sweepPage = 1000
)

// Hash identifies a request. input is everything the client chose: the path
// parameters as well as the body, or the same text posted to a second group would
// return the first group's post.
func Hash(operation string, input ...any) ([]byte, error) {
	b, err := json.Marshal(append([]any{operation}, input...))
	if err != nil {
		return nil, fmt.Errorf("hash the request: %w", err)
	}
	sum := sha256.Sum256(b)
	return sum[:], nil
}

// Run runs fn, unless the user already sent this key: then it returns the saved
// result. A duplicate that arrives while fn runs waits for it. If fn fails, the
// transaction must roll back, so nothing is saved and a retry runs again.
//
// Check permission before calling it, never only in fn: a repeat skips fn, and the
// user may have lost access since the first request.
//
// Call it first in the transaction, before any lock. That is safe although the
// group row normally comes first, because only repeats of one request want the
// same key. T is saved as JSON, so it must survive being written and read back.
func Run[T any](ctx context.Context, tx *db.Tx, user uuid.UUID, key string, requestHash []byte, fn func() (T, error)) (T, error) {
	var none T
	if !validKey(key) {
		return none, ErrBadKey
	}
	q := store.New(tx)
	claimed, err := q.Claim(ctx, store.ClaimParams{UserID: user, Key: key, RequestHash: requestHash})
	switch {
	case db.Locked(err):
		return none, ErrInProgress.WithCause(err)
	case err != nil:
		return none, fmt.Errorf("claim idempotency key: %w", err)
	case claimed == 0:
		return saved[T](ctx, q, user, key, requestHash)
	}

	result, err := fn()
	if err != nil {
		return none, err
	}
	b, err := json.Marshal(result)
	if err != nil {
		return none, fmt.Errorf("encode idempotent result: %w", err)
	}
	if err := q.SaveResult(ctx, store.SaveResultParams{UserID: user, Key: key, Result: b}); err != nil {
		return none, fmt.Errorf("save idempotent result: %w", err)
	}
	return result, nil
}

// validKey is stricter than the request validation, which counts characters after
// combining accents. Postgres would refuse such a key with an error that looks ours.
func validKey(key string) bool {
	for i := range len(key) {
		if key[i] < ' ' || key[i] > '~' {
			return false
		}
	}
	return key != "" && len(key) <= maxKey
}

func saved[T any](ctx context.Context, q *store.Queries, user uuid.UUID, key string, requestHash []byte) (T, error) {
	var none, result T
	row, err := q.SavedResult(ctx, store.SavedResultParams{UserID: user, Key: key})
	if errors.Is(err, pgx.ErrNoRows) {
		return none, ErrInProgress // the sweep deleted it just now; a retry runs again
	}
	if err != nil {
		return none, fmt.Errorf("read idempotent result: %w", err)
	}
	if !bytes.Equal(row.RequestHash, requestHash) {
		return none, ErrKeyReused
	}
	if err := json.Unmarshal(row.Result, &result); err != nil {
		return none, fmt.Errorf("decode idempotent result: %w", err)
	}
	return result, nil
}

// Clean is a step of the daily sweep. It deletes keys saved over 24 hours before
// now and returns how many.
func Clean(ctx context.Context, d *db.DB, now time.Time) (int, error) {
	for total := 0; ; {
		n, err := store.New(d).DeleteOld(ctx, store.DeleteOldParams{CreatedBefore: now.Add(-keep), PageSize: sweepPage})
		if err != nil {
			return total, fmt.Errorf("delete old idempotency keys: %w", err)
		}
		total += int(n)
		if n < sweepPage {
			return total, nil
		}
	}
}
