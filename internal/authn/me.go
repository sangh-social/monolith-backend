package authn

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/sangh-social/monolith-backend/internal/authn/internal/store"
)

// handleChangeGap is the time between two changes of a handle (AUTH-04).
const handleChangeGap = 30 * 24 * time.Hour

// Me is a user's own profile, with what only they may see.
type Me struct {
	ID                 uuid.UUID
	Handle             *string // nil until onboarding
	Name               *string
	Bio                *string
	PhotoURL           *string
	Email              *string
	Status             string
	AgeConfirmed       bool
	Onboarded          bool
	HandleChangeableAt *time.Time // nil if it may change now
	SignInMethods      []string
	CreatedAt          time.Time
}

func (s *Service) me(ctx context.Context, q *store.Queries, u store.AuthnUser) (Me, error) {
	identities, err := q.Identities(ctx, u.ID)
	if err != nil {
		return Me{}, fmt.Errorf("read identities: %w", err)
	}
	me := Me{
		ID: u.ID, Handle: u.Handle, Name: u.Name, Bio: u.Bio, Status: u.Status, CreatedAt: u.CreatedAt,
		PhotoURL:     u.ProviderPhotoUrl, // the user's own photo comes with the media module
		AgeConfirmed: u.AgeConfirmedAt != nil, Onboarded: u.OnboardedAt != nil,
		SignInMethods: []string{},
	}
	if u.HandleChangedAt != nil {
		if next := u.HandleChangedAt.Add(handleChangeGap); next.After(s.now()) {
			me.HandleChangeableAt = &next
		}
	}
	// The address the user typed is the one they know best; Apple's may be a relay.
	emails := map[string]*string{}
	for _, i := range identities {
		if !slices.Contains(me.SignInMethods, i.Provider) {
			me.SignInMethods = append(me.SignInMethods, i.Provider)
		}
		if emails[i.Provider] == nil {
			emails[i.Provider] = i.VerifiedEmail
		}
	}
	for _, provider := range []string{providerEmail, providerGoogle, providerApple} {
		if me.Email == nil {
			me.Email = emails[provider]
		}
	}
	return me, nil
}
