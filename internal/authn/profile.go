package authn

import (
	"context"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"golang.org/x/text/unicode/norm"

	"github.com/sangh-social/monolith-backend/internal/authn/internal/store"
	"github.com/sangh-social/monolith-backend/internal/platform/db"
)

const (
	maxName = 60
	maxBio  = 150
)

// beforeOnboarding lists the operations that work until age, handle and name are
// all set. Any other answers 403 onboarding_required, so a new one is closed
// unless it is added here.
var beforeOnboarding = map[string]bool{
	"getMe":                true,
	"updateMe":             true,
	"deleteMyPhoto":        true,
	"checkHandleAvailable": true,
	"confirmAge":           true,
	"logout":               true,
	"deleteMe":             true,
}

// ProfileChange is what to change in a profile. Fields that are nil stay as they are.
type ProfileChange struct {
	Name         *string
	Bio          *string // empty clears it
	Handle       *string
	PhotoMediaID *uuid.UUID
}

// UpdateMe changes the profile of the signed-in user (AUTH-04, AUTH-05, PROF-06).
func (s *Service) UpdateMe(ctx context.Context, c ProfileChange) (Me, error) {
	c, err := c.clean()
	if err != nil {
		return Me{}, err
	}
	return s.changeMe(ctx, func(u *store.AuthnUser) error {
		if c.Name != nil {
			u.Name = c.Name
		}
		if c.Bio != nil {
			u.Bio = c.Bio
			if *c.Bio == "" {
				u.Bio = nil
			}
		}
		if c.Handle != nil {
			return s.setHandle(u, *c.Handle)
		}
		return nil
	})
}

// clean returns the change with its text as it is stored, or an error that lists
// every bad field. The API spec has checked the lengths, but of the text before it
// was cleaned.
func (c ProfileChange) clean() (ProfileChange, error) {
	var bad []badField
	if c.Name != nil {
		name := cleanText(*c.Name, "")
		c.Name = &name
		if name == "" {
			bad = append(bad, badField{"name", "must not be empty"})
		} else if utf8.RuneCountInString(name) > maxName {
			bad = append(bad, badField{"name", fmt.Sprintf("must be at most %d characters", maxName)})
		}
	}
	if c.Bio != nil {
		bio := cleanText(*c.Bio, "\n")
		c.Bio = &bio
		if utf8.RuneCountInString(bio) > maxBio {
			bad = append(bad, badField{"bio", fmt.Sprintf("must be at most %d characters", maxBio)})
		}
	}
	if c.Handle != nil {
		handle, valid := parseHandle(*c.Handle)
		c.Handle = &handle
		if !valid {
			bad = append(bad, badField{"handle", "must be 3 to 20 letters, digits, underscores or single dots, with no dot at the start or end"})
		}
	}
	if c.PhotoMediaID != nil { // the media module (Phase 3) brings the first photos
		bad = append(bad, badField{"photo_media_id", "is not a ready photo"})
	}
	if len(bad) > 0 {
		return ProfileChange{}, invalidFields(bad...)
	}
	return c, nil
}

// ConfirmAge records that the signed-in user is 18 or older (AUTH-03).
func (s *Service) ConfirmAge(ctx context.Context, confirmed bool) (Me, error) {
	if !confirmed {
		return Me{}, errAgeNotConfirmed
	}
	return s.changeMe(ctx, func(u *store.AuthnUser) error {
		if u.AgeConfirmedAt == nil {
			now := s.now()
			u.AgeConfirmedAt = &now
		}
		return nil
	})
}

// DeletePhoto removes the photo of the signed-in user, also the one from Google.
// Signing in again does not bring it back, because only a new account takes it.
func (s *Service) DeletePhoto(ctx context.Context) error {
	_, err := s.changeMe(ctx, func(u *store.AuthnUser) error {
		u.PhotoMediaID, u.ProviderPhotoUrl = nil, nil
		return nil
	})
	return err
}

// changeMe applies change to the signed-in user. Onboarding finishes here, with
// whichever change comes last.
func (s *Service) changeMe(ctx context.Context, change func(*store.AuthnUser) error) (Me, error) {
	userID, _, err := current(ctx)
	if err != nil {
		return Me{}, err
	}
	var me Me
	err = s.db.InTx(ctx, func(tx *db.Tx) error {
		q := store.New(tx)
		u, err := q.LockUser(ctx, userID)
		if err != nil {
			return fmt.Errorf("lock user: %w", err)
		}
		if u.Status != statusActive { // since the session was checked
			return errUnauthenticated
		}
		if err := change(&u); err != nil {
			return err
		}
		if u.OnboardedAt == nil && u.AgeConfirmedAt != nil && u.Handle != nil && u.Name != nil {
			now := s.now()
			u.OnboardedAt = &now
		}
		err = q.SaveProfile(ctx, store.SaveProfileParams{
			ID: u.ID, Handle: u.Handle, HandleChangedAt: u.HandleChangedAt, Name: u.Name, Bio: u.Bio,
			PhotoMediaID: u.PhotoMediaID, ProviderPhotoUrl: u.ProviderPhotoUrl,
			AgeConfirmedAt: u.AgeConfirmedAt, OnboardedAt: u.OnboardedAt,
		})
		if db.Constraint(err) == "uq_users_handle" {
			return errHandleTaken
		}
		if err != nil {
			return fmt.Errorf("save profile: %w", err)
		}
		me, err = s.me(ctx, q, u)
		return err
	})
	return me, err
}

// cleanText returns text as it is stored: trimmed, in NFC, and without control
// characters except those in keep. Postgres refuses some of them.
func cleanText(s, keep string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && !strings.ContainsRune(keep, r) {
			return -1
		}
		return r
	}, s)
	return norm.NFC.String(strings.TrimSpace(s))
}
