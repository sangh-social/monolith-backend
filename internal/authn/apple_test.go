package authn

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/require"

	"github.com/sangh-social/monolith-backend/internal/authn/authntest"
	"github.com/sangh-social/monolith-backend/internal/platform/config"
)

func appleSettings(t *testing.T) AppleSettings {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	return AppleSettings{
		ClientID: authntest.AppleClientID, TeamID: "TEAM123456", KeyID: "KEY1234567",
		PrivateKey: config.NewSigningKey(key), TokenKey: newKey, PreviousTokenKey: oldKey,
	}
}

func (f *fixture) apple(t *testing.T, changes jwt.MapClaims, code string) (SignIn, error) {
	t.Helper()
	return f.SignInWithApple(fromPhone(t), AppleProof{
		IdentityToken: f.web.AppleToken(t, f.time, changes), Code: code, Nonce: authntest.Nonce, FullName: " Asha Rao ",
	})
}

func (f *fixture) signInByApple(t *testing.T, changes jwt.MapClaims) SignIn {
	t.Helper()
	result, err := f.apple(t, changes, "apple-asha")
	require.NoError(t, err)
	return result
}

// savedToken returns the stored refresh token, decrypted.
func (f *fixture) savedToken(t *testing.T) string {
	t.Helper()
	var sealed []byte
	require.NoError(t, f.db.QueryRow(t.Context(),
		"SELECT apple_refresh_token_enc FROM authn.auth_identities WHERE provider_id = 'apple-asha'").Scan(&sealed))
	require.NotContains(t, string(sealed), "refresh-")
	token, err := f.Service.apple.tokens.open(sealed, "apple-asha")
	require.NoError(t, err)
	return token
}

func TestAppleSignIn(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	first := f.signInByApple(t, nil)
	f.requireSignedIn(t, first.Tokens)
	require.Equal(t, "Asha Rao", *first.User.Name)
	require.Nil(t, first.User.PhotoURL)
	require.Equal(t, asha, *first.User.Email)
	require.Equal(t, []string{"apple"}, first.User.SignInMethods)
	require.Equal(t, "refresh-apple-asha", f.savedToken(t))

	// Later sign-ins replace the token.
	f.exec(t, "UPDATE authn.auth_identities SET apple_refresh_token_enc = NULL")
	again := f.signInByApple(t, jwt.MapClaims{"email": nil})
	require.Equal(t, first.User, again.User)
	require.Equal(t, "refresh-apple-asha", f.savedToken(t))
}

func TestAppleClientSecret(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.signInByApple(t, nil)
	require.Len(t, f.web.Exchanges(), 1)
	form := f.web.Exchanges()[0]
	require.Equal(t, authntest.AppleClientID, form.Get("client_id"))
	require.Equal(t, "authorization_code", form.Get("grant_type"))
	require.Equal(t, "apple-asha", form.Get("code"))

	var claims jwt.RegisteredClaims
	token, err := jwt.ParseWithClaims(form.Get("client_secret"), &claims,
		func(*jwt.Token) (any, error) { return &f.Service.apple.settings.PrivateKey.Reveal().PublicKey, nil },
		jwt.WithValidMethods([]string{"ES256"}), jwt.WithAudience("https://appleid.apple.com"),
		jwt.WithIssuer("TEAM123456"), jwt.WithSubject(authntest.AppleClientID), jwt.WithTimeFunc(f.now))
	require.NoError(t, err)
	require.Equal(t, "KEY1234567", token.Header["kid"])
	require.Equal(t, 5*time.Minute, claims.ExpiresAt.Sub(claims.IssuedAt.Time))
}

func TestHiddenEmailMakesItsOwnAccount(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	owner := f.signInByEmail(t, asha).User.ID
	hidden := f.signInByApple(t, jwt.MapClaims{"email": "x7@privaterelay.appleid.com", "is_private_email": "true"})
	require.NotEqual(t, owner, hidden.User.ID)
	require.Equal(t, "x7@privaterelay.appleid.com", *hidden.User.Email)
}

func TestAppleTokenRefused(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	for name, changes := range map[string]jwt.MapClaims{
		"another app":    {"aud": "com.example.other"},
		"Google's":       {"iss": "https://accounts.google.com", "aud": authntest.GoogleClientID},
		"expired":        {"exp": noon.Add(-time.Second).Unix()},
		"another nonce":  {"nonce": "x"},
		"unhashed nonce": {"nonce": authntest.Nonce},
	} {
		_, err := f.apple(t, changes, "apple-asha")
		require.ErrorIs(t, err, errUnauthenticated, name)
	}
	_, err := f.SignInWithApple(fromPhone(t), AppleProof{
		IdentityToken: f.web.Forge(t, f.web.AppleToken(t, f.time, nil)), Code: "apple-asha", Nonce: authntest.Nonce,
	})
	require.ErrorIs(t, err, errUnauthenticated)
	require.Empty(t, f.web.Exchanges(), "the code is not used up")
	require.Zero(t, f.count(t, "users"))
}

