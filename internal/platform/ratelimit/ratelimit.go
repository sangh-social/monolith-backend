// Package ratelimit counts requests in Postgres, because Lambda instances share
// no memory (NFR-06).
package ratelimit

import (
	"context"
	"errors"
	"fmt"
	"net/netip"

	"github.com/sangh-social/monolith-backend/internal/platform/apperr"
	"github.com/sangh-social/monolith-backend/internal/platform/caller"
	"github.com/sangh-social/monolith-backend/internal/platform/clock"
	"github.com/sangh-social/monolith-backend/internal/platform/db"
	"github.com/sangh-social/monolith-backend/internal/platform/ratelimit/internal/store"
)

const (
	keep = day
	// sweepPage keeps each statement well under the 5 s limit.
	sweepPage = 1000
	// ipv6Site is the part of an IPv6 address that one device or home has.
	ipv6Site = 64
)

// Limiter checks requests against its Rules.
type Limiter struct {
	Rules Rules
	db    *db.DB
	now   clock.Clock
}

// New returns a Limiter.
func New(d *db.DB, now clock.Clock, rules Rules) *Limiter {
	return &Limiter{Rules: rules, db: d, now: now}
}

// Hit counts one request for key, and returns a rate_limited error once the rule's
// limit is passed. Call it before the main transaction, never inside one: a
// failed attempt must still count. key must not hold an email address, only its
// hash.
func (l *Limiter) Hit(ctx context.Context, rule Rule, key string) error {
	now := l.now().UTC()
	start := now.Truncate(rule.Window)
	count, err := store.New(l.db).Hit(ctx, store.HitParams{Bucket: rule.Name + ":" + key, WindowStart: start})
	if err != nil {
		return fmt.Errorf("count for rate limit %s: %w", rule.Name, err)
	}
	if int(count) <= rule.Limit {
		return nil
	}
	return apperr.RateLimited(start.Add(rule.Window).Sub(now)).
		WithDetails(map[string]any{"limit": rule.Limit, "window": rule.window()})
}

// GiveBack undoes one Hit, for a request that failed through no fault of the user.
func (l *Limiter) GiveBack(ctx context.Context, rule Rule, key string) error {
	start := l.now().UTC().Truncate(rule.Window)
	err := store.New(l.db).GiveBack(ctx, store.GiveBackParams{Bucket: rule.Name + ":" + key, WindowStart: start})
	if err != nil {
		return fmt.Errorf("give back rate limit %s: %w", rule.Name, err)
	}
	return nil
}

// HitIP is Hit for the caller's address.
func (l *Limiter) HitIP(ctx context.Context, rule Rule) error {
	ip, ok := caller.IP(ctx)
	if !ok {
		return errors.New("rate limit " + rule.Name + ": the caller's address is not known")
	}
	return l.Hit(ctx, rule, site(ip))
}

// site groups IPv6 addresses by /64, because one device can use all of them.
func site(ip netip.Addr) string {
	ip = ip.Unmap().WithZone("")
	if ip.Is4() {
		return ip.String()
	}
	return netip.PrefixFrom(ip, ipv6Site).Masked().String()
}

// Clean is a step of the daily sweep. It deletes windows that started over 24
// hours ago and returns how many.
func (l *Limiter) Clean(ctx context.Context) (int, error) {
	before := l.now().Add(-keep)
	for total := 0; ; {
		n, err := store.New(l.db).DeleteOld(ctx, store.DeleteOldParams{StartedBefore: before, PageSize: sweepPage})
		if err != nil {
			return total, fmt.Errorf("delete old rate limits: %w", err)
		}
		total += int(n)
		if n < sweepPage {
			return total, nil
		}
	}
}
