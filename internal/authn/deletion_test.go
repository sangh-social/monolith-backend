package authn

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/sangh-social/monolith-backend/internal/authn/authntest"
	"github.com/sangh-social/monolith-backend/internal/platform/config"
)

const revokePath = "/auth/revoke"

// hasToken reports whether a token of the Apple user is saved.
func (f *fixture) hasToken(t *testing.T) (saved bool) {
	t.Helper()
	require.NoError(t, f.db.QueryRow(t.Context(),
		"SELECT apple_refresh_token_enc IS NOT NULL FROM authn.auth_identities WHERE provider_id = 'apple-asha'").Scan(&saved))
	return saved
}

// job returns the state of the only Apple job.
func (f *fixture) job(t *testing.T) (attempts int, done, failed bool) {
	t.Helper()
	require.NoError(t, f.db.QueryRow(t.Context(),
		"SELECT attempts, done_at IS NOT NULL, failed_at IS NOT NULL FROM platform.outbox_deliveries").
		Scan(&attempts, &done, &failed))
	return attempts, done, failed
}

// retry runs the jobs that are not finished.
func (f *fixture) retry(t *testing.T) {
	t.Helper()
	f.wait(16 * time.Minute)
	_, err := f.jobs.Resend(t.Context())
	require.NoError(t, err)
}

// nextAppleToken makes Apple give this refresh token from now on.
func (f *fixture) nextAppleToken(t *testing.T, token string) {
	t.Helper()
	f.web.Break("/auth/token", authntest.Answer{Status: http.StatusOK, Body: f.web.AppleAnswer(t, "apple-asha", token)})
}

func TestDeleteMe(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	first := f.signInByEmail(t, asha)
	f.wait(time.Minute)
	second, other := f.signInByEmail(t, asha), f.signedIn(t)
	ctx := f.as(t, first.Tokens)
	_, err := f.ConfirmAge(ctx, true)
	require.NoError(t, err)
	_, err = f.UpdateMe(ctx, ProfileChange{Name: new("Asha"), Handle: new("asha"), Bio: new("Hi")})
	require.NoError(t, err)
	_, err = f.UpdateMe(ctx, ProfileChange{Handle: new("asha.rao")})
	require.NoError(t, err)
	before, err := f.GetMe(ctx)
	require.NoError(t, err)
	require.NotNil(t, before.HandleChangeableAt)
	f.register(t, ctx, phone("phone"))
	f.register(t, f.as(t, second.Tokens), phone("tablet"))
	f.register(t, other, phone("other"))

	f.logs.Reset()
	require.NoError(t, f.DeleteMe(ctx))
	f.requireEnded(t, first.Tokens)
	f.requireEnded(t, second.Tokens)
	require.Equal(t, map[string]uuid.UUID{"other": userOf(t, other)}, f.owners(t))
	require.Contains(t, f.logs.String(), "account deleted")
	require.Empty(t, f.web.Revokes(), "no Apple sign-in, so nothing to do")
	_, done, _ := f.job(t)
	require.True(t, done)
	_, err = f.UpdateMe(other, ProfileChange{Handle: new("asha.rao")})
	require.ErrorIs(t, err, errHandleTaken, "a deleted account keeps its handle")

	f.wait(time.Minute)
	back := f.signInByEmail(t, asha)
	require.True(t, back.Restored)
	require.Equal(t, before, back.User, "also the wait for the next handle")
	f.requireSignedIn(t, back.Tokens)
	f.requireEnded(t, first.Tokens)
	f.requireEnded(t, second.Tokens)
	require.ErrorIs(t, f.DeleteMe(ctx), errUnauthenticated, "a late repeat does not delete the restored account")
	f.requireSignedIn(t, back.Tokens)
}

func TestSuspendedAccountCannotDelete(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	result := f.signInByEmail(t, asha)
	ctx := f.as(t, result.Tokens)
	f.exec(t, "UPDATE authn.users SET status = 'suspended'")
	_, err := f.Authenticate(t.Context(), "deleteMe", result.Tokens.Access)
	require.ErrorIs(t, err, errUnauthenticated)
	require.ErrorIs(t, f.DeleteMe(ctx), errUnauthenticated, "also when suspended after the session was checked")
	_, err = f.SignInWithCode(fromPhone(t), asha, f.nextCode(t))
	require.ErrorIs(t, err, errSuspended)
}

