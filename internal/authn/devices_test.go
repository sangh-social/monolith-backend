package authn

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/sangh-social/monolith-backend/internal/platform/caller"
)

func phone(token string) Device { return Device{ID: uuid.New(), PushToken: token, Platform: "android"} }

func (f *fixture) register(t *testing.T, ctx context.Context, d Device) {
	t.Helper()
	require.NoError(t, f.RegisterDevice(ctx, d))
}

// owners returns the user of each push token.
func (f *fixture) owners(t *testing.T) map[string]uuid.UUID {
	t.Helper()
	rows, err := f.db.Query(t.Context(), "SELECT fcm_token, user_id FROM authn.devices")
	require.NoError(t, err)
	defer rows.Close()
	got := map[string]uuid.UUID{}
	for rows.Next() {
		var token string
		var user uuid.UUID
		require.NoError(t, rows.Scan(&token, &user))
		got[token] = user
	}
	require.NoError(t, rows.Err())
	return got
}

func userOf(t *testing.T, ctx context.Context) uuid.UUID {
	t.Helper()
	id, ok := caller.User(ctx)
	require.True(t, ok)
	return id
}

func TestRegisterDevice(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx, other := f.signedIn(t), f.signedIn(t)
	d := phone("token1")
	f.register(t, ctx, d)
	f.register(t, other, phone("other"))

	f.wait(time.Hour)
	d.PushToken, d.Platform = "token2", "ios"
	f.register(t, ctx, d)
	require.Equal(t, map[string]uuid.UUID{"token2": userOf(t, ctx), "other": userOf(t, other)}, f.owners(t))
	var platform string
	var seen time.Time
	require.NoError(t, f.db.QueryRow(t.Context(),
		"SELECT platform, last_seen_at FROM authn.devices WHERE id = $1", d.ID).Scan(&platform, &seen))
	require.Equal(t, "ios", platform)
	require.True(t, seen.Equal(f.time))

	require.NoError(t, f.Logout(ctx))
	require.Equal(t, map[string]uuid.UUID{"other": userOf(t, other)}, f.owners(t), "signing out stops the pushes")
	require.ErrorIs(t, f.RegisterDevice(ctx, d), errUnauthenticated, "a late request does not start them again")
	require.Equal(t, 1, f.count(t, "devices"))
}

func TestPhoneChangesUser(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	before, after := f.signedIn(t), f.signedIn(t)
	d := phone("token")
	f.register(t, before, d) // and never signs out
	f.register(t, after, d)
	require.Equal(t, map[string]uuid.UUID{"token": userOf(t, after)}, f.owners(t))

	require.NoError(t, f.Logout(before))
	require.NoError(t, f.DeleteDevice(before, d.ID))
	require.Equal(t, 1, f.count(t, "devices"), "the phone is no longer theirs")
}

func TestPushTokenMovesToAnotherDevice(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	before, after := f.signedIn(t), f.signedIn(t)
	f.register(t, before, phone("token"))
	f.register(t, before, phone("token"))
	require.Equal(t, map[string]uuid.UUID{"token": userOf(t, before)}, f.owners(t), "the app was installed again")
	f.register(t, after, phone("token"))
	require.Equal(t, map[string]uuid.UUID{"token": userOf(t, after)}, f.owners(t))
}

func TestAnotherUsersDeviceIsSafe(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	owner, other := f.signedIn(t), f.signedIn(t)
	d, own := phone("token"), phone("own")
	f.register(t, owner, d)
	f.register(t, other, own)
	want := f.owners(t)

	require.ErrorIs(t, f.RegisterDevice(other, Device{ID: d.ID, PushToken: "mine", Platform: "ios"}), errNotYourDevice)
	require.ErrorIs(t, f.RegisterDevice(other, Device{ID: d.ID, PushToken: "own", Platform: "ios"}), errNotYourDevice)
	require.NoError(t, f.DeleteDevice(other, d.ID), "the same answer as for one that does not exist")
	require.Equal(t, want, f.owners(t))

	require.NoError(t, f.Logout(other))
	require.Equal(t, map[string]uuid.UUID{"token": userOf(t, owner)}, f.owners(t), "a refused device is not linked")
}

func TestDeleteDevice(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := f.signedIn(t)
	d, tablet := phone("phone"), phone("tablet")
	f.register(t, ctx, d)
	f.register(t, ctx, tablet)
	require.NoError(t, f.DeleteDevice(ctx, d.ID))
	require.NoError(t, f.DeleteDevice(ctx, d.ID), "a repeat changes nothing")
	require.Equal(t, map[string]uuid.UUID{"tablet": userOf(t, ctx)}, f.owners(t))
}

func TestPushTokenRefused(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := f.signedIn(t)
	for _, token := range []string{"a b", "a\x00b", "é", strings.Repeat("a", maxPushToken+1)} {
		require.ErrorIs(t, f.RegisterDevice(ctx, phone(token)), invalidFields())
	}
	// Random text, because Postgres would compress a repeated letter.
	f.register(t, ctx, phone(uuidText(maxPushToken)))
}

func uuidText(n int) string {
	var s strings.Builder
	for s.Len() < n {
		s.WriteString(uuid.NewString())
	}
	return s.String()[:n]
}

func TestRegisterAtTheSameTime(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	users := make([]context.Context, 6)
	for i := range users {
		users[i] = f.signedIn(t)
	}
	same := phone("same-device")
	require.NoError(t, errors.Join(together(len(users), func(i int) error {
		return f.RegisterDevice(users[i], phone("same-token"))
	})...), "one token, many devices")
	require.NoError(t, errors.Join(together(len(users), func(i int) error {
		return f.RegisterDevice(users[i], same)
	})...), "one phone, many users")
	require.Len(t, f.owners(t), 2)
}

