// Package authntest plays Google and Apple in tests: it signs ID tokens and answers
// the requests the server sends them. Nothing reaches the network.
package authntest

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"math/big"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/require"
)

// What the fakes expect, and the nonce in every token.
const (
	GoogleClientID = "1-sangh.apps.googleusercontent.com"
	AppleClientID  = "com.example.sangh"
	Nonce          = "0123456789abcdef0123456789abcdef"
)

// Making an RSA key is slow, so the tests share them.
var (
	goodKey  = sync.OnceValues(func() (*rsa.PrivateKey, error) { return rsa.GenerateKey(rand.Reader, 2048) })
	otherKey = sync.OnceValues(func() (*rsa.PrivateKey, error) { return rsa.GenerateKey(rand.Reader, 2048) })
)

// Providers is both providers. Use it as the server's http.RoundTripper.
type Providers struct {
	key, other *rsa.PrivateKey

	mu         sync.Mutex
	keyID      string
	keyFetches int
	broken     map[string]Answer
	exchanges  []url.Values
	revokes    []url.Values
	before     map[string]func()
}

// Answer replaces what a provider normally answers.
type Answer struct {
	Status int // 0 means the provider cannot be reached
	Body   string
	Hang   bool // never answers
}

// New returns working providers.
func New(t *testing.T) *Providers {
	t.Helper()
	key, err := goodKey()
	require.NoError(t, err)
	other, err := otherKey()
	require.NoError(t, err)
	return &Providers{key: key, other: other, keyID: "key-1", broken: map[string]Answer{}, before: map[string]func(){}}
}

// Break makes requests to a path, such as /auth/token, get answer.
func (p *Providers) Break(path string, answer Answer) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.broken[path] = answer
}

// Repair undoes Break.
func (p *Providers) Repair(path string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.broken, path)
}

// RotateKey gives the signing key a new id, as if it were a new key.
func (p *Providers) RotateKey(id string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.keyID = id
}

// KeyFetches returns how often the public keys were asked for.
func (p *Providers) KeyFetches() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.keyFetches
}

// Exchanges returns the forms sent to Apple's token endpoint.
func (p *Providers) Exchanges() []url.Values {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.exchanges
}

// Revokes returns the forms sent to Apple's revoke endpoint.
func (p *Providers) Revokes() []url.Values {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.revokes
}

// Before runs f once, while the next request to path waits for its answer.
func (p *Providers) Before(path string, f func()) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.before[path] = f
}

// GoogleToken returns an ID token of a Google user. changes are put over its usual
// claims; nil removes one.
func (p *Providers) GoogleToken(t *testing.T, now time.Time, changes jwt.MapClaims) string {
	t.Helper()
	return p.Sign(t, jwt.SigningMethodRS256, claims(jwt.MapClaims{
		"iss": "https://accounts.google.com", "aud": GoogleClientID, "sub": "google-asha",
		"email": "asha@example.com", "email_verified": true,
		"name": "Asha Rao", "picture": "https://lh3.googleusercontent.com/a/asha=s96-c",
	}, now, changes))
}

// AppleToken returns an identity token of an Apple user.
func (p *Providers) AppleToken(t *testing.T, now time.Time, changes jwt.MapClaims) string {
	t.Helper()
	return p.Sign(t, jwt.SigningMethodRS256, claims(jwt.MapClaims{
		"iss": "https://appleid.apple.com", "aud": AppleClientID, "sub": "apple-asha",
		"email": "asha@example.com", "email_verified": "true",
	}, now, changes))
}

func claims(usual jwt.MapClaims, now time.Time, changes jwt.MapClaims) jwt.MapClaims {
	hash := sha256.Sum256([]byte(Nonce))
	usual["nonce"] = hex.EncodeToString(hash[:])
	usual["iat"], usual["exp"] = now.Unix(), now.Add(time.Hour).Unix()
	maps.Copy(usual, changes)
	maps.DeleteFunc(usual, func(_ string, v any) bool { return v == nil })
	return usual
}

