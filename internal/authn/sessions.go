package authn

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sangh-social/monolith-backend/internal/authn/internal/store"
	"github.com/sangh-social/monolith-backend/internal/platform/caller"
	"github.com/sangh-social/monolith-backend/internal/platform/db"
)

const (
	sessionTTL   = 30 * 24 * time.Hour // from the last refresh
	refreshGrace = time.Minute

	keepEnded = 7 * 24 * time.Hour
	sweepPage = 1000
)

// Tokens is what the app needs to stay signed in.
type Tokens struct {
	Access          string
	AccessExpiresAt time.Time
	Refresh         string
}

type sessionKey struct{}

// StartSession signs the user in on one phone. The caller has checked who they
// are and that the account is active.
func (s *Service) StartSession(ctx context.Context, tx *db.Tx, userID uuid.UUID) (Tokens, error) {
	id, err := uuid.NewV7()
	if err != nil {
		return Tokens{}, fmt.Errorf("make session id: %w", err)
	}
	now := s.now()
	secret := newSecret()
	err = store.New(tx).CreateSession(ctx, store.CreateSessionParams{
		ID: id, UserID: userID, RefreshTokenHash: hashSecret(secret), ExpiresAt: now.Add(sessionTTL), Now: now,
	})
	if err != nil {
		return Tokens{}, fmt.Errorf("create session: %w", err)
	}
	return s.tokens(userID, id, secret)
}

// Authenticate checks an access token and its session, and that the user may call
// operation, an operationId in the API spec, before onboarding is finished. The
// context it returns carries the user. The session is read every time, so signing
// out, suspension and deletion apply at once.
func (s *Service) Authenticate(ctx context.Context, operation, accessToken string) (context.Context, error) {
	userID, sessionID, err := s.signer.check(accessToken)
	if err != nil {
		return nil, err
	}
	onboarded, err := store.New(s.db).ActiveSession(ctx, store.ActiveSessionParams{ID: sessionID, UserID: userID, Now: s.now()})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errUnauthenticated
	}
	if err != nil {
		return nil, fmt.Errorf("read session: %w", err)
	}
	if !onboarded && !beforeOnboarding[operation] {
		return nil, errOnboardingRequired
	}
	return context.WithValue(caller.WithUser(ctx, userID), sessionKey{}, sessionID), nil
}

// Refresh swaps a refresh token for new tokens (AUTH-06). The token before the
// current one works for 60 more seconds and gets the same new token again, because
// the reply that carried it may have been lost. Any other old token was probably
// copied, so it ends the session.
func (s *Service) Refresh(ctx context.Context, token string) (Tokens, error) {
	id, secret, ok := parseRefreshToken(token)
	if !ok {
		return Tokens{}, errUnauthenticated
	}
	next := s.signer.nextSecret(secret)
	hash, nextHash := hashSecret(secret), hashSecret(next)
	var userID uuid.UUID
	var reused bool
	err := s.db.InTx(ctx, func(tx *db.Tx) error {
		reused = false
		q, now := store.New(tx), s.now()
		session, err := q.LockActiveSession(ctx, store.LockActiveSessionParams{ID: id, Now: now})
		if errors.Is(err, pgx.ErrNoRows) {
			return errUnauthenticated
		}
		if err != nil {
			return fmt.Errorf("lock session: %w", err)
		}
		userID = session.UserID
		expires := now.Add(sessionTTL)
		switch {
		case same(hash, session.RefreshTokenHash):
			err = q.RotateRefreshToken(ctx, store.RotateRefreshTokenParams{
				ID: id, RefreshTokenHash: nextHash, ExpiresAt: expires, Now: &now,
			})
		case same(hash, session.PreviousHash) && session.RotatedAt != nil && now.Sub(*session.RotatedAt) <= refreshGrace:
			// Already the current hash, unless JWT_KEY has just changed.
			err = q.ReplaceRefreshToken(ctx, store.ReplaceRefreshTokenParams{
				ID: id, RefreshTokenHash: nextHash, ExpiresAt: expires,
			})
		default:
			reused = true // reported after the commit, which an error would undo
			err = q.EndSession(ctx, store.EndSessionParams{ID: id, Now: now})
		}
		if err != nil {
			return fmt.Errorf("update session: %w", err)
		}
		return nil
	})
	if err != nil {
		return Tokens{}, err
	}
	if reused {
		s.log.WarnContext(ctx, "old refresh token used, session ended", "session_id", id, "user_id", userID)
		return Tokens{}, errUnauthenticated
	}
	return s.tokens(userID, id, next)
}

// Logout ends the session of the current request and deletes its device.
func (s *Service) Logout(ctx context.Context) error {
	_, id, err := current(ctx)
	if err != nil {
		return err
	}
	return s.db.InTx(ctx, func(tx *db.Tx) error {
		q, now := store.New(tx), s.now()
		// Waits for a device that is being registered, or EndSession would miss it.
		_, err := q.LockActiveSession(ctx, store.LockActiveSessionParams{ID: id, Now: now})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil // already ended
		}
		if err != nil {
			return fmt.Errorf("lock session: %w", err)
		}
		if err := q.EndSession(ctx, store.EndSessionParams{ID: id, Now: now}); err != nil {
			return fmt.Errorf("end session: %w", err)
		}
		return nil
	})
}

// current returns the user and the session of the request, which Authenticate put
// in ctx.
func current(ctx context.Context) (userID, sessionID uuid.UUID, err error) {
	userID, signedIn := caller.User(ctx)
	sessionID, ok := ctx.Value(sessionKey{}).(uuid.UUID)
	if !signedIn || !ok {
		return uuid.Nil, uuid.Nil, errUnauthenticated
	}
	return userID, sessionID, nil
}

// CleanSessions is a step of the daily sweep. It deletes sessions that ended or
// expired over 7 days ago, with the devices of expired ones, and returns how many
// sessions.
func (s *Service) CleanSessions(ctx context.Context) (int, error) {
	before := s.now().Add(-keepEnded)
	for total := 0; ; {
		n, err := store.New(s.db).DeleteOldSessions(ctx, store.DeleteOldSessionsParams{EndedBefore: before, PageSize: sweepPage})
		if err != nil {
			return total, fmt.Errorf("delete old sessions: %w", err)
		}
		total += int(n)
		if n < sweepPage {
			return total, nil
		}
	}
}

func (s *Service) tokens(userID, sessionID uuid.UUID, secret []byte) (Tokens, error) {
	access, expires, err := s.signer.sign(userID, sessionID)
	if err != nil {
		return Tokens{}, fmt.Errorf("sign access token: %w", err)
	}
	return Tokens{Access: access, AccessExpiresAt: expires, Refresh: refreshToken(sessionID, secret)}, nil
}

func same(a, b []byte) bool { return subtle.ConstantTimeCompare(a, b) == 1 }
