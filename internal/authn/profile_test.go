package authn

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/sangh-social/monolith-backend/internal/platform/apperr"
)

// signedIn signs up a new account and returns the context of its requests.
func (f *fixture) signedIn(t *testing.T) context.Context {
	t.Helper()
	return f.as(t, f.start(t, f.user(t)))
}

func (f *fixture) as(t *testing.T, tokens Tokens) context.Context {
	t.Helper()
	ctx, err := f.Authenticate(t.Context(), "getMe", tokens.Access)
	require.NoError(t, err)
	return ctx
}

func (f *fixture) update(t *testing.T, ctx context.Context, c ProfileChange) Me {
	t.Helper()
	me, err := f.UpdateMe(ctx, c)
	require.NoError(t, err)
	return me
}

func (f *fixture) onboard(t *testing.T, ctx context.Context, handle string) Me {
	t.Helper()
	_, err := f.ConfirmAge(ctx, true)
	require.NoError(t, err)
	me := f.update(t, ctx, ProfileChange{Name: new("Asha"), Handle: &handle})
	require.True(t, me.Onboarded)
	return me
}

func TestOnboardingInAnyOrder(t *testing.T) {
	t.Parallel()
	steps := map[string]func(*fixture, context.Context) (Me, error){
		"age": func(f *fixture, ctx context.Context) (Me, error) { return f.ConfirmAge(ctx, true) },
		"handle": func(f *fixture, ctx context.Context) (Me, error) {
			return f.UpdateMe(ctx, ProfileChange{Handle: new("asha")})
		},
		"name": func(f *fixture, ctx context.Context) (Me, error) {
			return f.UpdateMe(ctx, ProfileChange{Name: new("Asha")})
		},
	}
	for _, order := range [][]string{
		{"age", "handle", "name"}, {"age", "name", "handle"}, {"handle", "name", "age"}, {"name", "age", "handle"},
	} {
		t.Run(strings.Join(order, " "), func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			tokens := f.start(t, f.user(t))
			ctx := f.as(t, tokens)
			for i, step := range order {
				_, err := f.Authenticate(t.Context(), "registerDevice", tokens.Access)
				require.ErrorIs(t, err, errOnboardingRequired)
				f.wait(time.Second)
				me, err := steps[step](f, ctx)
				require.NoError(t, err)
				require.Equal(t, i == len(order)-1, me.Onboarded, step)
			}
			_, err := f.Authenticate(t.Context(), "registerDevice", tokens.Access)
			require.NoError(t, err, "the same token works at once")

			finished := f.time
			f.wait(time.Minute)
			for _, step := range order {
				_, err := steps[step](f, ctx)
				require.NoError(t, err)
			}
			var age, onboarded time.Time
			require.NoError(t, f.db.QueryRow(t.Context(),
				"SELECT age_confirmed_at, onboarded_at FROM authn.users WHERE handle = 'asha'").Scan(&age, &onboarded))
			require.True(t, onboarded.Equal(finished), "set once")
			require.False(t, age.After(finished), "set once")
		})
	}
}

func TestOnboardingStepsAtTheSameTime(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := f.signedIn(t)
	require.NoError(t, errors.Join(together(3, func(i int) (err error) {
		switch i {
		case 0:
			_, err = f.ConfirmAge(ctx, true)
		case 1:
			_, err = f.UpdateMe(ctx, ProfileChange{Name: new("Asha")})
		default:
			_, err = f.UpdateMe(ctx, ProfileChange{Handle: new("asha")})
		}
		return err
	})...))
	me, err := f.GetMe(ctx)
	require.NoError(t, err)
	require.True(t, me.Onboarded, "no step undid another")
}

func TestAgeNotConfirmed(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := f.signedIn(t)
	_, err := f.ConfirmAge(ctx, false)
	require.ErrorIs(t, err, errAgeNotConfirmed)
	me, err := f.GetMe(ctx)
	require.NoError(t, err)
	require.False(t, me.AgeConfirmed)
}

func TestUnknownOperationNeedsOnboarding(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	_, err := f.Authenticate(t.Context(), "somethingNew", f.start(t, f.user(t)).Access)
	require.ErrorIs(t, err, errOnboardingRequired)
}

func TestUpdateMe(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := f.signedIn(t)
	me := f.update(t, ctx, ProfileChange{Name: new("  Jose\u0301\x00 "), Bio: new(" Hi\nthere\x07 ")})
	require.Equal(t, "José", *me.Name)
	require.Equal(t, "Hi\nthere", *me.Bio)

	me = f.update(t, ctx, ProfileChange{Name: new("Asha")})
	require.Equal(t, "Hi\nthere", *me.Bio, "what is not sent stays")
	me = f.update(t, ctx, ProfileChange{Bio: new("  ")})
	require.Nil(t, me.Bio)
	require.Equal(t, "Asha", *me.Name)

	got, err := f.GetMe(ctx)
	require.NoError(t, err)
	require.Equal(t, me, got)
}

func TestUpdateMeListsEveryBadField(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := f.signedIn(t)
	// In NFC this letter becomes two characters, so 60 of them pass the API spec.
	long := strings.Repeat("\u0958", 76)
	_, err := f.UpdateMe(ctx, ProfileChange{Name: &long, Bio: &long, Handle: new("a."), PhotoMediaID: new(uuid.New())})
	e, ok := apperr.As(err)
	require.True(t, ok)
	require.Equal(t, apperr.KindInvalid, e.Kind)
	fields, ok := e.Details["fields"].([]badField)
	require.True(t, ok)
	require.Len(t, fields, 4)

	_, err = f.UpdateMe(ctx, ProfileChange{Name: new("\u200b")})
	require.ErrorIs(t, err, invalidFields())
	require.Nil(t, f.update(t, ctx, ProfileChange{Bio: new("\u3164")}).Bio, "a bio that shows nothing is empty")
}

func TestDeletedPhotoStaysDeleted(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	result := f.signInByGoogle(t, nil)
	require.Equal(t, ashaPhoto, *result.User.PhotoURL)
	ctx := f.as(t, result.Tokens)
	require.NoError(t, f.DeletePhoto(ctx))
	require.NoError(t, f.DeletePhoto(ctx), "also when there is none")
	again := f.signInByGoogle(t, nil).User
	require.Nil(t, again.PhotoURL)
	require.Equal(t, "Asha Rao", *again.Name)
}

func TestDeletedSinceTheSessionCheck(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := f.signedIn(t)
	f.exec(t, "UPDATE authn.users SET status = 'deleted', deleted_at = $1", noon)
	_, err := f.UpdateMe(ctx, ProfileChange{Name: new("Asha")})
	require.ErrorIs(t, err, errUnauthenticated)
}

func TestNeedsASession(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	_, err := f.GetMe(t.Context())
	require.ErrorIs(t, err, errUnauthenticated)
	_, err = f.UpdateMe(t.Context(), ProfileChange{Name: new("Asha")})
	require.ErrorIs(t, err, errUnauthenticated)
	_, _, err = f.CheckHandle(t.Context(), "asha")
	require.ErrorIs(t, err, errUnauthenticated)
	require.ErrorIs(t, f.RegisterDevice(t.Context(), phone("t")), errUnauthenticated)
	require.ErrorIs(t, f.DeleteDevice(t.Context(), uuid.New()), errUnauthenticated)
}
