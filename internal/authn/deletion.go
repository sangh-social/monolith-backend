package authn

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sangh-social/monolith-backend/internal/authn/internal/store"
	"github.com/sangh-social/monolith-backend/internal/platform/db"
)

// DeleteMe deletes the account of the signed-in user (AUTH-08). Nothing is erased
// except sessions and devices: signing in again brings the account back as it was.
// A background job disconnects Apple, so deleting never waits for it or fails with
// it (AUTH-10).
func (s *Service) DeleteMe(ctx context.Context) error {
	userID, sessionID, err := current(ctx)
	if err != nil {
		return err
	}
	err = s.db.InTx(ctx, func(tx *db.Tx) error {
		q, now := store.New(tx), s.now()
		// Signing in and registering a device take this lock too, so each of them
		// comes entirely before the deletion or after it.
		if _, err := q.LockUser(ctx, userID); err != nil {
			return fmt.Errorf("lock user: %w", err)
		}
		// Again, now that nothing can change: a late repeat of this request must not
		// delete an account that has been restored since.
		_, err := q.LockActiveSession(ctx, store.LockActiveSessionParams{ID: sessionID, Now: now})
		if errors.Is(err, pgx.ErrNoRows) {
			return errUnauthenticated
		}
		if err != nil {
			return fmt.Errorf("lock session: %w", err)
		}
		if err := q.DeleteUser(ctx, store.DeleteUserParams{ID: userID, Now: now}); err != nil {
			return fmt.Errorf("delete user: %w", err)
		}
		// Or they would work again once the account is restored.
		if err := q.EndAllSessions(ctx, store.EndAllSessionsParams{UserID: userID, Now: now}); err != nil {
			return fmt.Errorf("end sessions: %w", err)
		}
		if err := q.DeleteAllDevices(ctx, userID); err != nil {
			return fmt.Errorf("delete devices: %w", err)
		}
		return s.jobs.Add(ctx, tx, eventUserDeleted, userDeleted{V: 1, UserID: userID})
	})
	if err != nil {
		return err
	}
	s.log.InfoContext(ctx, "account deleted") // the context adds user_id
	return nil
}
