package logging

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/require"
)

// logJSON returns the fields of the one line that write logs.
func logJSON(t *testing.T, write func(*slog.Logger)) map[string]any {
	t.Helper()
	var out bytes.Buffer
	write(New(&out, slog.LevelDebug, "json", "abc123"))
	var line map[string]any
	require.NoError(t, json.Unmarshal(out.Bytes(), &line))
	return line
}

func TestFormats(t *testing.T) {
	t.Parallel()
	line := logJSON(t, func(l *slog.Logger) { l.Info("hello", "n", 1) })
	require.Equal(t, "hello", line["msg"])
	require.Equal(t, "INFO", line["level"])
	require.Equal(t, "abc123", line["version"])
	require.Contains(t, line, "time")
	require.NotContains(t, line, "request_id")
	require.NotContains(t, line, "user_id")

	var out bytes.Buffer
	New(&out, slog.LevelInfo, "text", "abc123").Info("hello", "email", "a@example.com")
	require.Contains(t, out.String(), "level=INFO msg=hello version=abc123 email=[redacted]")
}

func TestLevel(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	log := New(&out, slog.LevelInfo, "json", "abc123")
	log.Debug("hidden")
	require.Empty(t, out.String())
	log.Info("shown")
	require.NotEmpty(t, out.String())
}

func TestRequestFields(t *testing.T) {
	t.Parallel()
	ctx := WithUserID(WithRequestID(t.Context(), "req-1"), "user-1")
	require.Equal(t, "req-1", RequestID(ctx))
	require.Empty(t, RequestID(t.Context()))

	for name, write := range map[string]func(*slog.Logger){
		"plain":      func(l *slog.Logger) { l.InfoContext(ctx, "m") },
		"after With": func(l *slog.Logger) { l.With("module", "group").InfoContext(ctx, "m") },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			line := logJSON(t, write)
			require.Equal(t, "req-1", line["request_id"])
			require.Equal(t, "user-1", line["user_id"])
		})
	}

	t.Run("kept after WithGroup", func(t *testing.T) {
		t.Parallel()
		line := logJSON(t, func(l *slog.Logger) { l.WithGroup("g").InfoContext(ctx, "m") })
		require.Equal(t, map[string]any{"request_id": "req-1", "user_id": "user-1"}, line["g"])
	})
}

func TestRedaction(t *testing.T) {
	t.Parallel()
	for _, name := range []string{
		"token", "access_token", "refreshToken", "password", "client_secret", "Authorization",
		"Set-Cookie", "email", "user_email", "code", "login_code", "invite_code", "verification_code", "login.code", "otp",
		"api_key", "private_key", "JWT_KEY_PREVIOUS", "body",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			line := logJSON(t, func(l *slog.Logger) {
				l.With(slog.Group("with", name, "hunter2")).Info("m", name, "hunter2", slog.Group("group", name, "hunter2"))
			})
			require.Equal(t, redactedText, line[name])
			require.Equal(t, map[string]any{name: redactedText}, line["with"])
			require.Equal(t, map[string]any{name: redactedText}, line["group"])
		})
	}

	t.Run("everything in a sensitive group", func(t *testing.T) {
		t.Parallel()
		line := logJSON(t, func(l *slog.Logger) { l.Info("m", slog.Group("token", "raw", "hunter2")) })
		require.Equal(t, map[string]any{"raw": redactedText}, line["token"])
	})
	t.Run("ordinary fields stay readable", func(t *testing.T) {
		t.Parallel()
		line := logJSON(t, func(l *slog.Logger) {
			l.Info("m", "error_code", "handle_taken", "status_code", 409, "operation", "getMe")
		})
		require.Equal(t, "handle_taken", line["error_code"])
		require.InEpsilon(t, 409, line["status_code"], 0)
		require.Equal(t, "getMe", line["operation"])
	})
}
