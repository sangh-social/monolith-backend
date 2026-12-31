package authn

import (
	"log/slog"

	"github.com/sangh-social/monolith-backend/internal/platform/clock"
	"github.com/sangh-social/monolith-backend/internal/platform/config"
	"github.com/sangh-social/monolith-backend/internal/platform/db"
)

// Service is the module's public API.
type Service struct {
	db     *db.DB
	now    clock.Clock
	log    *slog.Logger
	signer signer
}

// New returns the module. Access tokens are signed with key; ones signed with
// previousKey are still accepted, so the key can change without signing everyone
// out. previousKey may be unset.
func New(database *db.DB, now clock.Clock, log *slog.Logger, key, previousKey config.Key) *Service {
	return &Service{db: database, now: now, log: log, signer: newSigner(now, key, previousKey)}
}
