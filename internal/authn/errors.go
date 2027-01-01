package authn

import "github.com/sangh-social/monolith-backend/internal/platform/apperr"

// The app refreshes on token_expired and shows sign-in on unauthenticated.
var (
	errTokenExpired    = apperr.Unauthenticated("token_expired", "The access token has expired.")
	errUnauthenticated = apperr.Unauthenticated("unauthenticated", "Sign in to continue.")

	errSuspended = apperr.Forbidden("account_suspended", "This account is suspended.")

	// One error for every reason, so a guess learns nothing.
	errInvalidCode  = apperr.Invalid("invalid_code", "The code is wrong or has expired.")
	errInvalidEmail = apperr.Invalid("invalid_input", "Some fields are not valid.").
			WithDetails(map[string]any{"fields": []map[string]string{{"field": "email", "reason": "must be an email address"}}})
	errProviderUnavailable = apperr.Unavailable("provider_unavailable", "This way to sign in is not available right now. Please try again shortly.")

	errEmailNotSent = apperr.Unavailable("service_unavailable", "The email could not be sent. Please try again shortly.")
)
