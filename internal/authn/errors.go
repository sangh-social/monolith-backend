package authn

import "github.com/sangh-social/monolith-backend/internal/platform/apperr"

// The app refreshes on token_expired and shows sign-in on unauthenticated.
var (
	errTokenExpired    = apperr.Unauthenticated("token_expired", "The access token has expired.")
	errUnauthenticated = apperr.Unauthenticated("unauthenticated", "Sign in to continue.")
)
