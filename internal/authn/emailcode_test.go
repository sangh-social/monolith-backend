package authn

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/sangh-social/monolith-backend/internal/platform/apperr"
	"github.com/sangh-social/monolith-backend/internal/platform/caller"
	"github.com/sangh-social/monolith-backend/internal/platform/mail"
)

const (
	asha       = "asha@example.com"
	reviewer   = "review@example.com"
	reviewCode = "246810"
)

// inbox is a Mailer that keeps what it was given.
type inbox struct {
	mu   sync.Mutex
	sent []mail.Message
	err  error // nothing is sent
	lost error // it is sent, but the caller gets this
}

func (i *inbox) Send(_ context.Context, m mail.Message) error {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.err != nil {
		return i.err
	}
	i.sent = append(i.sent, m)
	return i.lost
}

var sixDigits = regexp.MustCompile(`\b[0-9]{6}\b`)

func (i *inbox) lastCode(t *testing.T) string {
	t.Helper()
	i.mu.Lock()
	defer i.mu.Unlock()
	require.NotEmpty(t, i.sent)
	code := sixDigits.FindString(i.sent[len(i.sent)-1].Text)
	require.NotEmpty(t, code)
	return code
}

func fromPhone(t *testing.T) context.Context {
	t.Helper()
	return caller.WithIP(t.Context(), netip.MustParseAddr("203.0.113.7"))
}

// code asks for a code and returns it.
func (f *fixture) code(t *testing.T, email string) string {
	t.Helper()
	require.NoError(t, f.SendCode(fromPhone(t), email))
	return f.inbox.lastCode(t)
}

func (f *fixture) signInByEmail(t *testing.T, email string) SignIn {
	t.Helper()
	result, err := f.SignInWithCode(fromPhone(t), email, f.code(t, email))
	require.NoError(t, err)
	return result
}

func (f *fixture) requireRefused(t *testing.T, email, code string) {
	t.Helper()
	_, err := f.SignInWithCode(fromPhone(t), email, code)
	require.ErrorIs(t, err, errInvalidCode)
}

func (f *fixture) count(t *testing.T, table string) (n int) {
	t.Helper()
	require.NoError(t, f.db.QueryRow(t.Context(), "SELECT count(*) FROM authn."+table).Scan(&n))
	return n
}

// wrong returns a code that is not code.
func wrong(code string) string {
	if code == "000000" {
		return "111111"
	}
	return "000000"
}

func TestEmailSignIn(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	first := f.signInByEmail(t, asha)
	f.requireSignedIn(t, first.Tokens)
	require.Equal(t, asha, f.inbox.sent[0].To)
	require.False(t, first.Restored)
	require.Equal(t, Me{
		ID: first.User.ID, Email: new(asha), Status: "active", SignInMethods: []string{"email"},
		CreatedAt: first.User.CreatedAt,
	}, first.User)
	require.True(t, first.User.CreatedAt.Equal(noon))
	require.Contains(t, f.logs.String(), "account created")

	f.logs.Reset()
	f.wait(time.Hour)
	again := f.signInByEmail(t, "  ASHA@Example.com ")
	require.Equal(t, first.User.ID, again.User.ID, "capitals and spaces do not matter")
	require.Equal(t, asha, f.inbox.sent[1].To)
	require.NotEqual(t, first.Tokens.Refresh, again.Tokens.Refresh)
	require.NotContains(t, f.logs.String(), "account created")
	f.requireSignedIn(t, f.refresh(t, first.Tokens.Refresh)) // the other phone stays signed in
}

func TestCodeIsNotStored(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	code := f.code(t, asha)
	var row string
	require.NoError(t, f.db.QueryRow(t.Context(), `
		SELECT (SELECT string_agg(c::text, ' ') FROM authn.login_codes c)
		    || (SELECT string_agg(r::text, ' ') FROM platform.rate_limits r)`).Scan(&row))
	require.NotContains(t, row, asha)
	require.NotContains(t, row, `,`+code+`,`)
	require.NotContains(t, f.logs.String(), asha)
	require.NotContains(t, f.logs.String(), code)

	hash := f.codes.email(asha)
	require.NotEqual(t, f.codes.code(hash, code), f.codes.code(f.codes.email("b@example.com"), code))
	require.NotEqual(t, hash, newCodeHasher(oldKey).email(asha), "the key matters")
}

