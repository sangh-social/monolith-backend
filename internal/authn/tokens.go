package authn

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"

	"github.com/sangh-social/monolith-backend/internal/platform/clock"
	"github.com/sangh-social/monolith-backend/internal/platform/config"
)

const (
	accessTTL   = 15 * time.Minute
	clockLeeway = 30 * time.Second

	tokenIssuer   = "sangh"
	tokenAudience = "sangh-api"

	secretBytes = 32
	// 22 characters for the session id, a dot and 43 for the secret.
	refreshTokenLen = 66
)

// signer makes and checks access tokens, and makes the next refresh token.
type signer struct {
	now        clock.Clock
	key        []byte
	accept     jwt.VerificationKeySet
	refreshKey []byte
}

func newSigner(now clock.Clock, key, previous config.Key) signer {
	s := signer{now: now, key: key.Reveal()}
	s.refreshKey = mac(s.key, []byte("refresh token")) // so no key has two uses
	for _, k := range []config.Key{key, previous} {
		if k.IsSet() { // an empty key would accept tokens that anyone can sign
			s.accept.Keys = append(s.accept.Keys, k.Reveal())
		}
	}
	return s
}

type accessClaims struct {
	SessionID string `json:"sid"`
	jwt.RegisteredClaims
}

func (s signer) sign(userID, sessionID uuid.UUID) (token string, expiresAt time.Time, err error) {
	now := s.now()
	expires := jwt.NewNumericDate(now.Add(accessTTL)) // whole seconds
	token, err = jwt.NewWithClaims(jwt.SigningMethodHS256, accessClaims{
		SessionID: sessionID.String(),
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer:    tokenIssuer,
			Audience:  jwt.ClaimStrings{tokenAudience},
			Subject:   userID.String(),
			IssuedAt:  jwt.NewNumericDate(now),
			ExpiresAt: expires,
		},
	}).SignedString(s.key)
	return token, expires.Time, err
}

func (s signer) check(token string) (userID, sessionID uuid.UUID, err error) {
	var claims accessClaims
	_, err = jwt.ParseWithClaims(token, &claims,
		func(*jwt.Token) (any, error) { return s.accept, nil },
		jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}),
		jwt.WithIssuer(tokenIssuer),
		jwt.WithAudience(tokenAudience),
		jwt.WithExpirationRequired(),
		jwt.WithLeeway(clockLeeway),
		jwt.WithTimeFunc(s.now),
	)
	if errors.Is(err, jwt.ErrTokenExpired) { // only once the signature is right
		return uuid.Nil, uuid.Nil, errTokenExpired
	}
	if err != nil {
		return uuid.Nil, uuid.Nil, errUnauthenticated
	}
	userID, userErr := uuid.Parse(claims.Subject)
	sessionID, sessionErr := uuid.Parse(claims.SessionID)
	if userErr != nil || sessionErr != nil {
		return uuid.Nil, uuid.Nil, errUnauthenticated
	}
	return userID, sessionID, nil
}

var tokenEncoding = base64.RawURLEncoding.Strict()

// newSecret returns the secret of a session's first refresh token.
func newSecret() []byte {
	secret := make([]byte, secretBytes)
	_, _ = rand.Read(secret) // never fails: Go stops the program instead
	return secret
}

// nextSecret returns the secret that replaces old. It is always the same one, so
// when the app repeats a refresh, both replies carry the same token and it does
// not matter which request the server handles last. Without the key, an old token
// says nothing about the next.
func (s signer) nextSecret(old []byte) []byte { return mac(s.refreshKey, old) }

func mac(key, message []byte) []byte {
	h := hmac.New(sha256.New, key)
	_, _ = h.Write(message) // never fails
	return h.Sum(nil)
}

// refreshToken returns "<session id>.<secret>".
func refreshToken(sessionID uuid.UUID, secret []byte) string {
	return tokenEncoding.EncodeToString(sessionID[:]) + "." + tokenEncoding.EncodeToString(secret)
}

func parseRefreshToken(token string) (sessionID uuid.UUID, secret []byte, ok bool) {
	// The decoder skips line breaks, so without this a token has many spellings.
	if len(token) != refreshTokenLen {
		return uuid.Nil, nil, false
	}
	id, rest, _ := strings.Cut(token, ".")
	idBytes, err := tokenEncoding.DecodeString(id)
	if err != nil {
		return uuid.Nil, nil, false
	}
	sessionID, err = uuid.FromBytes(idBytes)
	if err != nil {
		return uuid.Nil, nil, false
	}
	secret, err = tokenEncoding.DecodeString(rest)
	if err != nil || len(secret) != secretBytes {
		return uuid.Nil, nil, false
	}
	return sessionID, secret, true
}

// hashSecret returns what the database stores. The secret is long and cannot be
// guessed, so a plain SHA-256 cannot be reversed.
func hashSecret(secret []byte) []byte {
	sum := sha256.Sum256(secret)
	return sum[:]
}
