package authn

import (
	"bytes"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/sangh-social/monolith-backend/internal/authn/authntest"
	"github.com/sangh-social/monolith-backend/internal/platform/caller"
	"github.com/sangh-social/monolith-backend/internal/platform/config"
	"github.com/sangh-social/monolith-backend/internal/platform/db"
	"github.com/sangh-social/monolith-backend/internal/platform/logging"
	"github.com/sangh-social/monolith-backend/internal/platform/outbox"
	"github.com/sangh-social/monolith-backend/internal/platform/ratelimit"
	"github.com/sangh-social/monolith-backend/internal/platform/testdb"
)

type fixture struct {
	*Service
	time  time.Time
	logs  *bytes.Buffer
	inbox *inbox
	web   *authntest.Providers
	jobs  *outbox.Outbox // runs handlers at once; its Resend tries failed ones again
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{time: noon, logs: &bytes.Buffer{}, inbox: &inbox{}, web: authntest.New(t)}
	log := logging.New(f.logs, slog.LevelDebug, "json", "test")
	d, now := testdb.New(t), func() time.Time { return f.time }
	f.jobs = outbox.New(d, nil, now, log)
	f.Service = New(Deps{
		DB: d, Now: now, Log: log, Limiter: ratelimit.New(d, now, ratelimit.DefaultRules()), Mailer: f.inbox, Jobs: f.jobs,
		Key: newKey, PreviousKey: oldKey, ReviewEmail: reviewer, ReviewCode: config.NewSecret(reviewCode),
		GoogleClientIDs: []string{"2-web.apps.googleusercontent.com", authntest.GoogleClientID},
		Apple:           appleSettings(t), Web: f.web,
	})
	require.NoError(t, f.jobs.Register(f.Subscriptions()...))
	return f
}

func (f *fixture) wait(d time.Duration) { f.time = f.time.Add(d) }

func (f *fixture) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	_, err := f.db.Exec(t.Context(), sql, args...)
	require.NoError(t, err)
}

// user signs up a new account.
func (f *fixture) user(t *testing.T) uuid.UUID {
	t.Helper()
	result, err := f.SignInForDev(t.Context(), uuid.NewString()+"@example.com")
	require.NoError(t, err)
	return result.User.ID
}

func (f *fixture) start(t *testing.T, user uuid.UUID) Tokens {
	t.Helper()
	var tokens Tokens
	require.NoError(t, f.db.InTx(t.Context(), func(tx *db.Tx) (err error) {
		tokens, err = f.StartSession(t.Context(), tx, user)
		return err
	}))
	return tokens
}

func (f *fixture) refresh(t *testing.T, token string) Tokens {
	t.Helper()
	tokens, err := f.Refresh(t.Context(), token)
	require.NoError(t, err)
	return tokens
}

func (f *fixture) requireSignedIn(t *testing.T, tokens Tokens) {
	t.Helper()
	_, err := f.Authenticate(t.Context(), "getMe", tokens.Access)
	require.NoError(t, err)
}

func (f *fixture) requireEnded(t *testing.T, tokens Tokens) {
	t.Helper()
	_, err := f.Authenticate(t.Context(), "getMe", tokens.Access)
	require.ErrorIs(t, err, errUnauthenticated)
	_, err = f.Refresh(t.Context(), tokens.Refresh)
	require.ErrorIs(t, err, errUnauthenticated)
}

func TestAuthenticate(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	user := f.user(t)
	tokens := f.start(t, user)

	ctx, err := f.Authenticate(t.Context(), "getMe", tokens.Access)
	require.NoError(t, err)
	got, ok := caller.User(ctx)
	require.True(t, ok)
	require.Equal(t, user, got)

	f.wait(16 * time.Minute)
	_, err = f.Authenticate(t.Context(), "getMe", tokens.Access)
	require.ErrorIs(t, err, errTokenExpired)
	f.requireSignedIn(t, f.refresh(t, tokens.Refresh))
}

func TestRefreshKeepsTheUserSignedIn(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	tokens := f.start(t, f.user(t))
	for range 3 {
		f.wait(29 * 24 * time.Hour)
		next := f.refresh(t, tokens.Refresh)
		require.NotEqual(t, tokens.Refresh, next.Refresh)
		tokens = next
	}
	f.requireSignedIn(t, tokens)

	f.wait(30 * 24 * time.Hour)
	_, err := f.Refresh(t.Context(), tokens.Refresh)
	require.ErrorIs(t, err, errUnauthenticated)
}

func TestRefreshAfterALostReply(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	first := f.start(t, f.user(t))
	lost := f.refresh(t, first.Refresh)
	f.wait(30 * time.Second)
	f.refresh(t, first.Refresh)
	f.wait(30 * time.Second)
	last := f.refresh(t, first.Refresh)
	require.Equal(t, lost.Refresh, last.Refresh)
	require.NotContains(t, f.logs.String(), "old refresh token used")

	last = f.refresh(t, last.Refresh)
	f.requireSignedIn(t, last)
}

