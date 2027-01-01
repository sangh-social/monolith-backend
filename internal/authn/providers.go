package authn

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/text/unicode/norm"

	"github.com/sangh-social/monolith-backend/internal/platform/clock"
)

const (
	googleIssuer  = "https://accounts.google.com"
	googleKeysURL = "https://www.googleapis.com/oauth2/v3/certs"

	// providerTimeout is for each request. Apple sign-in makes at most two, which
	// leaves time to answer within the API's 8 s.
	providerTimeout = 3 * time.Second

	maxName = 60
)

// provider checks the ID tokens of Google or Apple: who signed in, signed by the
// provider. It keeps the provider's public keys and fetches them again when a token
// names a new one.
type provider struct {
	name      string
	audiences []string // our apps; empty when sign-in is not set up
	verifier  *oidc.IDTokenVerifier
}

// The context below only carries the client; the library ignores its deadline.
//
//nolint:contextcheck // so there is none to pass on
func newProvider(name, issuer, keysURL string, audiences []string, now clock.Clock, web *http.Client) provider {
	keys := oidc.NewRemoteKeySet(oidc.ClientContext(context.Background(), web), keysURL)
	return provider{name: name, audiences: audiences, verifier: oidc.NewVerifier(issuer, keys, &oidc.Config{
		SupportedSigningAlgs: []string{oidc.RS256}, // the only one both use
		SkipClientIDCheck:    true,                 // it knows one audience; verify checks ours
		Now:                  now,
	})}
}

// person is what an ID token says about who signed in.
type person struct {
	ID            string   `json:"sub"`
	Email         string   `json:"email"`
	EmailVerified flexBool `json:"email_verified"`
	Name          string   `json:"name"`    // only from Google
	Picture       string   `json:"picture"` // only from Google
}

// verifiedEmail is empty unless the provider has verified the address.
func (p person) verifiedEmail() string {
	if !p.EmailVerified {
		return ""
	}
	return cleanEmail(p.Email)
}

// flexBool also reads "true", because Apple may send it as text. Anything else is
// false.
type flexBool bool

// UnmarshalJSON implements json.Unmarshaler.
func (b *flexBool) UnmarshalJSON(raw []byte) error {
	*b = string(raw) == `true` || string(raw) == `"true"`
	return nil
}

// verify checks a token's signature, issuer, expiry and audience. It returns the
// nonce for the caller to check.
func (p provider) verify(ctx context.Context, token string) (who person, nonce string, err error) {
	t, err := p.verifier.Verify(ctx, token)
	if err != nil {
		// The library drops the error's type, so only its text tells an outage from a
		// bad token. A test fails if an update changes the text.
		if strings.HasPrefix(err.Error(), "failed to verify signature: fetching keys") {
			return person{}, "", errProviderUnavailable.WithCause(err)
		}
		return person{}, "", errUnauthenticated.WithCause(err)
	}
	if !slices.ContainsFunc(t.Audience, func(a string) bool { return slices.Contains(p.audiences, a) }) {
		return person{}, "", errUnauthenticated.WithCause(errors.New("the token was made for another app"))
	}
	if err := t.Claims(&who); err != nil {
		return person{}, "", errUnauthenticated.WithCause(err)
	}
	if who.ID == "" {
		return person{}, "", errUnauthenticated.WithCause(errors.New("the token names nobody"))
	}
	return who, t.Nonce, nil
}

// check verifies the token of someone signing in. The nonce proves that our app
// asked for this token just now, so a stolen one cannot be used.
func (p provider) check(ctx context.Context, token, nonce string) (person, error) {
	who, got, err := p.verify(ctx, token)
	if err != nil {
		return person{}, err
	}
	hash := sha256.Sum256([]byte(nonce))
	if !same([]byte(got), []byte(hex.EncodeToString(hash[:]))) {
		return person{}, errUnauthenticated.WithCause(errors.New("the nonce does not match"))
	}
	return who, nil
}

// checkPerson limits the caller and then checks the token, because an unknown
// signing key makes us ask the provider for its keys again.
func (s *Service) checkPerson(ctx context.Context, p provider, token, nonce string) (person, error) {
	if err := s.limiter.HitIP(ctx, s.limiter.Rules.ProviderSignInIP); err != nil {
		return person{}, err
	}
	if len(p.audiences) == 0 {
		return person{}, errProviderUnavailable.WithCause(fmt.Errorf("%s sign-in is not set up", p.name))
	}
	who, err := p.check(ctx, token, nonce)
	if errors.Is(err, errUnauthenticated) {
		// A 401 is not logged, and this is the only place the reason is known.
		s.log.DebugContext(ctx, "sign-in refused", "provider", p.name, "reason", errors.Unwrap(err).Error())
	}
	return who, err
}

// SignInWithGoogle signs in with a Google ID token, and creates the account on the
// first sign-in (AUTH-01).
func (s *Service) SignInWithGoogle(ctx context.Context, token, nonce string) (SignIn, error) {
	who, err := s.checkPerson(ctx, s.google, token, nonce)
	if err != nil {
		return SignIn{}, err
	}
	return s.signInWithProvider(ctx, identity{
		provider: providerGoogle, providerID: who.ID, verifiedEmail: who.verifiedEmail(),
		name: cleanName(who.Name), photoURL: googlePhoto(who.Picture),
	})
}

// cleanName makes a name that fits the column, or nil. It only fills in the
// onboarding screen, where the user can correct it, so a long name is cut.
func cleanName(name string) *string {
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, name)
	runes := []rune(norm.NFC.String(strings.TrimSpace(name)))
	name = strings.TrimSpace(string(runes[:min(len(runes), maxName)]))
	if name == "" {
		return nil
	}
	return &name
}

// googlePhoto returns the link only if it is on Google's own photo host, because
// apps load it, and from Phase 3 the server does too.
func googlePhoto(link string) *string {
	u, err := url.Parse(link)
	if err != nil || u.Scheme != "https" || u.User != nil || !strings.HasSuffix(u.Host, ".googleusercontent.com") {
		return nil
	}
	return &link
}