func TestCodeRefused(t *testing.T) {
	t.Parallel()
	for name, spoil := range map[string]func(t *testing.T, f *fixture, code string) string{
		"wrong":   func(_ *testing.T, _ *fixture, code string) string { return wrong(code) },
		"expired": func(_ *testing.T, f *fixture, code string) string { f.wait(10 * time.Minute); return code },
		"used": func(t *testing.T, f *fixture, code string) string {
			_, err := f.SignInWithCode(fromPhone(t), asha, code)
			require.NoError(t, err)
			return code
		},
		"replaced by a newer one": func(t *testing.T, f *fixture, code string) string {
			for {
				f.wait(codeResend)
				if f.code(t, asha) != code { // one in a million is the same
					return code
				}
			}
		},
		"another email's": func(t *testing.T, f *fixture, _ string) string { return f.code(t, "b@example.com") },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			f.requireRefused(t, asha, spoil(t, f, f.code(t, asha)))
		})
	}
	t.Run("never asked for", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		f.requireRefused(t, asha, "000000")
		require.Zero(t, f.count(t, "users"))
	})
}

func TestCodeLastsTenMinutes(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	code := f.code(t, asha)
	f.wait(10*time.Minute - time.Millisecond)
	_, err := f.SignInWithCode(fromPhone(t), asha, code)
	require.NoError(t, err)
}

func TestFiveWrongTriesCancelTheCode(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	code := f.code(t, asha)
	for range 4 {
		f.requireRefused(t, asha, wrong(code))
	}
	_, err := f.SignInWithCode(fromPhone(t), asha, code)
	require.NoError(t, err, "the fifth try may be right")

	f.wait(codeResend)
	code = f.code(t, asha)
	// At the same time, so none may slip past the count.
	var wg sync.WaitGroup
	for range 5 {
		wg.Go(func() { _, _ = f.SignInWithCode(fromPhone(t), asha, wrong(code)) })
	}
	wg.Wait()
	f.requireRefused(t, asha, code)
	f.wait(codeResend)
	f.signInByEmail(t, asha)
}

func TestOneCodeSignsInOnce(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	code := f.code(t, asha)
	errs := make([]error, 6)
	var wg sync.WaitGroup
	for i := range errs {
		wg.Go(func() { _, errs[i] = f.SignInWithCode(fromPhone(t), asha, code) })
	}
	wg.Wait()
	worked := 0
	for _, err := range errs {
		if err == nil {
			worked++
		} else {
			require.ErrorIs(t, err, errInvalidCode)
		}
	}
	require.Equal(t, 1, worked)
	require.Equal(t, 1, f.count(t, "sessions"))
}

func requireLimited(t *testing.T, err error, wait time.Duration, limit int, window string) {
	t.Helper()
	e, ok := apperr.As(err)
	require.True(t, ok, "%v", err)
	require.Equal(t, "rate_limited", e.Code)
	require.Equal(t, wait, e.RetryAfter)
	require.Equal(t, map[string]any{"limit": limit, "window": window}, e.Details)
}

func TestResendWaits(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.code(t, asha)
	f.wait(10 * time.Second)
	for range 10 { // more than the hourly limit, which these do not use up
		requireLimited(t, f.SendCode(fromPhone(t), asha), 20*time.Second, 1, "30s")
	}
	f.code(t, "b@example.com")
	f.wait(20 * time.Second)
	f.signInByEmail(t, asha)
}

func TestTwoRequestsSendOneCode(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() { _ = f.SendCode(fromPhone(t), asha) })
	}
	wg.Wait()
	require.Len(t, f.inbox.sent, 1)
}

