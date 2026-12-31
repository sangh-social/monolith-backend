package authn

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"golang.org/x/text/unicode/norm"

	"github.com/sangh-social/monolith-backend/internal/authn/internal/store"
	"github.com/sangh-social/monolith-backend/internal/platform/apperr"
	"github.com/sangh-social/monolith-backend/internal/platform/config"
	"github.com/sangh-social/monolith-backend/internal/platform/db"
	"github.com/sangh-social/monolith-backend/internal/platform/mail"
)

const (
	codeTTL     = 10 * time.Minute
	codeResend  = 30 * time.Second
	codeTries   = 5
	codeCleanup = 2 * time.Second

	keepExpiredCodes = 7 * 24 * time.Hour
)

// reviewAccount is empty when none is set; no real address is empty.
type reviewAccount struct{ email, code string }

// codeHasher makes what the database stores of an email and its code. There are
// only a million codes, so without a key anyone could try them all.
type codeHasher struct{ emailKey, codeKey []byte }

func newCodeHasher(key config.Key) codeHasher {
	return codeHasher{mac(key.Reveal(), []byte("login code email")), mac(key.Reveal(), []byte("login code"))}
}

func (h codeHasher) email(email string) []byte { return mac(h.emailKey, []byte(email)) }

// code includes the email, so equal codes of two people have different hashes.
func (h codeHasher) code(emailHash []byte, code string) []byte {
	return mac(h.codeKey, append(emailHash[:len(emailHash):len(emailHash)], code...))
}

// SendCode emails a 6-digit login code (AUTH-02). It does the same whether or not
// the email has an account.
func (s *Service) SendCode(ctx context.Context, address string) error {
	email, err := parseEmail(address)
	if err != nil {
		return err
	}
	if err := s.limiter.HitIP(ctx, s.limiter.Rules.LoginCodeIP); err != nil {
		return err
	}
	hash := s.codes.email(email)
	// Checked here so that asking too soon does not use up the hourly limit, and
	// again under the lock below, for two requests at once.
	if err := s.checkResend(ctx, store.New(s.db), hash); err != nil {
		return err
	}
	limitKey := hex.EncodeToString(hash)
	if err := s.limiter.Hit(ctx, s.limiter.Rules.LoginCodeEmail, limitKey); err != nil {
		return err
	}

	id, err := uuid.NewV7()
	if err != nil {
		return fmt.Errorf("make login code id: %w", err)
	}
	review := s.review.email != "" && email == s.review.email
	code := s.review.code
	if !review {
		if code, err = newCode(); err != nil {
			return err
		}
	}
	err = s.db.InTx(ctx, func(tx *db.Tx) error {
		q, now := store.New(tx), s.now()
		if err := q.LockEmail(ctx, email); err != nil {
			return fmt.Errorf("lock email: %w", err)
		}
		if err := s.checkResend(ctx, q, hash); err != nil {
			return err
		}
		// Not left to the newest-code rule: this code is deleted if it cannot be sent,
		// and the one before must not work again.
		if err := q.CancelLoginCodes(ctx, store.CancelLoginCodesParams{EmailHash: hash, Now: now}); err != nil {
			return fmt.Errorf("cancel older login codes: %w", err)
		}
		err := q.CreateLoginCode(ctx, store.CreateLoginCodeParams{
			ID: id, EmailHash: hash, CodeHash: s.codes.code(hash, code), ExpiresAt: now.Add(codeTTL), Now: now,
		})
		if err != nil {
			return fmt.Errorf("create login code: %w", err)
		}
		return nil
	})
	if err != nil || review {
		return err
	}
	// Not through the outbox, which would store the code as plain text.
	if err := s.mailer.Send(ctx, codeMessage(email, code)); err != nil {
		return errEmailNotSent.WithCause(errors.Join(err, s.undoSend(ctx, id, limitKey, errors.Is(err, mail.ErrRefused))))
	}
	return nil
}

func (s *Service) checkResend(ctx context.Context, q *store.Queries, emailHash []byte) error {
	last, err := q.NewestLoginCodeTime(ctx, emailHash)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read last login code: %w", err)
	}
	if wait := last.Add(codeResend).Sub(s.now()); wait > 0 {
		return apperr.RateLimited(wait).WithDetails(map[string]any{"limit": 1, "window": "30s"})
	}
	return nil
}

// undoSend keeps a failure of ours from using up the user's hourly limit. A code
// that was certainly not sent is also deleted, so the user can ask again at once.
// Otherwise it stays, because the email may still arrive.
func (s *Service) undoSend(ctx context.Context, id uuid.UUID, limitKey string, refused bool) error {
	// Sending may have used up the request's time.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), codeCleanup)
	defer cancel()
	err := s.limiter.GiveBack(ctx, s.limiter.Rules.LoginCodeEmail, limitKey)
	if !refused {
		return err
	}
	if deleteErr := store.New(s.db).DeleteLoginCode(ctx, id); deleteErr != nil {
		err = errors.Join(err, fmt.Errorf("delete unsent login code: %w", deleteErr))
	}
	return err
}