func (f *fixture) nextCode(t *testing.T) string {
	t.Helper()
	f.wait(time.Hour)
	return f.code(t, asha)
}

func TestDeletionRevokesApple(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := f.as(t, f.signInByApple(t, nil).Tokens)
	f.logs.Reset()
	require.NoError(t, f.DeleteMe(ctx))

	require.Len(t, f.web.Revokes(), 1)
	form := f.web.Revokes()[0]
	require.Equal(t, "refresh-apple-asha", form.Get("token"))
	require.Equal(t, "refresh_token", form.Get("token_type_hint"))
	require.Equal(t, authntest.AppleClientID, form.Get("client_id"))
	require.NotEmpty(t, form.Get("client_secret"))
	require.False(t, f.hasToken(t))

	var saved string
	require.NoError(t, f.db.QueryRow(t.Context(), "SELECT payload::text FROM platform.outbox").Scan(&saved))
	require.JSONEq(t, `{"v":1,"user_id":"`+userOf(t, ctx).String()+`"}`, saved)
	for _, private := range []string{"refresh-", form.Get("client_secret"), "apple-asha", asha} {
		require.NotContains(t, f.logs.String(), private)
	}

	back := f.signInByApple(t, nil)
	require.True(t, back.Restored)
	require.True(t, f.hasToken(t))
}

func TestAppleAnswersToRevoke(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		answer authntest.Answer
		logged string // empty when the job is done
	}{
		"token already invalid": {authntest.Answer{Status: http.StatusOK}, ""},
		"our id is wrong":       {authntest.Answer{Status: http.StatusBadRequest, Body: `{"error":"invalid_grant"}`}, "invalid_grant"},
		"our key is wrong":      {authntest.Answer{Status: http.StatusBadRequest, Body: `{"error":"invalid_client"}`}, "invalid_client"},
		"bad request":           {authntest.Answer{Status: http.StatusBadRequest, Body: `{"error":"invalid_request"}`}, "invalid_request"},
		"unreachable":           {authntest.Answer{}, "connection refused"},
		"failing":               {authntest.Answer{Status: http.StatusBadGateway, Body: "<html>"}, "apple answered 502"},
		"too many requests":     {authntest.Answer{Status: http.StatusTooManyRequests}, "apple answered 429"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			first := f.signInByApple(t, nil)
			f.web.Break(revokePath, tc.answer)
			f.logs.Reset()
			require.NoError(t, f.DeleteMe(f.as(t, first.Tokens)), "deleting never fails because of Apple")
			f.requireEnded(t, first.Tokens)
			_, done, failed := f.job(t)
			require.Equal(t, tc.logged == "", done)
			require.Equal(t, tc.logged != "", f.hasToken(t))
			require.False(t, failed, "never given up at once")
			require.NotContains(t, f.logs.String(), "refresh-apple-asha")
			if tc.logged == "" {
				return
			}
			require.Contains(t, f.logs.String(), "job failed, will be retried")
			require.Contains(t, f.logs.String(), tc.logged)

			f.web.Repair(revokePath)
			f.retry(t)
			attempts, done, _ := f.job(t)
			require.Equal(t, 2, attempts)
			require.True(t, done)
			require.False(t, f.hasToken(t))
		})
	}
}

func TestSlowAppleDoesNotBlockTheJob(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := f.as(t, f.signInByApple(t, nil).Tokens)
	f.web.Break(revokePath, authntest.Answer{Hang: true})
	require.NoError(t, f.DeleteMe(ctx))
	_, done, _ := f.job(t)
	require.False(t, done)
	require.True(t, f.hasToken(t))
}

