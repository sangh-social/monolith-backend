package authn

import (
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/require"

	"github.com/sangh-social/monolith-backend/internal/authn/authntest"
)

const ashaPhoto = "https://lh3.googleusercontent.com/a/asha=s96-c"

func (f *fixture) google(t *testing.T, changes jwt.MapClaims) (SignIn, error) {
	t.Helper()
	return f.SignInWithGoogle(fromPhone(t), f.web.GoogleToken(t, f.time, changes), authntest.Nonce)
}

func (f *fixture) signInByGoogle(t *testing.T, changes jwt.MapClaims) SignIn {
	t.Helper()
	result, err := f.google(t, changes)
	require.NoError(t, err)
	return result
}

func TestGoogleSignIn(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	first := f.signInByGoogle(t, nil)
	f.requireSignedIn(t, first.Tokens)
	require.Equal(t, Me{
		ID: first.User.ID, Name: new("Asha Rao"), PhotoURL: new(ashaPhoto), Email: new(asha), Status: "active",
		SignInMethods: []string{"google"}, CreatedAt: first.User.CreatedAt,
	}, first.User)
	require.Contains(t, f.logs.String(), "account created")
	require.NotContains(t, f.logs.String(), asha)

	// The id decides who it is, not the email, and the profile stays the user's own.
	again := f.signInByGoogle(t, jwt.MapClaims{"email": "new@example.com", "name": "Other", "picture": nil})
	require.Equal(t, first.User, again.User)
	require.Equal(t, 1, f.count(t, "users"))
	require.Equal(t, 1, f.web.KeyFetches(), "the keys are kept")
}

func TestGoogleTokenRefused(t *testing.T) {
	t.Parallel()
	for name, changes := range map[string]jwt.MapClaims{
		"another app":      {"aud": "3-other.apps.googleusercontent.com"},
		"no audience":      {"aud": nil},
		"another issuer":   {"iss": "https://accounts.example.com"},
		"Apple's issuer":   {"iss": "https://appleid.apple.com"},
		"expired":          {"exp": noon.Add(-time.Second).Unix()},
		"no expiry":        {"exp": nil},
		"no nonce":         {"nonce": nil},
		"unhashed nonce":   {"nonce": authntest.Nonce},
		"someone's nonce":  {"nonce": strings.Repeat("a", 64)},
		"nobody":           {"sub": nil},
		"not a valid user": {"sub": 7},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			_, err := f.google(t, changes)
			require.ErrorIs(t, err, errUnauthenticated)
			require.Zero(t, f.count(t, "users"))
			require.Contains(t, f.logs.String(), "sign-in refused")
		})
	}
}

func TestBadSignatureRefused(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	good := f.web.GoogleToken(t, f.time, nil)
	claims := jwt.MapClaims{}
	_, _, err := jwt.NewParser().ParseUnverified(good, claims)
	require.NoError(t, err)
	for name, token := range map[string]string{
		"another key":           f.web.Forge(t, good),
		"no signature":          f.web.Sign(t, jwt.SigningMethodNone, claims),
		"public key as secret":  f.web.Sign(t, jwt.SigningMethodHS256, claims),
		"an algorithm not used": f.web.Sign(t, jwt.SigningMethodRS512, claims),
		"not a token":           "x",
		"empty":                 "",
	} {
		_, err := f.SignInWithGoogle(fromPhone(t), token, authntest.Nonce)
		require.ErrorIs(t, err, errUnauthenticated, name)
	}
	require.Zero(t, f.count(t, "users"))
}

func TestGoogleAcceptsEachOfOurApps(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.signInByGoogle(t, jwt.MapClaims{"aud": "2-web.apps.googleusercontent.com"})
	f.signInByGoogle(t, jwt.MapClaims{"iss": "accounts.google.com"}) // Google uses both
}

func TestProviderChangesItsKey(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.signInByGoogle(t, nil)
	f.web.RotateKey("key-2")
	f.signInByGoogle(t, nil)
	require.Equal(t, 2, f.web.KeyFetches())
}

func TestProviderKeysUnavailable(t *testing.T) {
	t.Parallel()
	for name, answer := range map[string]authntest.Answer{
		"unreachable": {},
		"failing":     {Status: http.StatusInternalServerError},
		"nonsense":    {Status: http.StatusOK, Body: "<html>"},
		"long error":  {Status: http.StatusInternalServerError, Body: strings.Repeat("x", 1<<20)},
		"too long":    {Status: http.StatusOK, Body: strings.Repeat(" ", maxProviderAnswer) + `{"keys":[]}`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			for _, path := range []string{"/oauth2/v3/certs", "/auth/keys"} {
				f.web.Break(path, answer)
			}
			_, err := f.google(t, nil)
			require.ErrorIs(t, err, errProviderUnavailable)
			require.Less(t, len(err.Error()), 500, "it is logged")
			_, err = f.apple(t, nil, "apple-asha")
			require.ErrorIs(t, err, errProviderUnavailable)

			f.web.Repair("/oauth2/v3/certs")
			f.signInByGoogle(t, nil)
		})
	}
}

func TestProviderNotSetUp(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.Service = New(Deps{DB: f.db, Now: f.now, Log: f.log, Limiter: f.limiter, Key: newKey, Web: f.web})
	_, err := f.google(t, nil)
	require.ErrorIs(t, err, errProviderUnavailable)
	_, err = f.apple(t, nil, "apple-asha")
	require.ErrorIs(t, err, errProviderUnavailable)
	require.Zero(t, f.web.KeyFetches())
}