// SignInWithCode signs in with an emailed code, and creates the account on the
// first sign-in (AUTH-02). Only the newest code counts.
func (s *Service) SignInWithCode(ctx context.Context, address, code string) (SignIn, error) {
	email, err := parseEmail(address)
	if err != nil {
		return SignIn{}, err
	}
	if err := s.limiter.HitIP(ctx, s.limiter.Rules.CodeVerifyIP); err != nil {
		return SignIn{}, err
	}
	hash := s.codes.email(email)
	var result SignIn
	var refused bool
	err = s.db.InTx(ctx, func(tx *db.Tx) error {
		result, refused = SignIn{}, false
		q, now := store.New(tx), s.now()
		// The email before the code, as in SendCode, so the two never deadlock.
		if err := q.LockEmail(ctx, email); err != nil {
			return fmt.Errorf("lock email: %w", err)
		}
		saved, err := q.LockNewestLoginCode(ctx, hash)
		if errors.Is(err, pgx.ErrNoRows) {
			refused = true
			return nil
		}
		if err != nil {
			return fmt.Errorf("read login code: %w", err)
		}
		if saved.UsedAt != nil || saved.Attempts >= codeTries || !now.Before(saved.ExpiresAt) {
			refused = true
			return nil
		}
		if !same(saved.CodeHash, s.codes.code(hash, code)) {
			refused = true // reported after the commit, which an error would undo
			if err := q.CountWrongTry(ctx, saved.ID); err != nil {
				return fmt.Errorf("count wrong try: %w", err)
			}
			return nil
		}
		if err := q.UseLoginCode(ctx, store.UseLoginCodeParams{ID: saved.ID, Now: now}); err != nil {
			return fmt.Errorf("use login code: %w", err)
		}
		result, err = s.signIn(ctx, tx, emailIdentity(email))
		return err
	})
	if err != nil {
		return SignIn{}, err
	}
	if refused {
		return SignIn{}, errInvalidCode
	}
	s.logNew(ctx, result)
	return result, nil
}

// SignInForDev signs in without any check, for `make token`. The command refuses
// to run outside dev, and no handler may call this.
func (s *Service) SignInForDev(ctx context.Context, address string) (SignIn, error) {
	email, err := parseEmail(address)
	if err != nil {
		return SignIn{}, err
	}
	var result SignIn
	err = s.db.InTx(ctx, func(tx *db.Tx) (err error) {
		result, err = s.signIn(ctx, tx, emailIdentity(email))
		return err
	})
	return result, err
}

// CleanLoginCodes is a step of the daily sweep. It deletes codes that expired over
// 7 days ago and returns how many.
func (s *Service) CleanLoginCodes(ctx context.Context) (int, error) {
	before := s.now().Add(-keepExpiredCodes)
	for total := 0; ; {
		n, err := store.New(s.db).DeleteOldLoginCodes(ctx, store.DeleteOldLoginCodesParams{ExpiredBefore: before, PageSize: sweepPage})
		if err != nil {
			return total, fmt.Errorf("delete old login codes: %w", err)
		}
		total += int(n)
		if n < sweepPage {
			return total, nil
		}
	}
}

func emailIdentity(email string) identity {
	return identity{provider: providerEmail, providerID: email, verifiedEmail: email}
}

func cleanEmail(address string) string {
	return strings.ToLower(norm.NFC.String(strings.TrimSpace(address)))
}

// parseEmail returns the one spelling of an address that is stored and emailed.
// The API spec has checked its form. SES cannot deliver to the addresses refused
// here, and the user would see an outage instead of a mistake.
func parseEmail(address string) (string, error) {
	email := cleanEmail(address)
	at := strings.LastIndexByte(email, '@')
	if at < 1 || !strings.Contains(email[at:], ".") {
		return "", errInvalidEmail
	}
	for _, c := range []byte(email) {
		if c <= ' ' || c > '~' {
			return "", errInvalidEmail
		}
	}
	return email, nil
}

func newCode() (string, error) {
	n, err := rand.Int(rand.Reader, big.NewInt(1_000_000))
	if err != nil {
		return "", fmt.Errorf("make login code: %w", err)
	}
	return fmt.Sprintf("%06d", n), nil
}

func codeMessage(email, code string) mail.Message {
	return mail.Message{
		To:      email,
		Subject: code + " is your Sangh code",
		Text: "Your Sangh sign-in code is " + code + ".\n\n" +
			"It works once and expires in 10 minutes. Never share it with anyone.\n" +
			"If you did not ask for it, ignore this email.\n",
	}
}
