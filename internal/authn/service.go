package authn

import (
	"log/slog"
	"net/http"

	"github.com/sangh-social/monolith-backend/internal/platform/clock"
	"github.com/sangh-social/monolith-backend/internal/platform/config"
	"github.com/sangh-social/monolith-backend/internal/platform/db"
	"github.com/sangh-social/monolith-backend/internal/platform/mail"
	"github.com/sangh-social/monolith-backend/internal/platform/outbox"
	"github.com/sangh-social/monolith-backend/internal/platform/ratelimit"
)

// Deps is what the module needs from the rest of the program.
type Deps struct {
	DB      *db.DB
	Now     clock.Clock
	Log     *slog.Logger
	Limiter *ratelimit.Limiter
	Mailer  mail.Mailer
	Jobs    *outbox.Outbox // register Subscriptions with it

	// Key signs access tokens. Ones signed with PreviousKey are still accepted, so
	// the key can change without signing everyone out. PreviousKey may be unset.
	Key         config.Key
	PreviousKey config.Key

	// ReviewEmail signs in with ReviewCode and gets no email, because the people
	// who review the app for the stores cannot read our inbox. Both may be unset.
	ReviewEmail string
	ReviewCode  config.Secret

	// A provider without settings answers 503. Web carries our requests to Google
	// and Apple; tests answer them there.
	GoogleClientIDs []string
	Apple           AppleSettings
	Web             http.RoundTripper
}

// Service is the module's public API.
type Service struct {
	db      *db.DB
	now     clock.Clock
	log     *slog.Logger
	limiter *ratelimit.Limiter
	mailer  mail.Mailer
	jobs    *outbox.Outbox
	signer  signer
	codes   codeHasher
	review  reviewAccount
	google  provider
	apple   appleClient
}

// New returns the module.
func New(d Deps) *Service {
	web := newProviderWeb(d.Web)
	return &Service{
		db: d.DB, now: d.Now, log: d.Log, limiter: d.Limiter, mailer: d.Mailer, jobs: d.Jobs,
		signer: newSigner(d.Now, d.Key, d.PreviousKey),
		codes:  newCodeHasher(d.Key),
		review: reviewAccount{email: cleanEmail(d.ReviewEmail), code: d.ReviewCode.Reveal()},
		google: newProvider(providerGoogle, googleIssuer, googleKeysURL, d.GoogleClientIDs, d.Now, web),
		apple:  newAppleClient(d.Apple, d.Now, web),
	}
}
