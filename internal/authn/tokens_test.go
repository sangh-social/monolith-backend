package authn

import (
	"bytes"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/sangh-social/monolith-backend/internal/platform/config"
)

var (
	newKey = config.NewKey(bytes.Repeat([]byte("n"), 32))
	oldKey = config.NewKey(bytes.Repeat([]byte("o"), 32))
	noon   = time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
)

func at(t time.Time) func() time.Time { return func() time.Time { return t } }

func TestAccessTokenKeys(t *testing.T) {
	t.Parallel()
	user, session := uuid.New(), uuid.New()
	fromOld, _, err := newSigner(at(noon), oldKey, config.Key{}).sign(user, session)
	require.NoError(t, err)
	fromNew, _, err := newSigner(at(noon), newKey, oldKey).sign(user, session)
	require.NoError(t, err)

	rotating := newSigner(at(noon), newKey, oldKey)
	for _, token := range []string{fromOld, fromNew} {
		gotUser, gotSession, err := rotating.check(token)
		require.NoError(t, err)
		require.Equal(t, user, gotUser)
		require.Equal(t, session, gotSession)
	}

	_, _, err = newSigner(at(noon), oldKey, config.Key{}).check(fromNew)
	require.ErrorIs(t, err, errUnauthenticated, "it is signed with the new key")
	_, _, err = newSigner(at(noon), newKey, config.Key{}).check(fromOld)
	require.ErrorIs(t, err, errUnauthenticated, "the old key is gone")
}

func TestAccessTokenExpiry(t *testing.T) {
	t.Parallel()
	token, expires, err := newSigner(at(noon.Add(900*time.Millisecond)), newKey, config.Key{}).sign(uuid.New(), uuid.New())
	require.NoError(t, err)
	require.True(t, noon.Add(15*time.Minute).Equal(expires), "the time in the token, without the fraction")

	_, _, err = newSigner(at(expires.Add(29*time.Second)), newKey, config.Key{}).check(token)
	require.NoError(t, err, "clocks may differ a little")
	_, _, err = newSigner(at(expires.Add(31*time.Second)), newKey, config.Key{}).check(token)
	require.ErrorIs(t, err, errTokenExpired)
	_, _, err = newSigner(at(expires.Add(31*time.Second)), oldKey, config.Key{}).check(token)
	require.ErrorIs(t, err, errUnauthenticated, "expired, but not ours either")
}

func TestAccessTokenRefused(t *testing.T) {
	t.Parallel()
	claims := func(change func(*accessClaims)) accessClaims {
		c := accessClaims{uuid.NewString(), jwt.RegisteredClaims{
			Issuer: tokenIssuer, Audience: jwt.ClaimStrings{tokenAudience}, Subject: uuid.NewString(),
			ExpiresAt: jwt.NewNumericDate(noon.Add(time.Minute)),
		}}
		change(&c)
		return c
	}
	sign := func(method jwt.SigningMethod, key any, c accessClaims) string {
		token, err := jwt.NewWithClaims(method, c).SignedString(key)
		require.NoError(t, err)
		return token
	}
	same := func(*accessClaims) {}
	key := newKey.Reveal()
	s := newSigner(at(noon), newKey, config.Key{}) // as when no previous key is set

	_, _, err := s.check(sign(jwt.SigningMethodHS256, key, claims(same)))
	require.NoError(t, err, "the cases below differ from this in one thing")

	for name, token := range map[string]string{
		"nothing":           "",
		"not a token":       "a.b.c",
		"no signature":      sign(jwt.SigningMethodNone, jwt.UnsafeAllowNoneSignatureType, claims(same)),
		"another algorithm": sign(jwt.SigningMethodHS512, key, claims(same)),
		"an empty key":      sign(jwt.SigningMethodHS256, []byte{}, claims(same)),
		"another issuer":    sign(jwt.SigningMethodHS256, key, claims(func(c *accessClaims) { c.Issuer = "x" })),
		"another audience":  sign(jwt.SigningMethodHS256, key, claims(func(c *accessClaims) { c.Audience = jwt.ClaimStrings{"x"} })),
		"no expiry":         sign(jwt.SigningMethodHS256, key, claims(func(c *accessClaims) { c.ExpiresAt = nil })),
		"no user":           sign(jwt.SigningMethodHS256, key, claims(func(c *accessClaims) { c.Subject = "" })),
		"no session":        sign(jwt.SigningMethodHS256, key, claims(func(c *accessClaims) { c.SessionID = "" })),
	} {
		_, _, err := s.check(token)
		require.ErrorIs(t, err, errUnauthenticated, name)
	}
}

func FuzzParseRefreshToken(f *testing.F) {
	id := uuid.New()
	token := refreshToken(id, newSecret())
	for _, seed := range []string{token, "", ".", token + "x", token + ".", token[:len(token)-1], id.String() + ".x", token[:5] + "\n" + token[5:]} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if id, secret, ok := parseRefreshToken(s); ok {
			require.Equal(t, s, refreshToken(id, secret), "each token has one spelling")
		}
	})
}

func TestRefreshToken(t *testing.T) {
	t.Parallel()
	id := uuid.New()
	secret := newSecret()
	require.NotEqual(t, secret, newSecret())
	gotID, gotSecret, ok := parseRefreshToken(refreshToken(id, secret))
	require.True(t, ok)
	require.Equal(t, id, gotID)
	require.Equal(t, secret, gotSecret)

	s := newSigner(at(noon), newKey, oldKey)
	next := s.nextSecret(secret)
	require.Len(t, next, secretBytes)
	require.Equal(t, next, s.nextSecret(secret))
	require.NotEqual(t, next, s.nextSecret(next))
	require.NotEqual(t, next, newSigner(at(noon), oldKey, config.Key{}).nextSecret(secret), "it depends on the key")
}