func TestHourlyLimits(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	for range 5 {
		f.code(t, asha)
		f.wait(codeResend)
	}
	requireLimited(t, f.SendCode(fromPhone(t), " Asha@example.com"), 57*time.Minute+30*time.Second, 5, "1h")

	f.limiter.Rules.LoginCodeIP.Limit = 0
	requireLimited(t, f.SendCode(fromPhone(t), "b@example.com"), 57*time.Minute+30*time.Second, 0, "1h")
	f.limiter.Rules.CodeVerifyIP.Limit = 0
	_, err := f.SignInWithCode(fromPhone(t), asha, "000000")
	requireLimited(t, err, 57*time.Minute+30*time.Second, 0, "1h")
}

func TestRefusedEmailCanBeAskedForAgain(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	old := f.code(t, asha)
	f.wait(codeResend)
	f.inbox.err = fmt.Errorf("%w by the test", mail.ErrRefused)
	for range 10 { // more than the hourly limit, and without waiting
		err := f.SendCode(fromPhone(t), asha)
		require.ErrorIs(t, err, errEmailNotSent)
		require.ErrorIs(t, err, mail.ErrRefused, "the cause is kept for the log")
	}
	require.Equal(t, 1, f.count(t, "login_codes"))
	f.requireRefused(t, asha, old) // asking for a new one cancelled it

	f.inbox.err = nil
	f.signInByEmail(t, asha)
}

// Only the reply was lost, or the time ran out: the email arrives after all.
func TestCodeWorksAfterALostReply(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.inbox.lost = context.DeadlineExceeded
	for range 7 { // more than the hourly limit
		require.ErrorIs(t, f.SendCode(fromPhone(t), asha), errEmailNotSent)
		requireLimited(t, f.SendCode(fromPhone(t), asha), codeResend, 1, "30s")
		f.wait(codeResend)
	}
	_, err := f.SignInWithCode(fromPhone(t), asha, f.inbox.lastCode(t))
	require.NoError(t, err)
}

func TestSendingAndSigningInAtOnce(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	for range 5 {
		code := f.code(t, asha)
		f.wait(codeResend)
		var sendErr, signInErr error
		var wg sync.WaitGroup
		wg.Go(func() { sendErr = f.SendCode(fromPhone(t), asha) })
		wg.Go(func() { _, signInErr = f.SignInWithCode(fromPhone(t), asha, code) })
		wg.Wait()
		require.NoError(t, sendErr)
		if signInErr != nil {
			require.ErrorIs(t, signInErr, errInvalidCode, "the new code came first")
		}
		f.wait(time.Hour)
	}
}

func TestReviewAccount(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.requireRefused(t, reviewer, reviewCode) // a code must be asked for first
	require.NoError(t, f.SendCode(fromPhone(t), "Review@Example.com"))
	require.Empty(t, f.inbox.sent)
	for range 5 {
		f.requireRefused(t, reviewer, "000000")
	}
	f.requireRefused(t, reviewer, reviewCode) // so guessing is as hard as for others

	f.wait(codeResend)
	require.NoError(t, f.SendCode(fromPhone(t), reviewer))
	_, err := f.SignInWithCode(fromPhone(t), reviewer, reviewCode)
	require.NoError(t, err)

	f.code(t, asha)
	if f.inbox.lastCode(t) != reviewCode {
		f.requireRefused(t, asha, reviewCode)
	}
}

func TestParseEmail(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		" Asha.K+sangh@Example.CO.IN\n":            "asha.k+sangh@example.co.in",
		"\u212Airan@example.com":                   "kiran@example.com", // the Kelvin sign
		"आशा@example.com":                          "",
		"asha@उदाहरण.com":                          "",
		"asha@localhost":                           "",
		"@example.com":                             "",
		"example.com":                              "",
		"asha@example.com\r\nBcc: all@example.com": "",
		"": "",
	} {
		got, err := parseEmail(in)
		require.Equal(t, want, got, "%q", in)
		if want == "" {
			require.ErrorIs(t, err, errInvalidEmail)
		}
	}
}

