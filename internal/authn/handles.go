package authn

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"

	"golang.org/x/text/unicode/norm"

	"github.com/sangh-social/monolith-backend/internal/authn/internal/store"
)

const (
	minHandle = 3
	maxHandle = 20

	// handleChangeGap is the time between two changes of a handle (AUTH-04).
	handleChangeGap = 30 * 24 * time.Hour
)

// handleFormat allows a dot only between two other characters.
var handleFormat = regexp.MustCompile(`^[a-z0-9_]+(\.[a-z0-9_]+)*$`)

// reservedHandles are names that could pass for us, or that links and routes may
// need. They are written without dots and underscores, which isReserved ignores.
var reservedHandles = map[string]bool{
	// us
	"sangh": true, "sanghadmin": true, "sanghapp": true, "sanghhelp": true, "sanghofficial": true,
	"sanghsecurity": true, "sanghsocial": true, "sanghsupport": true, "sanghteam": true,
	"abuse": true, "admin": true, "administrator": true, "admins": true, "contact": true, "help": true, "helpdesk": true,
	"info": true, "legal": true, "mod": true, "moderation": true, "moderator": true, "moderators": true, "noreply": true,
	"official": true, "owner": true, "root": true, "security": true, "staff": true,
	"support": true, "system": true, "team": true,

	// links and routes
	"about": true, "api": true, "app": true, "auth": true, "groups": true, "handles": true, "healthz": true,
	"internal": true, "invite": true, "login": true, "me": true, "onboarding": true, "privacy": true,
	"search": true, "settings": true, "signup": true, "terms": true, "users": true, "www": true,

	// everybody at once
	"all": true, "everyone": true,

	// what the app or a bug may show in place of a name
	"deleted": true, "deleteduser": true, "null": true, "undefined": true, "unknown": true,
}

// isReserved also finds s.upport and sangh_support, which look just as official.
func isReserved(handle string) bool {
	return reservedHandles[strings.NewReplacer(".", "", "_", "").Replace(handle)]
}

// parseHandle returns the one spelling of a handle that is stored, and whether its
// format is right.
func parseHandle(s string) (handle string, valid bool) {
	handle = strings.ToLower(norm.NFC.String(strings.TrimSpace(s)))
	return handle, len(handle) >= minHandle && len(handle) <= maxHandle && handleFormat.MatchString(handle)
}

// CheckHandle reports whether a handle has the right format, and whether the
// signed-in user could have it (AUTH-04). It may be gone a moment later, so only
// UpdateMe decides.
func (s *Service) CheckHandle(ctx context.Context, typed string) (valid, available bool, err error) {
	userID, _, err := current(ctx)
	if err != nil {
		return false, false, err
	}
	handle, valid := parseHandle(typed)
	if !valid || isReserved(handle) {
		return valid, false, nil
	}
	// Otherwise one account could go through long lists of names to see who is here.
	if err := s.limiter.Hit(ctx, s.limiter.Rules.HandleCheck, userID.String()); err != nil {
		return false, false, err
	}
	taken, err := store.New(s.db).HandleTaken(ctx, store.HandleTakenParams{Handle: handle, UserID: userID})
	if err != nil {
		return false, false, fmt.Errorf("find handle: %w", err)
	}
	return true, !taken, nil
}

// setHandle gives the user a handle with the right format. The unique constraint
// decides later whether someone else has it.
func (s *Service) setHandle(u *store.AuthnUser, handle string) error {
	if u.Handle != nil && *u.Handle == handle {
		return nil
	}
	if u.OnboardedAt != nil { // choosing one during onboarding is not a change
		now := s.now()
		if handleChangeableAt(*u).After(now) {
			return errHandleChangeTooSoon
		}
		u.HandleChangedAt = &now
	}
	if isReserved(handle) {
		return errHandleTaken
	}
	u.Handle = &handle
	return nil
}

// handleChangeableAt returns the zero time if the handle has never changed.
func handleChangeableAt(u store.AuthnUser) time.Time {
	if u.HandleChangedAt == nil {
		return time.Time{}
	}
	return u.HandleChangedAt.Add(handleChangeGap)
}
