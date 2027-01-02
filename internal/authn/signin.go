package authn

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sangh-social/monolith-backend/internal/authn/internal/store"
	"github.com/sangh-social/monolith-backend/internal/platform/db"
)

// The ways to sign in, and the statuses of an account.
const (
	providerGoogle = "google"
	providerApple  = "apple"
	providerEmail  = "email"

	statusActive    = "active"
	statusSuspended = "suspended"
	statusDeleted   = "deleted"
)

// identity is who a person proved to be, by one way to sign in.
type identity struct {
	provider      string
	providerID    string
	verifiedEmail string // empty if there is none; an unverified email never links

	// Saved only on a new account, so signing in never undoes what the user chose.
	name     *string
	photoURL *string

	appleToken []byte // encrypted; only from Apple
}

// SignIn is the result of signing in.
type SignIn struct {
	Tokens   Tokens
	User     Me
	Restored bool // the account was deleted, and this brought it back
	created  bool
}

// signIn finds or creates the account of a proven identity and starts a session.
// There is one account per verified email, whatever the way to sign in (AUTH-09).
func (s *Service) signIn(ctx context.Context, tx *db.Tx, id identity) (SignIn, error) {
	q := store.New(tx)
	lock := id.verifiedEmail
	if lock == "" { // two first sign-ins at once must still make one account
		lock = id.provider + ":" + id.providerID
	}
	if err := q.LockEmail(ctx, lock); err != nil {
		return SignIn{}, fmt.Errorf("lock email: %w", err)
	}
	userID, created, err := s.account(ctx, q, id)
	if err != nil {
		return SignIn{}, err
	}
	if id.appleToken != nil { // Apple gives one at every sign-in; the newest is kept
		err := q.SaveAppleToken(ctx, store.SaveAppleTokenParams{ProviderID: id.providerID, AppleRefreshTokenEnc: id.appleToken})
		if err != nil {
			return SignIn{}, fmt.Errorf("save apple token: %w", err)
		}
	}
	user, err := q.LockUser(ctx, userID)
	if err != nil {
		return SignIn{}, fmt.Errorf("lock user: %w", err)
	}
	restored := false
	switch user.Status {
	case statusSuspended:
		return SignIn{}, errSuspended
	case statusDeleted:
		restored = true
		if user, err = q.RestoreUser(ctx, userID); err != nil {
			return SignIn{}, fmt.Errorf("restore user: %w", err)
		}
	}
	me, err := s.me(ctx, q, user)
	if err != nil {
		return SignIn{}, err
	}
	tokens, err := s.StartSession(ctx, tx, userID)
	if err != nil {
		return SignIn{}, err
	}
	return SignIn{Tokens: tokens, User: me, Restored: restored, created: created}, nil
}

// signInWithProvider signs in someone that Google or Apple has vouched for.
func (s *Service) signInWithProvider(ctx context.Context, id identity) (SignIn, error) {
	var result SignIn
	err := s.db.InTx(ctx, func(tx *db.Tx) (err error) {
		result, err = s.signIn(ctx, tx, id)
		return err
	})
	if err != nil {
		return SignIn{}, err
	}
	s.logNew(ctx, result)
	return result, nil
}

// account returns the user an identity belongs to. A new identity is linked to the
// account that has its verified email, or else to a new account.
func (s *Service) account(ctx context.Context, q *store.Queries, id identity) (userID uuid.UUID, created bool, err error) {
	userID, err = q.UserByIdentity(ctx, store.UserByIdentityParams{Provider: id.provider, ProviderID: id.providerID})
	if err == nil {
		return userID, false, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, false, fmt.Errorf("find identity: %w", err)
	}

	err = pgx.ErrNoRows
	var email *string
	if id.verifiedEmail != "" {
		email = &id.verifiedEmail
		userID, err = q.UserByVerifiedEmail(ctx, id.verifiedEmail)
	}
	now := s.now()
	if errors.Is(err, pgx.ErrNoRows) {
		created = true
		if userID, err = uuid.NewV7(); err != nil {
			return uuid.Nil, false, fmt.Errorf("make user id: %w", err)
		}
		err := q.CreateUser(ctx, store.CreateUserParams{ID: userID, Name: id.name, ProviderPhotoUrl: id.photoURL, Now: now})
		if err != nil {
			return uuid.Nil, false, fmt.Errorf("create user: %w", err)
		}
	} else if err != nil {
		return uuid.Nil, false, fmt.Errorf("find verified email: %w", err)
	}

	identityID, err := uuid.NewV7()
	if err != nil {
		return uuid.Nil, false, fmt.Errorf("make identity id: %w", err)
	}
	err = q.CreateIdentity(ctx, store.CreateIdentityParams{
		ID: identityID, UserID: userID, Provider: id.provider, ProviderID: id.providerID, VerifiedEmail: email, Now: now,
	})
	if err != nil {
		return uuid.Nil, false, fmt.Errorf("create identity: %w", err)
	}
	return userID, created, nil
}

// logNew records new and restored accounts. Call it after the commit.
func (s *Service) logNew(ctx context.Context, r SignIn) {
	switch {
	case r.created:
		s.log.InfoContext(ctx, "account created", "user_id", r.User.ID)
	case r.Restored:
		s.log.InfoContext(ctx, "account restored", "user_id", r.User.ID)
	}
}
