package authn

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sangh-social/monolith-backend/internal/authn/internal/store"
	"github.com/sangh-social/monolith-backend/internal/platform/outbox"
)

// eventUserDeleted says that an account was deleted. It may be back by the time a
// handler runs, so check its status.
const eventUserDeleted = "user.deleted"

type userDeleted struct {
	V      int       `json:"v"`
	UserID uuid.UUID `json:"user_id"`
}

// Subscriptions returns the module's event handlers.
func (s *Service) Subscriptions() []outbox.Subscription {
	return []outbox.Subscription{
		{Event: eventUserDeleted, Name: "authn.revoke_apple", Call: s.revokeApple},
	}
}

// revokeApple disconnects a deleted account from Apple (AUTH-10) and forgets its
// token. If the user is back, it does nothing.
//
// The account is checked again before each token. The user can still come back while
// Apple is being asked about one, for at most providerTimeout. Then that token is
// forgotten all the same, because it is revoked, and a new one from that sign-in
// stays. Revoking a token twice is harmless, so this can be repeated at any point.
func (s *Service) revokeApple(ctx context.Context, e outbox.Event) error {
	var deleted userDeleted
	if err := e.Decode(&deleted); err != nil {
		return err
	}
	q := store.New(s.db)
	var failed, damaged []error // one bad token does not stop the others
	for after := ""; ; {
		row, err := q.NextAppleToken(ctx, store.NextAppleTokenParams{UserID: deleted.UserID, After: after})
		if errors.Is(err, pgx.ErrNoRows) {
			break
		}
		if err != nil {
			return errors.Join(append(failed, fmt.Errorf("read apple token: %w", err))...)
		}
		after = row.ProviderID
		token, err := s.apple.tokens.open(row.AppleRefreshTokenEnc, row.ProviderID)
		if err != nil && !errors.Is(err, errNoSealKey) {
			damaged = append(damaged, err)
			continue
		}
		if err == nil {
			err = s.apple.revoke(ctx, token)
		}
		if err != nil {
			failed = append(failed, err)
			continue
		}
		err = q.ClearAppleToken(ctx, store.ClearAppleTokenParams{ProviderID: row.ProviderID, Revoked: row.AppleRefreshTokenEnc})
		if err != nil {
			failed = append(failed, fmt.Errorf("clear apple token: %w", err))
		}
	}
	if len(failed) == 0 && len(damaged) > 0 {
		return outbox.Permanent(errors.Join(damaged...))
	}
	return errors.Join(append(failed, damaged...)...)
}