func TestAppleCodeExchangeFails(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		answer authntest.Answer
		want   error
	}{
		"used or expired code": {authntest.Answer{Status: http.StatusBadRequest, Body: `{"error":"invalid_grant"}`}, errInvalidCode},
		"our key is wrong":     {authntest.Answer{Status: http.StatusBadRequest, Body: `{"error":"invalid_client"}`}, errProviderUnavailable},
		"unreachable":          {authntest.Answer{}, errProviderUnavailable},
		"failing":              {authntest.Answer{Status: http.StatusBadGateway, Body: "<html>"}, errProviderUnavailable},
		"nonsense":             {authntest.Answer{Status: http.StatusOK, Body: "<html>"}, errProviderUnavailable},
		"no refresh token":     {authntest.Answer{Status: http.StatusOK, Body: authntest.New(t).AppleAnswer(t, "apple-asha", "")}, errProviderUnavailable},
		"too long":             {authntest.Answer{Status: http.StatusOK, Body: strings.Repeat(" ", maxProviderAnswer) + authntest.New(t).AppleAnswer(t, "apple-asha", "r")}, errProviderUnavailable},
		"no id token":          {authntest.Answer{Status: http.StatusOK, Body: `{"refresh_token":"r"}`}, errProviderUnavailable},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			f.web.Break("/auth/token", tc.answer)
			_, err := f.apple(t, nil, "apple-asha")
			require.ErrorIs(t, err, tc.want)
			require.Zero(t, f.count(t, "users"))

			f.web.Repair("/auth/token")
			f.signInByApple(t, nil)
		})
	}
}

func TestAppleCodeOfSomeoneElse(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	_, err := f.apple(t, nil, "apple-ravi")
	require.ErrorIs(t, err, errInvalidCode)
	require.Zero(t, f.count(t, "users"))
	require.Contains(t, f.logs.String(), "the code belongs to another Apple user")
	require.NotContains(t, f.logs.String(), "apple-ravi")
}

// Every step stops when the request runs out of time, also if each is within its own.
func TestSlowProviderIsAnOutage(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"/auth/keys", "/auth/token"} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			f.web.Break(path, authntest.Answer{Hang: true})
			ctx, cancel := context.WithTimeout(fromPhone(t), time.Second)
			defer cancel()
			_, err := f.SignInWithApple(ctx, AppleProof{
				IdentityToken: f.web.AppleToken(t, f.time, nil), Code: "apple-asha", Nonce: authntest.Nonce,
			})
			require.ErrorIs(t, err, errProviderUnavailable)
			require.ErrorIs(t, ctx.Err(), context.DeadlineExceeded)
		})
	}
}

func TestSealer(t *testing.T) {
	t.Parallel()
	before := newSealer(oldKey, config.Key{})
	sealed, err := before.seal("refresh", "apple-asha")
	require.NoError(t, err)
	again, err := before.seal("refresh", "apple-asha")
	require.NoError(t, err)
	require.NotEqual(t, sealed, again, "the nonce is random")

	token, err := before.open(sealed, "apple-asha")
	require.NoError(t, err)
	require.Equal(t, "refresh", token)

	during := newSealer(newKey, oldKey)
	token, err = during.open(sealed, "apple-asha")
	require.NoError(t, err)
	require.Equal(t, "refresh", token)
	fresh, err := during.seal("refresh", "apple-asha")
	require.NoError(t, err)

	after := newSealer(newKey, config.Key{})
	_, err = after.open(fresh, "apple-asha")
	require.NoError(t, err, "the new key encrypts")
	_, err = after.open(sealed, "apple-asha")
	require.ErrorContains(t, err, "its key is not in the settings")

	_, err = before.open(sealed, "apple-ravi")
	require.Error(t, err, "it belongs to one user")
	sealed[len(sealed)-1] ^= 1
	_, err = before.open(sealed, "apple-asha")
	require.Error(t, err, "it was changed")
	for _, short := range [][]byte{nil, sealed[:2], sealed[:sealKeyIDLen], sealed[:10]} {
		_, err = before.open(short, "apple-asha")
		require.Error(t, err)
	}
	_, err = newSealer(config.Key{}, config.Key{}).seal("refresh", "apple-asha")
	require.Error(t, err)
}
