package authn

import (
	"context"

	"github.com/sangh-social/monolith-backend/internal/api"
)

// Handlers answers the module's operations in the API spec.
type Handlers struct{ service *Service }

// NewHandlers returns the handlers of service.
func NewHandlers(service *Service) *Handlers { return &Handlers{service} }

// SignInWithGoogle swaps a Google ID token for a session.
func (h *Handlers) SignInWithGoogle(ctx context.Context, r api.SignInWithGoogleRequestObject) (api.SignInWithGoogleResponseObject, error) {
	result, err := h.service.SignInWithGoogle(ctx, r.Body.IdToken, r.Body.Nonce)
	if err != nil {
		return nil, err
	}
	return api.SignInWithGoogle200JSONResponse{SignedInJSONResponse: signedIn(result)}, nil
}

// SignInWithApple swaps what Apple gave the app for a session.
func (h *Handlers) SignInWithApple(ctx context.Context, r api.SignInWithAppleRequestObject) (api.SignInWithAppleResponseObject, error) {
	proof := AppleProof{IdentityToken: r.Body.IdentityToken, Code: r.Body.AuthorizationCode, Nonce: r.Body.Nonce}
	if r.Body.FullName != nil {
		proof.FullName = *r.Body.FullName
	}
	result, err := h.service.SignInWithApple(ctx, proof)
	if err != nil {
		return nil, err
	}
	return api.SignInWithApple200JSONResponse{SignedInJSONResponse: signedIn(result)}, nil
}

// StartEmailSignIn emails a login code.
func (h *Handlers) StartEmailSignIn(ctx context.Context, r api.StartEmailSignInRequestObject) (api.StartEmailSignInResponseObject, error) {
	if err := h.service.SendCode(ctx, string(r.Body.Email)); err != nil {
		return nil, err
	}
	return api.StartEmailSignIn204Response{}, nil
}

// VerifyEmailSignIn swaps a login code for a session.
func (h *Handlers) VerifyEmailSignIn(ctx context.Context, r api.VerifyEmailSignInRequestObject) (api.VerifyEmailSignInResponseObject, error) {
	result, err := h.service.SignInWithCode(ctx, string(r.Body.Email), r.Body.Code)
	if err != nil {
		return nil, err
	}
	return api.VerifyEmailSignIn200JSONResponse{SignedInJSONResponse: signedIn(result)}, nil
}

// RefreshSession swaps a refresh token for new tokens.
func (h *Handlers) RefreshSession(ctx context.Context, r api.RefreshSessionRequestObject) (api.RefreshSessionResponseObject, error) {
	t, err := h.service.Refresh(ctx, r.Body.RefreshToken)
	if err != nil {
		return nil, err
	}
	return api.RefreshSession200JSONResponse{
		AccessToken: t.Access, AccessTokenExpiresAt: api.Time{Time: t.AccessExpiresAt}, RefreshToken: t.Refresh,
	}, nil
}

// Logout ends the current session.
func (h *Handlers) Logout(ctx context.Context, _ api.LogoutRequestObject) (api.LogoutResponseObject, error) {
	if err := h.service.Logout(ctx); err != nil {
		return nil, err
	}
	return api.Logout204Response{}, nil
}

func signedIn(r SignIn) api.SignedInJSONResponse {
	return api.SignedInJSONResponse{
		AccessToken: r.Tokens.Access, AccessTokenExpiresAt: api.Time{Time: r.Tokens.AccessExpiresAt},
		RefreshToken: r.Tokens.Refresh,
		User:         toAPI(r.User), OnboardingRequired: !r.User.Onboarded, Restored: r.Restored,
	}
}

func toAPI(m Me) api.Me {
	me := api.Me{
		Id: m.ID, Handle: m.Handle, Name: m.Name, Bio: m.Bio, PhotoUrl: m.PhotoURL, Email: m.Email,
		Status: api.MeStatus(m.Status), AgeConfirmed: m.AgeConfirmed, Onboarded: m.Onboarded,
		SignInMethods: []api.MeSignInMethods{}, CreatedAt: api.Time{Time: m.CreatedAt},
	}
	if m.HandleChangeableAt != nil {
		me.HandleChangeableAt = &api.Time{Time: *m.HandleChangeableAt}
	}
	for _, method := range m.SignInMethods {
		me.SignInMethods = append(me.SignInMethods, api.MeSignInMethods(method))
	}
	return me
}