func TestProviderSignInLimit(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.limiter.Rules.ProviderSignInIP.Limit = 2
	_, err := f.google(t, jwt.MapClaims{"aud": "x"})
	require.ErrorIs(t, err, errUnauthenticated)
	_, err = f.apple(t, jwt.MapClaims{"aud": "x"}, "apple-asha")
	require.ErrorIs(t, err, errUnauthenticated)
	_, err = f.google(t, nil) // refused tokens count, and both providers share the limit
	requireLimited(t, err, time.Hour, 2, "1h")
}

// There is one account per verified email, whichever way comes first (AUTH-09).
func TestWaysToSignInShareAnAccount(t *testing.T) {
	t.Parallel()
	ways := map[string]func(*testing.T, *fixture) SignIn{
		"email": func(t *testing.T, f *fixture) SignIn { return f.signInByEmail(t, asha) },
		"google": func(t *testing.T, f *fixture) SignIn {
			return f.signInByGoogle(t, jwt.MapClaims{"email": "Asha@Example.com"})
		},
		"apple": func(t *testing.T, f *fixture) SignIn { return f.signInByApple(t, nil) },
	}
	for first, signInFirst := range ways {
		t.Run(first+" first", func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			user := signInFirst(t, f).User
			for next, signInNext := range ways {
				if next == first {
					continue
				}
				linked := signInNext(t, f).User
				require.Equal(t, user.ID, linked.ID, next)
				require.Contains(t, linked.SignInMethods, next)
				require.Equal(t, asha, *linked.Email)
				require.Equal(t, user.Name, linked.Name, "linking changes nothing in the profile")
				require.Equal(t, user.PhotoURL, linked.PhotoURL)
			}
			require.Equal(t, 1, f.count(t, "users"))
			require.Equal(t, 3, f.count(t, "auth_identities"))
		})
	}
}

func TestUnverifiedEmailNeverLinks(t *testing.T) {
	t.Parallel()
	for name, verified := range map[string]any{"false": false, "text": "false", "missing": nil, "odd": 1} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			owner := f.signInByEmail(t, asha).User.ID
			other := f.signInByGoogle(t, jwt.MapClaims{"email_verified": verified}).User
			require.NotEqual(t, owner, other.ID)
			require.Nil(t, other.Email)

			f.wait(time.Hour)
			require.Equal(t, owner, f.signInByEmail(t, asha).User.ID)
		})
	}
}

// The Kelvin sign looks like K and becomes one when the address is cleaned.
func TestLookalikeEmailNeverLinks(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	owner := f.signInByEmail(t, "mike@example.com").User.ID
	other := f.signInByGoogle(t, jwt.MapClaims{"email": "mi\u212Ae@example.com"}).User
	require.NotEqual(t, owner, other.ID)
	require.Nil(t, other.Email)
}

func TestProviderAndSuspendedAccount(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	user := f.signInByEmail(t, asha).User.ID
	f.exec(t, "UPDATE authn.users SET status = 'suspended' WHERE id = $1", user)
	_, err := f.google(t, nil)
	require.ErrorIs(t, err, errSuspended)
	_, err = f.apple(t, nil, "apple-asha")
	require.ErrorIs(t, err, errSuspended)
	require.Equal(t, 1, f.count(t, "sessions"))
	require.Equal(t, 1, f.count(t, "auth_identities"))
}

func TestProviderBringsDeletedAccountBack(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	user := f.signInByGoogle(t, nil).User.ID
	f.exec(t, "UPDATE authn.users SET name = NULL, status = 'deleted', deleted_at = $2 WHERE id = $1", user, noon)
	back := f.signInByGoogle(t, nil)
	require.True(t, back.Restored)
	require.Equal(t, user, back.User.ID)
	require.Nil(t, back.User.Name, "only a new account takes the name")
	require.Contains(t, f.logs.String(), "account restored")
}

// With no verified email there is none to lock.
func TestFirstProviderSignInsAtOnceMakeOneAccount(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	token := f.web.GoogleToken(t, f.time, jwt.MapClaims{"email": nil})
	var wg sync.WaitGroup
	errs := make([]error, 6)
	for i := range errs {
		wg.Go(func() { _, errs[i] = f.SignInWithGoogle(fromPhone(t), token, authntest.Nonce) })
	}
	wg.Wait()
	require.NoError(t, errors.Join(errs...))
	require.Equal(t, 1, f.count(t, "users"))
}

func TestCleanName(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]*string{
		"  Asha Rao\n":                   new("Asha Rao"),
		"Jose\u0301":                     new("José"),
		"A\x00sha":                       new("Asha"),
		"":                               nil,
		" \t":                            nil,
		"\u200b":                         nil,
		"\u202eAsha\nRao":                new("Asha Rao"),
		strings.Repeat("आ", 61):          new(strings.Repeat("आ", 60)),
		strings.Repeat("a", 59) + " Rao": new(strings.Repeat("a", 59)),
	} {
		require.Equal(t, want, cleanName(in), "%q", in)
	}
}

func TestGooglePhoto(t *testing.T) {
	t.Parallel()
	require.Equal(t, new(ashaPhoto), googlePhoto(ashaPhoto))
	for _, link := range []string{
		"", "http://lh3.googleusercontent.com/a", "https://example.com/a", "https://lh3.googleusercontent.com.example.com/a",
		"https://evilgoogleusercontent.com/a", "https://lh3.googleusercontent.com@example.com/a",
		"https://user@lh3.googleusercontent.com/a", "https://lh3.googleusercontent.com:8443/a", "https://%zz",
	} {
		require.Nil(t, googlePhoto(link), link)
	}
}
