package authn

import (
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

// signer makes and checks access tokens.
type signer struct {
	now    clock.Clock
	key    []byte
	accept jwt.VerificationKeySet
}

func newSigner(now clock.Clock, key, previous config.Key) signer {
	s := signer{now: now, key: key.Reveal()}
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

// newRefreshToken returns "<session id>.<secret>" and the hash to store. The
// secret is random and long, so a plain SHA-256 cannot be reversed.
func newRefreshToken(sessionID uuid.UUID) (token string, hash []byte) {
	secret := make([]byte, secretBytes)
	_, _ = rand.Read(secret) // never fails: Go stops the program instead
	return tokenEncoding.EncodeToString(sessionID[:]) + "." + tokenEncoding.EncodeToString(secret), hashSecret(secret)
}

func parseRefreshToken(token string) (sessionID uuid.UUID, hash []byte, ok bool) {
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
	secret, err := tokenEncoding.DecodeString(rest)
	if err != nil || len(secret) != secretBytes {
		return uuid.Nil, nil, false
	}
	return sessionID, hashSecret(secret), true
}

func hashSecret(secret []byte) []byte {
	sum := sha256.Sum256(secret)
	return sum[:]
}
