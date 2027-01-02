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

// ConfirmAge records that the user is 18 or older.
func (h *Handlers) ConfirmAge(ctx context.Context, r api.ConfirmAgeRequestObject) (api.ConfirmAgeResponseObject, error) {
	me, err := h.service.ConfirmAge(ctx, r.Body.AgeConfirmed)
	if err != nil {
		return nil, err
	}
	return api.ConfirmAge200JSONResponse{User: toAPI(me)}, nil
}

// CheckHandleAvailable tells the app whether a handle can be chosen.
func (h *Handlers) CheckHandleAvailable(ctx context.Context, r api.CheckHandleAvailableRequestObject) (api.CheckHandleAvailableResponseObject, error) {
	valid, available, err := h.service.CheckHandle(ctx, r.Handle)
	if err != nil {
		return nil, err
	}
	return api.CheckHandleAvailable200JSONResponse{Valid: valid, Available: available}, nil
}

// GetMe returns the user's own profile.
func (h *Handlers) GetMe(ctx context.Context, _ api.GetMeRequestObject) (api.GetMeResponseObject, error) {
	me, err := h.service.GetMe(ctx)
	if err != nil {
		return nil, err
	}
	return api.GetMe200JSONResponse{User: toAPI(me)}, nil
}

// UpdateMe changes the fields of the profile that were sent.
func (h *Handlers) UpdateMe(ctx context.Context, r api.UpdateMeRequestObject) (api.UpdateMeResponseObject, error) {
	me, err := h.service.UpdateMe(ctx, ProfileChange{
		Name: r.Body.Name, Bio: r.Body.Bio, Handle: r.Body.Handle, PhotoMediaID: r.Body.PhotoMediaId,
	})
	if err != nil {
		return nil, err
	}
	return api.UpdateMe200JSONResponse{User: toAPI(me)}, nil
}

// DeleteMyPhoto removes the profile photo.
func (h *Handlers) DeleteMyPhoto(ctx context.Context, _ api.DeleteMyPhotoRequestObject) (api.DeleteMyPhotoResponseObject, error) {
	if err := h.service.DeletePhoto(ctx); err != nil {
		return nil, err
	}
	return api.DeleteMyPhoto204Response{}, nil
}

// DeleteMe deletes the account. There are no groups to hand over before Phase 2, so
// without_handover changes nothing yet.
func (h *Handlers) DeleteMe(ctx context.Context, _ api.DeleteMeRequestObject) (api.DeleteMeResponseObject, error) {
	if err := h.service.DeleteMe(ctx); err != nil {
		return nil, err
	}
	return api.DeleteMe202Response{}, nil
}

// RegisterDevice saves the phone's push token.
func (h *Handlers) RegisterDevice(ctx context.Context, r api.RegisterDeviceRequestObject) (api.RegisterDeviceResponseObject, error) {
	err := h.service.RegisterDevice(ctx, Device{ID: r.Id, PushToken: r.Body.FcmToken, Platform: string(r.Body.Platform)})
	if err != nil {
		return nil, err
	}
	return api.RegisterDevice204Response{}, nil
}

// DeleteDevice forgets one of the user's phones.
func (h *Handlers) DeleteDevice(ctx context.Context, r api.DeleteDeviceRequestObject) (api.DeleteDeviceResponseObject, error) {
	if err := h.service.DeleteDevice(ctx, r.Id); err != nil {
		return nil, err
	}
	return api.DeleteDevice204Response{}, nil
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
