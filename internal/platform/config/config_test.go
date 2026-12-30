package config

import (
	"context"
	"encoding/base64"
	"errors"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/joho/godotenv"
	"github.com/stretchr/testify/require"
)

const examplePath = "../../../.env.example"

var originSecret = strings.Repeat("s", minOriginSecret)

func testKey(fill string) string {
	return base64.StdEncoding.EncodeToString([]byte(strings.Repeat(fill, 32)))
}

// noSSM fails the test if the secrets are fetched.
func noSSM(t *testing.T) fetchFunc {
	return func(context.Context, Environment) (map[string]string, error) {
		t.Error("SSM must not be called")
		return nil, nil
	}
}

func ssmReturns(vars map[string]string) fetchFunc {
	return func(context.Context, Environment) (map[string]string, error) { return vars, nil }
}

func writeDotenv(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), ".env")
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	return path
}

func missingFile(t *testing.T) string { return filepath.Join(t.TempDir(), ".env") }

func TestLoadDefaults(t *testing.T) {
	t.Parallel()
	c, err := load(t.Context(), map[string]string{"APP_ENV": "dev", "JWT_KEY": testKey("a")}, missingFile(t), noSSM(t))
	require.NoError(t, err)
	require.Equal(t, Dev, c.Env)
	require.Equal(t, slog.LevelInfo, c.LogLevel)
	require.Equal(t, LogJSON, c.LogFormat)
	require.Equal(t, strings.Repeat("a", 32), string(c.JWTKey.Reveal()))
	require.False(t, c.JWTKeyPrevious.IsSet())
	require.False(t, c.OriginSecret.IsSet())
	require.False(t, c.OriginSecretPrevious.IsSet())
	require.Empty(t, c.Host)
	require.Equal(t, uint16(8080), c.Port)
}

func TestLoadListsEveryProblem(t *testing.T) {
	t.Parallel()
	short := base64.StdEncoding.EncodeToString([]byte("too-short"))
	_, err := load(t.Context(), map[string]string{
		"APP_ENV":          "staging",
		"LOG_LEVEL":        "loud",
		"LOG_FORMAT":       "xml",
		"JWT_KEY":          "hunter2-not-base64!",
		"JWT_KEY_PREVIOUS": short,
	}, missingFile(t), ssmReturns(nil))
	require.Error(t, err)
	t.Logf("printed as:\n%v", err)

	lines := strings.Split(err.Error(), "\n")
	require.Len(t, lines, 5)
	for i, prefix := range []string{"LOG_LEVEL: ", "LOG_FORMAT: ", "JWT_KEY: ", "JWT_KEY_PREVIOUS: ", "ORIGIN_SECRET "} {
		require.True(t, strings.HasPrefix(lines[i], prefix), lines[i])
	}
	require.NotContains(t, err.Error(), "hunter2")
	require.NotContains(t, err.Error(), short)
	require.NotContains(t, err.Error(), "too-short")
}

func TestLoadMissingSettings(t *testing.T) {
	t.Parallel()
	for name, vars := range map[string]map[string]string{
		"unset": {},
		"empty": {"APP_ENV": "", "JWT_KEY": ""},
		"blank": {"APP_ENV": " ", "JWT_KEY": "\n"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := load(t.Context(), vars, missingFile(t), noSSM(t))
			require.EqualError(t, err, "APP_ENV is not set (for local work, copy .env.example to .env)\nJWT_KEY is not set")
		})
	}
}

func TestLoadRejectsUnknownEnvironment(t *testing.T) {
	t.Parallel()
	_, err := load(t.Context(), map[string]string{"APP_ENV": "prod", "JWT_KEY": testKey("a")}, missingFile(t), noSSM(t))
	require.EqualError(t, err, `APP_ENV: "prod" is not dev, staging or production`)
}

