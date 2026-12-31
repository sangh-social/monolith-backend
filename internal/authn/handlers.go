package authn

import (
	"context"

	"github.com/sangh-social/monolith-backend/internal/api"
)

// Handlers answers the module's operations in the API spec.
type Handlers struct{ service *Service }

// NewHandlers returns the handlers of service.
func NewHandlers(service *Service) *Handlers { return &Handlers{service} }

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
