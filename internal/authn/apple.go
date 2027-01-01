package authn

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/sangh-social/monolith-backend/internal/platform/clock"
	"github.com/sangh-social/monolith-backend/internal/platform/config"
)

const (
	appleIssuer   = "https://appleid.apple.com"
	appleKeysURL  = appleIssuer + "/auth/keys"
	appleTokenURL = appleIssuer + "/auth/token"

	appleSecretTTL = 5 * time.Minute
)

// AppleSettings are the settings of Sign in with Apple. All are set or none, except
// PreviousTokenKey, which is optional.
type AppleSettings struct {
	ClientID   string // the app's bundle id
	TeamID     string
	KeyID      string
	PrivateKey config.SigningKey

	// TokenKey encrypts Apple's refresh tokens. Ones encrypted with
	// PreviousTokenKey can still be read.
	TokenKey         config.Key
	PreviousTokenKey config.Key
}

// appleClient checks Apple's tokens and talks to Apple's token endpoint.
type appleClient struct {
	provider
	settings AppleSettings
	tokens   sealer
	now      clock.Clock
	web      *http.Client
}

func newAppleClient(settings AppleSettings, now clock.Clock, web *http.Client) appleClient {
	var audiences []string
	if settings.ClientID != "" {
		audiences = []string{settings.ClientID}
	}
	return appleClient{
		provider: newProvider(providerApple, appleIssuer, appleKeysURL, audiences, now, web),
		settings: settings, tokens: newSealer(settings.TokenKey, settings.PreviousTokenKey), now: now, web: web,
	}
}

// AppleProof is what the app gets from Apple when someone signs in.
type AppleProof struct {
	IdentityToken string
	Code          string
	Nonce         string
	FullName      string // only on the first sign-in, and not signed by Apple
}

// SignInWithApple signs in with Apple, and creates the account on the first sign-in
// (AUTH-09). Without the refresh token, deleting the account could not disconnect
// Apple (AUTH-10), so if Apple does not give it, nobody is signed in.
func (s *Service) SignInWithApple(ctx context.Context, proof AppleProof) (SignIn, error) {
	who, err := s.checkPerson(ctx, s.apple.provider, proof.IdentityToken, proof.Nonce)
	if err != nil {
		return SignIn{}, err
	}
	// Before the transaction, which must not wait for Apple.
	refreshToken, err := s.apple.exchange(ctx, proof.Code, who.ID)
	if errors.Is(err, errInvalidCode) {
		s.logRefused(ctx, s.apple.provider, err)
	}
	if err != nil {
		return SignIn{}, err
	}
	sealed, err := s.apple.tokens.seal(refreshToken, who.ID)
	if err != nil {
		return SignIn{}, err
	}
	return s.signInWithProvider(ctx, identity{
		provider: providerApple, providerID: who.ID, verifiedEmail: who.verifiedEmail(),
		name: cleanName(proof.FullName), appleToken: sealed,
	})
}

// exchange swaps an authorization code, which works once and for 5 minutes, for a
// refresh token of the Apple user userID.
func (a appleClient) exchange(ctx context.Context, code, userID string) (string, error) {
	secret, err := a.clientSecret()
	if err != nil {
		return "", err
	}
	form := url.Values{
		"client_id": {a.settings.ClientID}, "client_secret": {secret},
		"grant_type": {"authorization_code"}, "code": {code},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, appleTokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", fmt.Errorf("make apple request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err := a.web.Do(req)
	if err != nil {
		return "", errProviderUnavailable.WithCause(err)
	}
	defer func() { _ = res.Body.Close() }()

	var answer struct {
		RefreshToken string `json:"refresh_token"`
		IDToken      string `json:"id_token"`
		Error        string `json:"error"`
	}
	err = json.NewDecoder(res.Body).Decode(&answer)
	switch {
	case answer.Error == "invalid_grant": // wrong, used, expired or another app's
		return "", errInvalidCode.WithCause(errors.New("apple refused the code"))
	case res.StatusCode != http.StatusOK:
		// Such as invalid_client, when our own key or ids are wrong.
		return "", errProviderUnavailable.WithCause(fmt.Errorf("apple answered %d %q", res.StatusCode, shorten(answer.Error)))
	case err != nil:
		return "", errProviderUnavailable.WithCause(fmt.Errorf("read apple's answer: %w", err))
	case answer.RefreshToken == "":
		return "", errProviderUnavailable.WithCause(errors.New("apple sent no refresh token"))
	}

	// The app sends the token and the code separately, so they could belong to two
	// people. We would then revoke the wrong one's access.
	owner, _, err := a.verify(ctx, answer.IDToken)
	if err != nil {
		return "", errProviderUnavailable.WithCause(fmt.Errorf("check apple's answer: %w", err))
	}
	if owner.ID != userID {
		return "", errInvalidCode.WithCause(errors.New("the code belongs to another Apple user"))
	}
	return answer.RefreshToken, nil
}

// clientSecret proves to Apple that the request is ours.
func (a appleClient) clientSecret() (string, error) {
	now := a.now()
	token := jwt.NewWithClaims(jwt.SigningMethodES256, jwt.RegisteredClaims{
		Issuer:    a.settings.TeamID,
		Subject:   a.settings.ClientID,
		Audience:  jwt.ClaimStrings{appleIssuer},
		IssuedAt:  jwt.NewNumericDate(now),
		ExpiresAt: jwt.NewNumericDate(now.Add(appleSecretTTL)),
	})
	token.Header["kid"] = a.settings.KeyID
	secret, err := token.SignedString(a.settings.PrivateKey.Reveal())
	if err != nil {
		return "", fmt.Errorf("sign apple client secret: %w", err)
	}
	return secret, nil
}