func TestReuseEndsTheSession(t *testing.T) {
	t.Parallel()
	for name, reuse := range map[string]func(*testing.T, *fixture, Tokens) (old string, current Tokens){
		"after the grace period": func(t *testing.T, f *fixture, first Tokens) (string, Tokens) {
			current := f.refresh(t, first.Refresh)
			f.wait(61 * time.Second)
			return first.Refresh, current
		},
		"the grace period is not extended by using it": func(t *testing.T, f *fixture, first Tokens) (string, Tokens) {
			f.refresh(t, first.Refresh)
			f.wait(50 * time.Second)
			current := f.refresh(t, first.Refresh)
			f.wait(11 * time.Second)
			return first.Refresh, current
		},
		"two tokens back": func(t *testing.T, f *fixture, first Tokens) (string, Tokens) {
			second := f.refresh(t, first.Refresh)
			return first.Refresh, f.refresh(t, second.Refresh)
		},
		"a wrong secret": func(t *testing.T, _ *fixture, first Tokens) (string, Tokens) {
			id, _, ok := parseRefreshToken(first.Refresh)
			require.True(t, ok)
			return refreshToken(id, newSecret()), first
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			user := f.user(t)
			other := f.start(t, user)
			old, current := reuse(t, f, f.start(t, user))
			f.requireSignedIn(t, current)

			_, err := f.Refresh(t.Context(), old)
			require.ErrorIs(t, err, errUnauthenticated)
			f.requireEnded(t, current)
			f.requireSignedIn(t, other)
			require.Contains(t, f.logs.String(), "old refresh token used, session ended")
			require.Contains(t, f.logs.String(), user.String())
			require.NotContains(t, f.logs.String(), old)
		})
	}
}

func TestRefreshAtTheSameTime(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	first := f.start(t, f.user(t))
	results := make([]Tokens, 8)
	errs := make([]error, len(results))
	ready := make(chan struct{})
	var wg sync.WaitGroup
	for i := range results {
		wg.Go(func() {
			<-ready
			results[i], errs[i] = f.Refresh(t.Context(), first.Refresh)
		})
	}
	close(ready)
	wg.Wait()
	for i, r := range results {
		require.NoError(t, errs[i])
		require.Equal(t, results[0].Refresh, r.Refresh, "whichever reply arrives, the token works")
	}
	f.wait(15 * time.Minute)
	f.requireSignedIn(t, f.refresh(t, results[0].Refresh))
}

// The app gives up on a refresh and repeats it, and the server handles the first
// one last. The app has only the reply to the repeat.
func TestStalledRefreshArrivesLate(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	first := f.start(t, f.user(t))
	saved := f.refresh(t, first.Refresh)
	f.wait(20 * time.Second)
	f.refresh(t, first.Refresh)

	f.wait(15 * time.Minute)
	f.requireSignedIn(t, f.refresh(t, saved.Refresh))
}

func TestRepeatedRefreshAfterAKeyChange(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	first := f.start(t, f.user(t))
	lost := f.refresh(t, first.Refresh)
	f.signer = newSigner(f.now, oldKey, newKey)
	last := f.refresh(t, first.Refresh)
	require.NotEqual(t, lost.Refresh, last.Refresh)
	f.requireSignedIn(t, f.refresh(t, last.Refresh))
}

func TestRefreshRefused(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	unknown := refreshToken(uuid.New(), newSecret())
	for _, token := range []string{"", "x", unknown} {
		_, err := f.Refresh(t.Context(), token)
		require.ErrorIs(t, err, errUnauthenticated)
	}
}

func TestInactiveAccounts(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	for _, change := range []string{"status = 'suspended'", "status = 'deleted', deleted_at = now()"} {
		user := f.user(t)
		tokens := f.start(t, user)
		f.requireSignedIn(t, tokens)
		f.exec(t, "UPDATE authn.users SET "+change+" WHERE id = $1", user)
		f.requireEnded(t, tokens)
	}
}

func TestLogout(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	user := f.user(t)
	phone, tablet := f.start(t, user), f.start(t, user)
	for i, tokens := range []Tokens{phone, tablet} {
		session, _, ok := parseRefreshToken(tokens.Refresh)
		require.True(t, ok)
		device := uuid.New()
		f.exec(t, "INSERT INTO authn.devices (id, user_id, fcm_token, platform) VALUES ($1, $2, $3, 'android')", device, user, string(rune('a'+i)))
		f.exec(t, "UPDATE authn.sessions SET device_id = $1 WHERE id = $2", device, session)
	}

	ctx, err := f.Authenticate(t.Context(), "getMe", phone.Access)
	require.NoError(t, err)
	require.NoError(t, f.Logout(ctx))
	require.NoError(t, f.Logout(ctx), "a repeat changes nothing")
	f.requireEnded(t, phone)
	f.requireSignedIn(t, tablet)

	var left string
	require.NoError(t, f.db.QueryRow(t.Context(), "SELECT string_agg(fcm_token, ',') FROM authn.devices").Scan(&left))
	require.Equal(t, "b", left, "only the phone that signed out stops getting pushes")

	require.ErrorIs(t, f.Logout(t.Context()), errUnauthenticated, "without a session")
}

func TestCleanSessions(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	user := f.user(t)
	f.start(t, user) // expires after 30 days
	out := f.start(t, user)
	ctx, err := f.Authenticate(t.Context(), "getMe", out.Access)
	require.NoError(t, err)
	require.NoError(t, f.Logout(ctx))

	clean := func() int {
		n, err := f.CleanSessions(t.Context())
		require.NoError(t, err)
		return n
	}
	f.wait(7 * 24 * time.Hour)
	require.Zero(t, clean())
	f.wait(time.Second)
	require.Equal(t, 1, clean(), "the one that signed out")
	f.wait(30 * 24 * time.Hour)
	require.Equal(t, 2, clean(), "the ones that expired, one of them from signing up")
}
