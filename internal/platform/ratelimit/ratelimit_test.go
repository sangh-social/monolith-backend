package ratelimit

import (
	"context"
	"net/netip"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sangh-social/monolith-backend/internal/platform/apperr"
	"github.com/sangh-social/monolith-backend/internal/platform/caller"
	"github.com/sangh-social/monolith-backend/internal/platform/clock"
	"github.com/sangh-social/monolith-backend/internal/platform/testdb"
)

var noon = time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)

func TestHit(t *testing.T) {
	t.Parallel()
	now := noon.Add(45 * time.Second)
	l := New(testdb.New(t), func() time.Time { return now }, DefaultRules())
	rule := Rule{"test", 2, time.Minute}
	hit := func(key string) error { return l.Hit(t.Context(), rule, key) }

	require.NoError(t, hit("a"))
	require.NoError(t, hit("a"))
	limited, ok := apperr.As(hit("a"))
	require.True(t, ok)
	require.Equal(t, "rate_limited", limited.Code)
	require.Equal(t, 15*time.Second, limited.RetryAfter, "until the window ends")
	require.Equal(t, map[string]any{"limit": 2, "window": "1m"}, limited.Details)

	require.NoError(t, hit("b"), "each key has its own count")
	require.NoError(t, l.Hit(t.Context(), Rule{"other", 2, time.Minute}, "a"), "and each rule")
	now = noon.Add(time.Minute)
	require.NoError(t, hit("a"), "a new window starts again")
}

func TestHitCountsEveryParallelRequest(t *testing.T) {
	t.Parallel()
	l := New(testdb.New(t), func() time.Time { return noon }, DefaultRules())
	var allowed atomic.Int32
	var all sync.WaitGroup
	for range 30 {
		all.Go(func() {
			if l.Hit(t.Context(), Rule{"test", 10, time.Hour}, "a") == nil {
				allowed.Add(1)
			}
		})
	}
	all.Wait()
	require.Equal(t, int32(10), allowed.Load())
}

func TestHitIP(t *testing.T) {
	t.Parallel()
	l := New(testdb.New(t), func() time.Time { return noon }, DefaultRules())
	from := func(ip string) context.Context { return caller.WithIP(t.Context(), netip.MustParseAddr(ip)) }
	rule := Rule{"test", 1, time.Hour}
	require.NoError(t, l.HitIP(from("2001:db8:1:2::1"), rule))
	require.Error(t, l.HitIP(from("2001:db8:1:2:ffff::9"), rule), "the same /64")
	require.NoError(t, l.HitIP(from("2001:db8:1:3::1"), rule))

	err := l.HitIP(t.Context(), rule)
	require.ErrorContains(t, err, "not known")
	_, expected := apperr.As(err)
	require.False(t, expected, "a bug of ours, not the client's")
}

func TestSite(t *testing.T) {
	t.Parallel()
	for ip, want := range map[string]string{
		"203.0.113.7":        "203.0.113.7",
		"::ffff:203.0.113.7": "203.0.113.7", // IPv4 written as IPv6
		"2001:db8:1:2:3::4":  "2001:db8:1:2::/64",
		"fe80::1%eth0":       "fe80::/64",
	} {
		require.Equal(t, want, site(netip.MustParseAddr(ip)), ip)
	}
}

func TestRules(t *testing.T) {
	t.Parallel()
	names := map[string]bool{}
	rules := reflect.ValueOf(DefaultRules())
	for i := range rules.NumField() {
		r, ok := rules.Field(i).Interface().(Rule)
		require.True(t, ok)
		require.NotEmpty(t, r.Name)
		require.False(t, names[r.Name], "%s is used twice", r.Name)
		names[r.Name] = true
		require.Positive(t, r.Limit, r.Name)
		require.Contains(t, []time.Duration{time.Minute, time.Hour, day}, r.Window, r.Name)
	}
	require.Equal(t, "1h", Rule{Window: time.Hour}.window())
	require.Equal(t, "1d", Rule{Window: day}.window())
}

func TestClean(t *testing.T) {
	t.Parallel()
	d := testdb.New(t)
	_, err := d.Exec(t.Context(), `
		INSERT INTO platform.rate_limits (bucket, window_start)
		SELECT 'old:' || n, $1::timestamptz - interval '25 hours' FROM generate_series(1, $2::int) n
		UNION ALL SELECT 'today', $1::timestamptz - interval '23 hours'`, noon, sweepPage+1)
	require.NoError(t, err)
	n, err := New(d, clock.Clock(func() time.Time { return noon }), DefaultRules()).Clean(t.Context())
	require.NoError(t, err)
	require.Equal(t, sweepPage+1, n, "more than one page")
	var left string
	require.NoError(t, d.QueryRow(t.Context(), "SELECT string_agg(bucket, ',') FROM platform.rate_limits").Scan(&left))
	require.Equal(t, "today", left)
}

func TestGiveBack(t *testing.T) {
	t.Parallel()
	rule := Rule{"test", 1, time.Hour}
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	l := New(testdb.New(t), func() time.Time { return now }, Rules{})
	require.NoError(t, l.GiveBack(t.Context(), rule, "a"), "nothing to give back")
	require.NoError(t, l.Hit(t.Context(), rule, "a"))
	require.NoError(t, l.GiveBack(t.Context(), rule, "a"))
	require.NoError(t, l.GiveBack(t.Context(), rule, "a"), "never below zero")
	require.NoError(t, l.Hit(t.Context(), rule, "a"))
	require.Error(t, l.Hit(t.Context(), rule, "a"))
}