func TestTokenThatCannotBeOpened(t *testing.T) {
	t.Parallel()
	t.Run("its key is missing", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		ctx := f.as(t, f.signInByApple(t, nil).Tokens)
		tokens := f.Service.apple.tokens
		f.Service.apple.tokens = newSealer(config.Key{}, config.Key{}) // as without Apple's settings
		require.NoError(t, f.DeleteMe(ctx))
		_, done, failed := f.job(t)
		require.False(t, done || failed, "someone can still correct the settings")
		require.Contains(t, f.logs.String(), "its key is not in the settings")

		f.Service.apple.tokens = tokens
		f.retry(t)
		require.Len(t, f.web.Revokes(), 1)
		require.False(t, f.hasToken(t))
	})
	t.Run("it is damaged", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		ctx := f.as(t, f.signInByApple(t, nil).Tokens)
		f.exec(t, `UPDATE authn.auth_identities SET apple_refresh_token_enc = apple_refresh_token_enc || '\x00'`)
		require.NoError(t, f.DeleteMe(ctx))
		_, _, failed := f.job(t)
		require.True(t, failed)
		require.Contains(t, f.logs.String(), "job failed for good")
		require.Empty(t, f.web.Revokes())
	})
}

// Two Apple users with one verified email share an account.
func TestEveryAppleTokenIsRevoked(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.signInByApple(t, nil)
	result, err := f.apple(t, map[string]any{"sub": "apple-two"}, "apple-two")
	require.NoError(t, err)
	f.exec(t, `UPDATE authn.auth_identities SET apple_refresh_token_enc = apple_refresh_token_enc || '\x00' WHERE provider_id = 'apple-asha'`)
	f.web.Break(revokePath, authntest.Answer{})
	require.NoError(t, f.DeleteMe(f.as(t, result.Tokens)))
	_, done, failed := f.job(t)
	require.False(t, done || failed, "the other token can still be revoked")

	f.web.Repair(revokePath)
	f.retry(t)
	require.Len(t, f.web.Revokes(), 1)
	require.Equal(t, "refresh-apple-two", f.web.Revokes()[0].Get("token"))
	_, _, failed = f.job(t)
	require.True(t, failed, "only the damaged one is left")
}

func TestReturnBetweenTwoRevokes(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.signInByApple(t, nil)
	result, err := f.apple(t, map[string]any{"sub": "apple-two"}, "apple-two")
	require.NoError(t, err)
	var back SignIn
	f.web.Before(revokePath, func() { back = f.signInByEmail(t, asha) })
	require.NoError(t, f.DeleteMe(f.as(t, result.Tokens)))
	require.True(t, back.Restored)
	require.Len(t, f.web.Revokes(), 1, "only the one Apple was being asked about")
	require.Equal(t, "refresh-apple-asha", f.web.Revokes()[0].Get("token"))
	var left string
	require.NoError(t, f.db.QueryRow(t.Context(),
		"SELECT provider_id FROM authn.auth_identities WHERE apple_refresh_token_enc IS NOT NULL").Scan(&left))
	require.Equal(t, "apple-two", left)
	_, done, _ := f.job(t)
	require.True(t, done)
}

func TestReturnBeforeTheRevoke(t *testing.T) {
	t.Parallel()
	for name, signIn := range map[string]func(*testing.T, *fixture) SignIn{
		"with Apple": func(t *testing.T, f *fixture) SignIn { return f.signInByApple(t, nil) },
		"by email":   func(t *testing.T, f *fixture) SignIn { return f.signInByEmail(t, asha) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			ctx := f.as(t, f.signInByApple(t, nil).Tokens)
			f.web.Break(revokePath, authntest.Answer{})
			require.NoError(t, f.DeleteMe(ctx))
			f.web.Repair(revokePath)
			back := signIn(t, f)
			require.True(t, back.Restored)

			f.retry(t)
			_, done, _ := f.job(t)
			require.True(t, done)
			require.Empty(t, f.web.Revokes())
			require.True(t, f.hasToken(t), "the next deletion needs it")
			require.NoError(t, f.DeleteMe(f.as(t, f.refresh(t, back.Tokens.Refresh))))
			require.Len(t, f.web.Revokes(), 1)
			require.False(t, f.hasToken(t))
		})
	}
}

