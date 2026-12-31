package httpx

import (
	"crypto/subtle"
	"net"
	"net/netip"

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

func keepIP(c fiber.Ctx) {
	if ip, err := netip.ParseAddr(clientIP(c)); err == nil {
		c.SetContext(caller.WithIP(c.Context(), ip))
	}
}

// clientIP returns the caller's address. The CloudFront header is believed only
// after the origin check; otherwise anyone could send it.
func clientIP(c fiber.Ctx) string {
	if ok, _ := c.Locals(viaCloudFront{}).(bool); ok {
		// "203.0.113.7:4711"; IPv6 has no brackets: "2001:db8::1:4711".
		addr := c.Get(headerViewerAddress)
		for i := len(addr) - 1; i >= 0; i-- {
			if addr[i] == ':' {
				if ip := net.ParseIP(addr[:i]); ip != nil {
					return ip.String()
				}
				break
			}
		}
	}
	return c.IP()
}