// Two phones that swap push tokens want the same rows in the opposite order.
func TestSwappedPushTokens(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := f.signedIn(t)
	a, b := phone("token-a"), phone("token-b")
	for range 5 {
		f.register(t, ctx, a)
		f.register(t, ctx, b)
		a.PushToken, b.PushToken = b.PushToken, a.PushToken
		require.NoError(t, errors.Join(together(2, func(i int) error {
			return f.RegisterDevice(ctx, []Device{a, b}[i])
		})...))
	}
}

// A phone must not keep getting pushes after signing out, whichever comes first.
func TestLogoutWhileRegistering(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	user := f.user(t)
	for range 20 {
		ctx := f.as(t, f.start(t, user))
		errs := together(2, func(i int) error {
			if i == 0 {
				return f.Logout(ctx)
			}
			return f.RegisterDevice(ctx, phone("token"))
		})
		require.NoError(t, errs[0])
		if errs[1] != nil {
			require.ErrorIs(t, errs[1], errUnauthenticated)
		}
		require.Zero(t, f.count(t, "devices"))
	}
}

// signedInTwice returns two sessions of one phone, which never signed out of older.
func (f *fixture) signedInTwice(t *testing.T) (older, newer Tokens, d Device) {
	t.Helper()
	user := f.user(t)
	older, newer, d = f.start(t, user), f.start(t, user), phone("token")
	f.register(t, f.as(t, older), d)
	f.register(t, f.as(t, newer), d)
	return older, newer, d
}

func TestEndingAnOlderSessionKeepsTheDevice(t *testing.T) {
	t.Parallel()
	for name, end := range map[string]func(*testing.T, *fixture, Tokens){
		"late logout": func(t *testing.T, f *fixture, older Tokens) {
			require.NoError(t, f.Logout(f.as(t, older)))
		},
		"reuse of an old refresh token": func(t *testing.T, f *fixture, older Tokens) {
			f.refresh(t, older.Refresh)
			f.wait(61 * time.Second)
			_, err := f.Refresh(t.Context(), older.Refresh)
			require.ErrorIs(t, err, errUnauthenticated)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			older, newer, _ := f.signedInTwice(t)
			end(t, f, older)
			f.requireEnded(t, older)
			require.Equal(t, 1, f.count(t, "devices"))
			require.NoError(t, f.Logout(f.as(t, newer)))
			require.Zero(t, f.count(t, "devices"))
		})
	}
}

func TestLogoutDeletesTheDeviceDespiteAnOlderSession(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	older, newer, _ := f.signedInTwice(t)
	require.NoError(t, f.Logout(f.as(t, newer)))
	require.Zero(t, f.count(t, "devices"), "nobody is signed in on the phone")
	f.requireSignedIn(t, older)
}

func TestBothSessionsOfAPhoneEndAtOnce(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	for range 10 {
		older, newer, _ := f.signedInTwice(t)
		sessions := []context.Context{f.as(t, older), f.as(t, newer)}
		require.NoError(t, errors.Join(together(2, func(i int) error { return f.Logout(sessions[i]) })...))
		require.Zero(t, f.count(t, "devices"))
	}
}

func TestBothSessionsOfAPhoneRegisterAtOnce(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	user, id := f.user(t), uuid.New()
	for range 10 {
		sessions := []context.Context{f.as(t, f.start(t, user)), f.as(t, f.start(t, user))}
		require.NoError(t, errors.Join(together(2, func(i int) error {
			return f.RegisterDevice(sessions[i], Device{ID: id, PushToken: uuid.NewString(), Platform: "ios"})
		})...))
		var linked int
		require.NoError(t, f.db.QueryRow(t.Context(),
			"SELECT count(*) FROM authn.sessions WHERE device_id = $1", id).Scan(&linked))
		require.Equal(t, 1, linked)
	}
}

func TestCleanSessionsDeletesDevices(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	older, newer, d := f.signedInTwice(t)
	f.register(t, f.signedIn(t), phone("expires"))
	out := f.signedIn(t)
	f.register(t, out, phone("out"))
	require.NoError(t, f.Logout(out))

	f.wait(20 * 24 * time.Hour)
	newer = f.refresh(t, newer.Refresh)
	f.wait(17*24*time.Hour + time.Second) // 37 days after the others were last used
	_, err := f.Refresh(t.Context(), older.Refresh)
	require.ErrorIs(t, err, errUnauthenticated)
	_, err = f.CleanSessions(t.Context())
	require.NoError(t, err)
	require.Equal(t, map[string]uuid.UUID{d.PushToken: userOf(t, f.as(t, f.refresh(t, newer.Refresh)))}, f.owners(t))
}

// A signed-out session still names the device, which the phone may use again.
func TestCleanSessionsKeepsADeviceRegisteredAgain(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	user, d := f.user(t), phone("token")
	out := f.as(t, f.start(t, user))
	f.register(t, out, d)
	require.NoError(t, f.Logout(out))
	f.register(t, f.as(t, f.start(t, user)), d)
	f.wait(7*24*time.Hour + time.Second)
	n, err := f.CleanSessions(t.Context())
	require.NoError(t, err)
	require.Equal(t, 1, n)
	require.Equal(t, 1, f.count(t, "devices"))
}
