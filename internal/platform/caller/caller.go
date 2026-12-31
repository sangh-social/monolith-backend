// Package caller carries who sent a request, from the HTTP side to the services,
// which never see HTTP.
package caller

import (
	"context"
	"net/netip"

	"github.com/google/uuid"

	"github.com/sangh-social/monolith-backend/internal/platform/logging"
)

type (
	ipKey   struct{}
	userKey struct{}
)

// WithIP returns a context that carries the caller's address.
func WithIP(ctx context.Context, ip netip.Addr) context.Context {
	return context.WithValue(ctx, ipKey{}, ip)
}

// IP returns the caller's address, if it is known.
func IP(ctx context.Context) (netip.Addr, bool) {
	ip, ok := ctx.Value(ipKey{}).(netip.Addr)
	return ip, ok
}

// WithUser returns a context that carries the signed-in user. Its log lines carry
// user_id too. Call it only once the session has been checked.
func WithUser(ctx context.Context, id uuid.UUID) context.Context {
	return logging.WithUserID(context.WithValue(ctx, userKey{}, id), id.String())
}

// User returns the signed-in user, if there is one.
func User(ctx context.Context) (uuid.UUID, bool) {
	id, ok := ctx.Value(userKey{}).(uuid.UUID)
	return id, ok
}
