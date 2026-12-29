package logging

import (
	"log/slog"
	"slices"
	"strings"
)

const redactedText = "[redacted]"

// Names are compared in lower case, without "_", "-", "." and spaces.
var (
	sensitiveParts = []string{
		"token", "password", "secret", "authorization", "cookie", "email",
		"apikey", "privatekey", "jwtkey",
	}
	sensitiveNames = []string{"otp", "body"}
	// Every other name ending in "code" may be a login or invite code.
	safeCodes = []string{"errorcode", "statuscode", "exitcode"}

	separators = strings.NewReplacer("_", "", "-", "", ".", "", " ", "")
)

// redact blanks fields whose name, or whose group's name, is sensitive. It is a
// safety net only: it cannot see inside messages, errors or whole structs.
func redact(groups []string, a slog.Attr) slog.Attr {
	if sensitive(a.Key) || slices.ContainsFunc(groups, sensitive) {
		return slog.String(a.Key, redactedText)
	}
	return a
}

func sensitive(name string) bool {
	name = separators.Replace(strings.ToLower(name))
	return slices.Contains(sensitiveNames, name) ||
		strings.HasSuffix(name, "code") && !slices.Contains(safeCodes, name) ||
		slices.ContainsFunc(sensitiveParts, func(part string) bool { return strings.Contains(name, part) })
}
