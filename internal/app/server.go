package app

import (
	"context"

	"github.com/sangh-social/monolith-backend/internal/api"
	"github.com/sangh-social/monolith-backend/internal/platform/apperr"
	"github.com/sangh-social/monolith-backend/internal/platform/config"
)

// server answers every operation in the API spec. Each module brings the handlers
// for its own operations; server embeds them.
type server struct {
	notBuilt
	cfg     config.Config
	version string
}

var _ api.StrictServerInterface = (*server)(nil)

// GetHealth never touches the database, so uptime checks do not wake it.
func (s *server) GetHealth(context.Context, api.GetHealthRequestObject) (api.GetHealthResponseObject, error) {
	return api.GetHealth200JSONResponse{Status: "ok", Version: s.version}, nil
}

// GetAppConfig tells the app whether it should or must update.
func (s *server) GetAppConfig(context.Context, api.GetAppConfigRequestObject) (api.GetAppConfigResponseObject, error) {
	return api.GetAppConfig200JSONResponse{
		Android: api.AppVersions{
			MinVersion:    s.cfg.AndroidMinVersion.String(),
			LatestVersion: s.cfg.AndroidLatestVersion.String(),
		},
		Ios: api.AppVersions{
			MinVersion:    s.cfg.IOSMinVersion.String(),
			LatestVersion: s.cfg.IOSLatestVersion.String(),
		},
	}, nil
}

// notBuilt answers 404 for the operations no module has yet. The task that builds
// one deletes it here.
type notBuilt struct{}

func (notBuilt) SignInWithApple(context.Context, api.SignInWithAppleRequestObject) (api.SignInWithAppleResponseObject, error) {
	return nil, apperr.NotFound()
}

func (notBuilt) StartEmailSignIn(context.Context, api.StartEmailSignInRequestObject) (api.StartEmailSignInResponseObject, error) {
	return nil, apperr.NotFound()
}

func (notBuilt) VerifyEmailSignIn(context.Context, api.VerifyEmailSignInRequestObject) (api.VerifyEmailSignInResponseObject, error) {
	return nil, apperr.NotFound()
}

func (notBuilt) SignInWithGoogle(context.Context, api.SignInWithGoogleRequestObject) (api.SignInWithGoogleResponseObject, error) {
	return nil, apperr.NotFound()
}

func (notBuilt) Logout(context.Context, api.LogoutRequestObject) (api.LogoutResponseObject, error) {
	return nil, apperr.NotFound()
}

func (notBuilt) RefreshSession(context.Context, api.RefreshSessionRequestObject) (api.RefreshSessionResponseObject, error) {
	return nil, apperr.NotFound()
}

func (notBuilt) CheckHandleAvailable(context.Context, api.CheckHandleAvailableRequestObject) (api.CheckHandleAvailableResponseObject, error) {
	return nil, apperr.NotFound()
}

func (notBuilt) GetMe(context.Context, api.GetMeRequestObject) (api.GetMeResponseObject, error) {
	return nil, apperr.NotFound()
}

func (notBuilt) UpdateMe(context.Context, api.UpdateMeRequestObject) (api.UpdateMeResponseObject, error) {
	return nil, apperr.NotFound()
}

func (notBuilt) DeleteMe(context.Context, api.DeleteMeRequestObject) (api.DeleteMeResponseObject, error) {
	return nil, apperr.NotFound()
}

func (notBuilt) DeleteDevice(context.Context, api.DeleteDeviceRequestObject) (api.DeleteDeviceResponseObject, error) {
	return nil, apperr.NotFound()
}

func (notBuilt) RegisterDevice(context.Context, api.RegisterDeviceRequestObject) (api.RegisterDeviceResponseObject, error) {
	return nil, apperr.NotFound()
}

func (notBuilt) DeleteMyPhoto(context.Context, api.DeleteMyPhotoRequestObject) (api.DeleteMyPhotoResponseObject, error) {
	return nil, apperr.NotFound()
}

func (notBuilt) ConfirmAge(context.Context, api.ConfirmAgeRequestObject) (api.ConfirmAgeResponseObject, error) {
	return nil, apperr.NotFound()
}