func TestNewCode(t *testing.T) {
	t.Parallel()
	seen := map[string]bool{}
	for range 100 {
		code, err := newCode()
		require.NoError(t, err)
		require.Regexp(t, `^[0-9]{6}$`, code)
		seen[code] = true
	}
	require.Greater(t, len(seen), 90)
}

func TestSuspendedAccount(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	user := f.signInByEmail(t, asha).User.ID
	f.exec(t, "UPDATE authn.users SET status = 'suspended' WHERE id = $1", user)
	f.wait(codeResend)
	code := f.code(t, asha)
	f.requireRefused(t, asha, wrong(code)) // only the owner learns it is suspended
	_, err := f.SignInWithCode(fromPhone(t), asha, code)
	require.ErrorIs(t, err, errSuspended)
	require.Equal(t, 1, f.count(t, "sessions"))
}

func TestDeletedAccountComesBack(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	user := f.signInByEmail(t, asha).User.ID
	f.exec(t, `UPDATE authn.users SET handle = 'asha', name = 'Asha', age_confirmed_at = $2, onboarded_at = $2,
		handle_changed_at = $2, status = 'deleted', deleted_at = $2 WHERE id = $1`, user, noon)
	f.wait(24 * time.Hour)
	back := f.signInByEmail(t, asha)
	require.True(t, back.Restored)
	require.Equal(t, user, back.User.ID)
	require.Equal(t, "active", back.User.Status)
	require.True(t, back.User.Onboarded)
	require.True(t, back.User.AgeConfirmed)
	require.Equal(t, "asha", *back.User.Handle)
	require.True(t, back.User.HandleChangeableAt.Equal(noon.Add(30*24*time.Hour)))
	f.requireSignedIn(t, back.Tokens)
	require.Contains(t, f.logs.String(), "account restored")

	f.wait(30 * 24 * time.Hour)
	again := f.signInByEmail(t, asha)
	require.False(t, again.Restored)
	require.Nil(t, again.User.HandleChangeableAt)
}

// An account made with Google, which arrives with B10, is found by its email.
func TestEmailLinksToAnExistingAccount(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	user, stranger := uuid.New(), uuid.New()
	for id, email := range map[uuid.UUID]*string{user: new("Asha@example.com"), stranger: nil} {
		f.exec(t, "INSERT INTO authn.users (id) VALUES ($1)", id)
		f.exec(t, `INSERT INTO authn.auth_identities (id, user_id, provider, provider_id, verified_email, created_at)
			VALUES ($1, $1, 'google', $2, $3, $4)`, id, id.String(), email, noon.Add(-time.Hour))
	}
	result := f.signInByEmail(t, asha)
	require.Equal(t, user, result.User.ID)
	require.Equal(t, []string{"google", "email"}, result.User.SignInMethods)
	require.Equal(t, asha, *result.User.Email)
	require.Equal(t, 2, f.count(t, "users"))
}

func TestFirstSignInsAtOnceMakeOneAccount(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	var wg sync.WaitGroup
	errs := make([]error, 6)
	for i := range errs {
		wg.Go(func() { _, errs[i] = f.SignInForDev(t.Context(), asha) })
	}
	wg.Wait()
	require.NoError(t, errors.Join(errs...))
	require.Equal(t, 1, f.count(t, "users"))
	require.Equal(t, 1, f.count(t, "auth_identities"))
	require.Equal(t, 6, f.count(t, "sessions"))
}

func TestCleanLoginCodes(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.code(t, asha)
	f.wait(7*24*time.Hour + 10*time.Minute)
	n, err := f.CleanLoginCodes(t.Context())
	require.NoError(t, err)
	require.Zero(t, n)
	f.wait(time.Second)
	n, err = f.CleanLoginCodes(t.Context())
	require.NoError(t, err)
	require.Equal(t, 1, n)
}

func TestCodeMessageHasTheCodeOnce(t *testing.T) {
	t.Parallel()
	m := codeMessage(asha, "012345")
	require.Equal(t, "012345 is your Sangh code", m.Subject)
	require.Equal(t, 1, strings.Count(m.Text, "012345"))
}
