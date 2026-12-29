// Package logging builds the program's slog logger. Lines go to standard output,
// which Lambda sends to CloudWatch.
package logging

import (
	"io"
	"log/slog"
)

// New returns a logger that writes readable text when format is "text", and one
// JSON object per line otherwise. Every line has the version. Lines logged with
// a context also have its request fields, and sensitive fields are blanked.
func New(w io.Writer, level slog.Level, format, version string) *slog.Logger {
	opts := &slog.HandlerOptions{Level: level, ReplaceAttr: redact}
	var h slog.Handler = slog.NewJSONHandler(w, opts)
	if format == "text" {
		h = slog.NewTextHandler(w, opts)
	}
	return slog.New(contextHandler{h}).With("version", version)
}
