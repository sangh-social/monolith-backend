package authn

import (
	"context"
	"fmt"
	"strings"

	"github.com/google/uuid"

	"github.com/sangh-social/monolith-backend/internal/authn/internal/store"
	"github.com/sangh-social/monolith-backend/internal/platform/db"
)

// maxPushToken keeps tokens within what the unique index can hold, under 2704 bytes.
// Real ones are a few hundred characters.
const maxPushToken = 2048

// Device is a phone that gets pushes.
type Device struct {
	ID        uuid.UUID // made by the app
	PushToken string
	Platform  string // android or ios
}

// RegisterDevice saves the phone of the current session, which logging out deletes
// again. Only the phone itself knows its push token, so a token decides who has the
// phone: when another user or device id sends it, the phone has moved to them. A
// device id alone proves nothing, so another user's device stays as it is.
func (s *Service) RegisterDevice(ctx context.Context, d Device) error {
	userID, sessionID, err := current(ctx)
	if err != nil {
		return err
	}
	if len(d.PushToken) > maxPushToken {
		return invalidFields(badField{"fcm_token", fmt.Sprintf("must be at most %d characters", maxPushToken)})
	}
	if strings.ContainsFunc(d.PushToken, func(r rune) bool { return r <= ' ' || r > '~' }) {
		return invalidFields(badField{"fcm_token", "has the wrong format"})
	}
	return s.db.InTx(ctx, func(tx *db.Tx) error {
		q := store.New(tx)
		if err := q.LockPushToken(ctx, d.PushToken); err != nil {
			return fmt.Errorf("lock push token: %w", err)
		}
		// Makes this user's phones take turns, so two sessions never share a device.
		user, err := q.LockUser(ctx, userID)
		if err != nil {
			return fmt.Errorf("lock user: %w", err)
		}
		if user.Status != statusActive { // since the session was checked
			return errUnauthenticated
		}
		linked, err := q.LinkDevice(ctx, store.LinkDeviceParams{ID: sessionID, DeviceID: d.ID})
		if err != nil {
			return fmt.Errorf("link device: %w", err)
		}
		if linked == 0 { // signed out since the session was checked
			return errUnauthenticated
		}
		err = q.UnlinkDevice(ctx, store.UnlinkDeviceParams{UserID: userID, DeviceID: d.ID, ID: sessionID})
		if err != nil {
			return fmt.Errorf("unlink device: %w", err)
		}
		err = q.DeleteMovedDevice(ctx, store.DeleteMovedDeviceParams{FcmToken: d.PushToken, ID: d.ID, UserID: userID})
		if err != nil {
			return fmt.Errorf("delete moved device: %w", err)
		}
		saved, err := q.SaveDevice(ctx, store.SaveDeviceParams{
			ID: d.ID, UserID: userID, FcmToken: d.PushToken, Platform: d.Platform, Now: s.now(),
		})
		if err != nil {
			return fmt.Errorf("save device: %w", err)
		}
		if saved == 0 {
			return errNotYourDevice
		}
		return nil
	})
}

// DeleteDevice stops pushes to one of the signed-in user's phones. A device that
// does not exist, or is someone else's, changes nothing.
func (s *Service) DeleteDevice(ctx context.Context, id uuid.UUID) error {
	userID, _, err := current(ctx)
	if err != nil {
		return err
	}
	if err := store.New(s.db).DeleteDevice(ctx, store.DeleteDeviceParams{ID: id, UserID: userID}); err != nil {
		return fmt.Errorf("delete device: %w", err)
	}
	return nil
}