func TestLoadDotenv(t *testing.T) {
	t.Parallel()
	path := writeDotenv(t, "APP_ENV=dev\nLOG_LEVEL=debug\nLOG_FORMAT=text\nJWT_KEY="+testKey("a")+"\n")

	t.Run("read when APP_ENV is unset, without overriding", func(t *testing.T) {
		t.Parallel()
		vars := map[string]string{"LOG_LEVEL": "warn"}
		c, err := load(t.Context(), vars, path, noSSM(t))
		require.NoError(t, err)
		require.Equal(t, slog.LevelWarn, c.LogLevel)
		require.Equal(t, LogText, c.LogFormat)
		require.Equal(t, map[string]string{"LOG_LEVEL": "warn"}, vars, "the caller's map is unchanged")
	})
	t.Run("ignored when APP_ENV is set", func(t *testing.T) {
		t.Parallel()
		_, err := load(t.Context(), map[string]string{"APP_ENV": "dev"}, path, noSSM(t))
		require.EqualError(t, err, "JWT_KEY is not set")
	})
	t.Run("a broken file does not leak its content", func(t *testing.T) {
		t.Parallel()
		bad := writeDotenv(t, "JWT KEY hunter2\n")
		_, err := load(t.Context(), nil, bad, noSSM(t))
		require.ErrorContains(t, err, "not NAME=value")
		require.NotContains(t, err.Error(), "hunter2")
	})
	t.Run("an unreadable file is an error", func(t *testing.T) {
		t.Parallel()
		_, err := load(t.Context(), nil, t.TempDir(), noSSM(t))
		require.ErrorContains(t, err, "read settings file")
	})
}

func TestLoadSecretsFromSSM(t *testing.T) {
	t.Parallel()
	for _, e := range []Environment{Staging, Production} {
		t.Run(string(e), func(t *testing.T) {
			t.Parallel()
			vars := map[string]string{"APP_ENV": string(e), "JWT_KEY": testKey("a"), "LOG_LEVEL": "debug"}
			var asked Environment
			c, err := load(t.Context(), vars, missingFile(t), func(_ context.Context, e Environment) (map[string]string, error) {
				asked = e
				return map[string]string{"APP_ENV": "dev", "JWT_KEY": testKey("b"), "ORIGIN_SECRET": originSecret + "\n"}, nil
			})
			require.NoError(t, err)
			require.Equal(t, e, asked)
			require.Equal(t, e, c.Env, "SSM cannot change the environment")
			require.Equal(t, strings.Repeat("b", 32), string(c.JWTKey.Reveal()), "SSM wins")
			require.Equal(t, originSecret, c.OriginSecret.Reveal(), "the newline is dropped")
			require.Equal(t, slog.LevelDebug, c.LogLevel)
		})
	}

	t.Run("failure stops loading", func(t *testing.T) {
		t.Parallel()
		boom := errors.New("boom")
		_, err := load(t.Context(), map[string]string{"APP_ENV": "staging"}, missingFile(t),
			func(context.Context, Environment) (map[string]string, error) { return nil, boom })
		require.ErrorIs(t, err, boom)
	})
}

func TestUnsafeValuesRefusedWhenDeployed(t *testing.T) {
	t.Parallel()
	example, err := godotenv.Read(examplePath)
	require.NoError(t, err)
	for _, e := range []Environment{Staging, Production} {
		t.Run(string(e), func(t *testing.T) {
			t.Parallel()
			_, err := load(t.Context(), map[string]string{
				"APP_ENV": string(e), "JWT_KEY": example["JWT_KEY"], "JWT_KEY_PREVIOUS": example["JWT_KEY"],
			}, missingFile(t), ssmReturns(nil))
			require.ErrorContains(t, err, "ORIGIN_SECRET is required in "+string(e))
			require.ErrorContains(t, err, "JWT_KEY is the public example key")
			require.ErrorContains(t, err, "JWT_KEY_PREVIOUS is the public example key")
		})
	}
}

func TestShortOriginSecretRefusedWhenDeployed(t *testing.T) {
	t.Parallel()
	_, err := load(t.Context(), map[string]string{
		"APP_ENV": "production", "JWT_KEY": testKey("a"), "ORIGIN_SECRET": originSecret[1:],
		"ORIGIN_SECRET_PREVIOUS": originSecret[1:],
	}, missingFile(t), ssmReturns(nil))
	require.EqualError(t, err, "ORIGIN_SECRET needs at least 32 characters in production\n"+
		"ORIGIN_SECRET_PREVIOUS needs at least 32 characters in production")
}

func TestEnvExample(t *testing.T) {
	t.Parallel()
	example, err := godotenv.Read(examplePath)
	require.NoError(t, err)

	var settings []string
	for f := range reflect.TypeFor[Config]().Fields() {
		require.NotEmpty(t, f.Tag.Get("env"), "%s has no env tag", f.Name)
		settings = append(settings, variable(f.Name))
	}
	require.ElementsMatch(t, settings, slices.Collect(maps.Keys(example)),
		".env.example must list exactly the settings in Config")

	c, err := load(t.Context(), nil, examplePath, noSSM(t))
	require.NoError(t, err)
	require.Equal(t, Dev, c.Env)
	require.Equal(t, slog.LevelDebug, c.LogLevel)
	require.Equal(t, LogText, c.LogFormat)
	require.Equal(t, "127.0.0.1", c.Host, "local work is not open to the network")
}