func TestReturnDuringTheRevoke(t *testing.T) {
	t.Parallel()
	t.Run("with Apple", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		ctx := f.as(t, f.signInByApple(t, nil).Tokens)
		f.nextAppleToken(t, "newer")
		var back SignIn
		f.web.Before(revokePath, func() { back = f.signInByApple(t, nil) })
		require.NoError(t, f.DeleteMe(ctx))
		require.True(t, back.Restored)
		f.requireSignedIn(t, back.Tokens)
		require.Equal(t, "refresh-apple-asha", f.web.Revokes()[0].Get("token"), "the old one")
		require.Equal(t, "newer", f.savedToken(t), "the new one stays")
	})
	t.Run("by email", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		ctx := f.as(t, f.signInByApple(t, nil).Tokens)
		var back SignIn
		f.web.Before(revokePath, func() { back = f.signInByEmail(t, asha) })
		require.NoError(t, f.DeleteMe(ctx))
		require.True(t, back.Restored)
		f.requireSignedIn(t, back.Tokens)
		require.False(t, f.hasToken(t), "a revoked token is not kept")
		require.Equal(t, back.User.ID, f.signInByApple(t, nil).User.ID)
		require.True(t, f.hasToken(t))
	})
}

func TestDeleteAtTheSameTime(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	first := f.signInByApple(t, nil)
	sessions := []context.Context{
		f.as(t, first.Tokens), f.as(t, first.Tokens), f.as(t, f.start(t, first.User.ID)), f.as(t, f.start(t, first.User.ID)),
	}
	deleted := 0
	for _, err := range together(len(sessions), func(i int) error { return f.DeleteMe(sessions[i]) }) {
		if err == nil {
			deleted++
			continue
		}
		require.ErrorIs(t, err, errUnauthenticated)
	}
	require.Equal(t, 1, deleted)
	_, done, _ := f.job(t) // and there is only one
	require.True(t, done)
	require.Len(t, f.web.Revokes(), 1)
}

// Whichever comes first, nothing of a deleted account keeps working.
func TestDeleteWhileThePhoneIsBusy(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	for range 20 {
		user := f.user(t)
		one, two := f.start(t, user), f.start(t, user)
		f.register(t, f.as(t, two), phone("two"))
		ctx, busy := f.as(t, one), f.as(t, two)
		var fresh Tokens
		errs := together(4, func(i int) (err error) {
			switch i {
			case 0:
				return f.DeleteMe(ctx)
			case 1:
				fresh, err = f.Refresh(ctx, two.Refresh)
			case 2:
				err = f.RegisterDevice(busy, phone("two"))
			case 3:
				_, err = f.UpdateMe(busy, ProfileChange{Name: new("Asha")})
			}
			return err
		})
		require.NoError(t, errs[0])
		for _, err := range errs[1:] {
			if err != nil {
				require.ErrorIs(t, err, errUnauthenticated)
			}
		}
		require.Zero(t, f.count(t, "devices"))
		f.exec(t, "UPDATE authn.users SET status = 'active', deleted_at = NULL WHERE id = $1", user)
		f.requireEnded(t, one)
		f.requireEnded(t, two)
		if fresh.Access != "" {
			f.requireEnded(t, fresh)
		}
	}
}

// The account ends deleted with no session, or restored with the new one.
func TestSignInWhileDeleting(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	for range 20 {
		before := f.signInByApple(t, nil)
		ctx := f.as(t, before.Tokens)
		var back SignIn
		require.NoError(t, errors.Join(together(2, func(i int) (err error) {
			if i == 0 {
				return f.DeleteMe(ctx)
			}
			back, err = f.apple(t, nil, "apple-asha") //nolint:contextcheck // another phone
			return err
		})...))
		require.Equal(t, before.User.ID, back.User.ID)
		f.requireEnded(t, before.Tokens)
		if back.Restored {
			f.requireSignedIn(t, back.Tokens)
			require.True(t, f.hasToken(t))
		} else {
			f.requireEnded(t, back.Tokens)
			require.False(t, f.hasToken(t))
		}
		f.exec(t, "DELETE FROM platform.rate_limits")
	}
	require.Equal(t, 1, f.count(t, "users"))
	require.Zero(t, bytes.Count(f.logs.Bytes(), []byte(`"level":"ERROR"`)))
}