// Sign signs claims with the providers' key. With HS256 the secret is their public
// key, a classic attack.
func (p *Providers) Sign(t *testing.T, method jwt.SigningMethod, c jwt.MapClaims) string {
	t.Helper()
	token := jwt.NewWithClaims(method, c)
	p.mu.Lock()
	token.Header["kid"] = p.keyID
	p.mu.Unlock()
	var key any = p.key
	switch method {
	case jwt.SigningMethodHS256:
		key = p.key.N.Bytes()
	case jwt.SigningMethodNone:
		key = jwt.UnsafeAllowNoneSignatureType
	}
	signed, err := token.SignedString(key)
	require.NoError(t, err)
	return signed
}

// Forge returns token with the same content, signed by someone else.
func (p *Providers) Forge(t *testing.T, token string) string {
	t.Helper()
	content := token[:strings.LastIndexByte(token, '.')]
	signature, err := jwt.SigningMethodRS256.Sign(content, p.other)
	require.NoError(t, err)
	return content + "." + base64.RawURLEncoding.EncodeToString(signature)
}

// RoundTrip answers as Google or Apple. Apple accepts any code; its text becomes the
// Apple user's id, so the code "apple-asha" belongs to that user.
func (p *Providers) RoundTrip(r *http.Request) (*http.Response, error) {
	p.mu.Lock()
	hang := p.broken[r.URL.Path].Hang
	before := p.before[r.URL.Path]
	delete(p.before, r.URL.Path)
	p.mu.Unlock()
	if before != nil {
		before()
	}
	if hang {
		<-r.Context().Done()
		return nil, r.Context().Err()
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	answer, broken := p.broken[r.URL.Path]
	if broken && answer.Status == 0 {
		return nil, errors.New("connection refused")
	}
	if !broken {
		answer.Status = http.StatusOK
	}
	switch r.Method + " " + r.URL.String() {
	case "GET https://www.googleapis.com/oauth2/v3/certs", "GET https://appleid.apple.com/auth/keys":
		p.keyFetches++
		if !broken {
			answer.Body = p.publicKeys()
		}
	case "POST https://appleid.apple.com/auth/token":
		if err := r.ParseForm(); err != nil {
			return nil, err
		}
		p.exchanges = append(p.exchanges, r.PostForm)
		if !broken {
			body, err := p.appleAnswer(r.PostForm.Get("code"), "refresh-"+r.PostForm.Get("code"))
			if err != nil {
				return nil, err
			}
			answer.Body = body
		}
	case "POST https://appleid.apple.com/auth/revoke": // the answer has no body
		if err := r.ParseForm(); err != nil {
			return nil, err
		}
		p.revokes = append(p.revokes, r.PostForm)
	default:
		return nil, errors.New("unexpected request to " + r.URL.String())
	}
	return &http.Response{
		StatusCode: answer.Status, Status: http.StatusText(answer.Status), Request: r,
		Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(answer.Body)),
	}, nil
}

func (p *Providers) publicKeys() string {
	encode := base64.RawURLEncoding.EncodeToString
	return `{"keys":[{"kty":"RSA","use":"sig","alg":"RS256","kid":"` + p.keyID +
		`","n":"` + encode(p.key.N.Bytes()) + `","e":"` + encode(big.NewInt(int64(p.key.E)).Bytes()) + `"}]}`
}

// AppleAnswer returns what Apple answers to code, but with this refresh token.
func (p *Providers) AppleAnswer(t *testing.T, code, refreshToken string) string {
	t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	body, err := p.appleAnswer(code, refreshToken)
	require.NoError(t, err)
	return body
}

func (p *Providers) appleAnswer(code, refreshToken string) (string, error) {
	token := jwt.NewWithClaims(jwt.SigningMethodRS256, jwt.MapClaims{
		"iss": "https://appleid.apple.com", "aud": AppleClientID, "sub": code,
		"exp": time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC).Unix(),
	})
	token.Header["kid"] = p.keyID
	signed, err := token.SignedString(p.key)
	if err != nil {
		return "", err
	}
	body, err := json.Marshal(map[string]any{
		"access_token": "access", "token_type": "Bearer", "expires_in": 3600,
		"refresh_token": refreshToken, "id_token": signed,
	})
	return string(body), err
}
