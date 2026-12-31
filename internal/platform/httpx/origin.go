package httpx

import (
	"crypto/subtle"
	"net/netip"
	"strings"

	"github.com/gofiber/fiber/v3"

	"github.com/sangh-social/monolith-backend/internal/platform/apperr"
	"github.com/sangh-social/monolith-backend/internal/platform/caller"
)

const (
	headerOriginSecret  = "X-Origin-Secret" //nolint:gosec // a header name, not a secret
	headerViewerAddress = "CloudFront-Viewer-Address"
)

// viaCloudFront is the key in c.Locals set once the origin secret is checked.
type viaCloudFront struct{}

// RequireOrigin refuses requests that did not come through CloudFront, which
// adds the secret to each one. Any non-empty secret is accepted, so it can be
// changed without downtime. With none set (dev only) every request passes. It also
// puts the caller's address in the context, for the limits per address.
func RequireOrigin(secrets ...string) fiber.Handler {
	var accepted [][]byte
	for _, s := range secrets {
		if s != "" {
			accepted = append(accepted, []byte(s))
		}
	}
	return func(c fiber.Ctx) error {
		if len(accepted) == 0 {
			keepIP(c)
			return c.Next()
		}
		got := []byte(c.Get(headerOriginSecret))
		match := 0
		for _, want := range accepted {
			match |= subtle.ConstantTimeCompare(got, want)
		}
		if match != 1 {
			return apperr.Forbidden("forbidden", "Forbidden.")
		}
		c.Locals(viaCloudFront{}, true)
		keepIP(c)
		return c.Next()
	}
}

// keepIP leaves the address out if CloudFront did not send a readable one. The
// fallback would be our own proxy's address, and every user would share its limit.
func keepIP(c fiber.Ctx) {
	ip, ok := viewerIP(c)
	if !ok && !fromCloudFront(c) {
		var err error
		ip, err = netip.ParseAddr(c.IP())
		ok = err == nil
	}
	if ok {
		c.SetContext(caller.WithIP(c.Context(), ip))
	}
}

// clientIP returns the caller's address for the log line, or the nearest one known.
func clientIP(c fiber.Ctx) string {
	if ip, ok := viewerIP(c); ok {
		return ip.String()
	}
	return c.IP()
}

// viewerIP reads the address CloudFront saw. The header is believed only after the
// origin check; otherwise anyone could send it.
func viewerIP(c fiber.Ctx) (netip.Addr, bool) {
	if !fromCloudFront(c) {
		return netip.Addr{}, false
	}
	// "203.0.113.7:4711"; IPv6 has no brackets: "2001:db8::1:4711".
	addr := c.Get(headerViewerAddress)
	port := strings.LastIndexByte(addr, ':')
	if port < 0 {
		return netip.Addr{}, false
	}
	ip, err := netip.ParseAddr(addr[:port])
	return ip.Unmap(), err == nil
}

func fromCloudFront(c fiber.Ctx) bool {
	ok, _ := c.Locals(viaCloudFront{}).(bool)
	return ok
}
