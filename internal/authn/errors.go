package authn

import "github.com/sangh-social/monolith-backend/internal/platform/apperr"

// The app refreshes on token_expired and shows sign-in on unauthenticated.
var (
	errTokenExpired    = apperr.Unauthenticated("token_expired", "The access token has expired.")
	errUnauthenticated = apperr.Unauthenticated("unauthenticated", "Sign in to continue.")

	errSuspended = apperr.Forbidden("account_suspended", "This account is suspended.")

	// One error for every reason, so a guess learns nothing.
	errInvalidCode         = apperr.Invalid("invalid_code", "The code is wrong or has expired.")
	errInvalidEmail        = invalidFields(badField{"email", "must be an email address"})
	errProviderUnavailable = apperr.Unavailable("provider_unavailable", "This way to sign in is not available right now. Please try again shortly.")

	errOnboardingRequired  = apperr.Forbidden("onboarding_required", "Finish setting up your account first.")
	errAgeNotConfirmed     = apperr.Unprocessable("age_not_confirmed", "You must be 18 or older to use Sangh.")
	errHandleTaken         = apperr.Conflict("handle_taken", "That handle is taken.") // also for a reserved one
	errHandleChangeTooSoon = apperr.Unprocessable("handle_change_too_soon", "You can change your handle once every 30 days.")

	errNotYourDevice = apperr.Forbidden("forbidden", "This device belongs to another account.")

	errEmailNotSent = apperr.Unavailable("service_unavailable", "The email could not be sent. Please try again shortly.")
)

// badField is one entry of an invalid_input error, as request validation writes it.
type badField struct {
	Field  string `json:"field"`
	Reason string `json:"reason"`
}

func invalidFields(fields ...badField) *apperr.Error {
	return apperr.Invalid("invalid_input", "Some fields are not valid.").WithDetails(map[string]any{"fields": fields})
}
