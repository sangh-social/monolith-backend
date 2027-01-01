package config

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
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

const queueURL = "https://sqs.ap-southeast-1.amazonaws.com/1/jobs"

const (
	localDB  = "postgres://app:hunter2@localhost/sangh"                          //nolint:gosec // fake
	remoteDB = "postgres://app:hunter2@db.example.com/sangh?sslmode=verify-full" //nolint:gosec // fake
)

var headerSecret = strings.Repeat("s", minSecret)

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
	c, err := load(t.Context(), map[string]string{"APP_ENV": "dev", "JWT_KEY": testKey("a"), "DATABASE_URL": localDB}, missingFile(t), noSSM(t))
	require.NoError(t, err)
	require.Equal(t, Dev, c.Env)
	require.Equal(t, slog.LevelInfo, c.LogLevel)
	require.Equal(t, LogJSON, c.LogFormat)
	require.Equal(t, strings.Repeat("a", 32), string(c.JWTKey.Reveal()))
	require.False(t, c.JWTKeyPrevious.IsSet())
	require.False(t, c.OriginSecret.IsSet())
	require.False(t, c.OriginSecretPrevious.IsSet())
	require.False(t, c.InternalSecret.IsSet())
	require.Equal(t, localDB, c.DatabaseURL.Reveal())
	require.Empty(t, c.Host)
	require.Empty(t, c.QueueURL, "handlers run in-process")
	require.Empty(t, c.GoogleClientIDs, "Google sign-in is off")
	require.Empty(t, c.AppleClientID, "Apple sign-in is off")
	require.Equal(t, uint16(8080), c.Port)
	require.Equal(t, "0.0.0", c.AndroidMinVersion.String())
	require.Equal(t, "0.0.0", c.IOSLatestVersion.String())
}

func TestLoadAppVersions(t *testing.T) {
	t.Parallel()
	vars := map[string]string{
		"APP_ENV": "dev", "JWT_KEY": testKey("a"), "DATABASE_URL": localDB,
		"ANDROID_MIN_VERSION": "1.9.0", "ANDROID_LATEST_VERSION": "1.10.0",
		"IOS_MIN_VERSION": "1.4.0", "IOS_LATEST_VERSION": "1.4.0",
	}
	c, err := load(t.Context(), vars, missingFile(t), noSSM(t))
	require.NoError(t, err)
	require.Equal(t, "1.9.0", c.AndroidMinVersion.String())
	require.Equal(t, "1.10.0", c.AndroidLatestVersion.String())

	vars["ANDROID_LATEST_VERSION"] = "latest"
	vars["IOS_MIN_VERSION"] = "1.4.1"
	_, err = load(t.Context(), vars, missingFile(t), noSSM(t))
	require.ErrorContains(t, err, `ANDROID_LATEST_VERSION: "latest" is not a version such as 1.4.0`)
	require.ErrorContains(t, err, "IOS_MIN_VERSION is above IOS_LATEST_VERSION")
}

func TestLoadEmailSettings(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ from, email, code, want string }{
		"with a name":   {"Sangh <login@example.com>", "review@example.com", "012345", ""},
		"unset":         {"", "", "", ""},
		"bad addresses": {"login", "review", "012345", "MAIL_FROM is not an email address\nREVIEW_ACCOUNT_EMAIL is not a plain email address, such as review@example.com"},
		"review name":   {"", "Review <review@example.com>", "012345", "REVIEW_ACCOUNT_EMAIL is not a plain email address, such as review@example.com"},
		"review host":   {"", "review@localhost", "012345", "REVIEW_ACCOUNT_EMAIL is not a plain email address, such as review@example.com"},
		"no code":       {"", "review@example.com", "", "REVIEW_ACCOUNT_EMAIL and REVIEW_ACCOUNT_CODE must be set together"},
		"no email":      {"", "", "012345", "REVIEW_ACCOUNT_EMAIL and REVIEW_ACCOUNT_CODE must be set together"},
		"long code":     {"", "review@example.com", "0123456", "REVIEW_ACCOUNT_CODE is not 6 digits"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c, err := load(t.Context(), map[string]string{
				"APP_ENV": "dev", "JWT_KEY": testKey("a"), "DATABASE_URL": localDB,
				"MAIL_FROM": tc.from, "REVIEW_ACCOUNT_EMAIL": tc.email, "REVIEW_ACCOUNT_CODE": tc.code,
			}, missingFile(t), noSSM(t))
			if tc.want != "" {
				require.EqualError(t, err, tc.want)
				return
			}
			require.NoError(t, err)
			require.True(t, c.AllowsDevToken())
			require.Equal(t, tc.code, c.ReviewAccountCode.Reveal())
		})
	}
}

func appleVars(t *testing.T) map[string]string {
	t.Helper()
	return map[string]string{
		"APP_ENV": "dev", "JWT_KEY": testKey("a"), "DATABASE_URL": localDB,
		"APPLE_CLIENT_ID": "com.example.sangh", "APPLE_TEAM_ID": "TEAM123456", "APPLE_KEY_ID": "KEY1234567",
		"APPLE_PRIVATE_KEY": p8(t, elliptic.P256()), "APPLE_TOKEN_KEY": testKey("b"), "APPLE_TOKEN_KEY_PREVIOUS": testKey("c"),
	}
}

// p8 returns a new key in the form Apple gives it.
func p8(t *testing.T, curve elliptic.Curve) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(curve, rand.Reader)
	require.NoError(t, err)
	raw, err := x509.MarshalPKCS8PrivateKey(key)
	require.NoError(t, err)
	return string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: raw}))
}

func TestLoadAppleSettings(t *testing.T) {
	t.Parallel()
	c, err := load(t.Context(), appleVars(t), missingFile(t), noSSM(t))
	require.NoError(t, err)
	require.NotNil(t, c.ApplePrivateKey.Reveal())

	for name, tc := range map[string]struct {
		change map[string]string
		want   string
	}{
		"only one": {
			map[string]string{"APPLE_CLIENT_ID": "", "APPLE_TEAM_ID": "", "APPLE_PRIVATE_KEY": "", "APPLE_TOKEN_KEY": "", "APPLE_TOKEN_KEY_PREVIOUS": ""},
			"APPLE_CLIENT_ID is not set, but other APPLE_ settings are\nAPPLE_TEAM_ID is not set, but other APPLE_ settings are\n" +
				"APPLE_PRIVATE_KEY is not set, but other APPLE_ settings are\nAPPLE_TOKEN_KEY is not set, but other APPLE_ settings are",
		},
		"every one wrong": {
			map[string]string{"APPLE_CLIENT_ID": "sangh", "APPLE_TEAM_ID": "team", "APPLE_KEY_ID": "key", "APPLE_PRIVATE_KEY": "hunter2", "APPLE_TOKEN_KEY": "aHVudGVyMg=="}, //nolint:gosec // fake
			"APPLE_PRIVATE_KEY: not the text of a .p8 file\nAPPLE_TOKEN_KEY: decodes to 7 bytes, needs at least 32\n" +
				"APPLE_CLIENT_ID is not a bundle id, such as com.example.app\n" +
				"APPLE_TEAM_ID is not 10 capital letters and digits\nAPPLE_KEY_ID is not 10 capital letters and digits",
		},
		"another kind of key": {
			map[string]string{"APPLE_PRIVATE_KEY": p8(t, elliptic.P384())},
			"APPLE_PRIVATE_KEY: not an ES256 private key",
		},
		"a broken key": {
			map[string]string{"APPLE_PRIVATE_KEY": "-----BEGIN PRIVATE KEY-----\naHVudGVyMg==\n-----END PRIVATE KEY-----\n"},
			"APPLE_PRIVATE_KEY: not an ES256 private key",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			vars := appleVars(t)
			maps.Copy(vars, tc.change)
			_, err := load(t.Context(), vars, missingFile(t), noSSM(t))
			require.EqualError(t, err, tc.want)
		})
	}
}

// The .p8 file goes on one line in .env, as .env.example says.
func TestLoadAppleKeyFromDotenv(t *testing.T) {
	t.Parallel()
	vars := appleVars(t)
	var file strings.Builder
	for name, value := range vars {
		file.WriteString(name + `="` + strings.ReplaceAll(value, "\n", `\n`) + "\"\n")
	}
	c, err := load(t.Context(), nil, writeDotenv(t, file.String()), noSSM(t))
	require.NoError(t, err)
	require.NotNil(t, c.ApplePrivateKey.Reveal())
}

func TestLoadGoogleClientIDs(t *testing.T) {
	t.Parallel()
	const ios, web = "1-ios.apps.googleusercontent.com", "1-web.apps.googleusercontent.com"
	for ids, ok := range map[string]bool{
		ios: true, ios + "," + web: true, ios + ", " + web: false, ios + ",": false, "GOCSPX-hunter2": false,
	} {
		c, err := load(t.Context(), map[string]string{
			"APP_ENV": "dev", "JWT_KEY": testKey("a"), "DATABASE_URL": localDB, "GOOGLE_CLIENT_IDS": ids,
		}, missingFile(t), noSSM(t))
		if !ok {
			require.ErrorContains(t, err, "GOOGLE_CLIENT_IDS is not a list", ids)
			require.NotContains(t, err.Error(), "hunter2")
			continue
		}
		require.NoError(t, err)
		require.Equal(t, strings.Split(ids, ","), c.GoogleClientIDs)
	}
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
		"DATABASE_URL":     localDB,
	}, missingFile(t), ssmReturns(nil))
	require.Error(t, err)
	t.Logf("printed as:\n%v", err)

	lines := strings.Split(err.Error(), "\n")
	require.Len(t, lines, 9)
	for i, prefix := range []string{"LOG_LEVEL: ", "LOG_FORMAT: ", "JWT_KEY: ", "JWT_KEY_PREVIOUS: ", "DATABASE_URL ", "ORIGIN_SECRET ", "INTERNAL_SECRET ", "QUEUE_URL ", "MAIL_FROM "} {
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
			require.EqualError(t, err, "APP_ENV is not set (for local work, copy .env.example to .env)\nJWT_KEY is not set\nDATABASE_URL is not set")
		})
	}
}

func TestLoadRejectsUnknownEnvironment(t *testing.T) {
	t.Parallel()
	_, err := load(t.Context(), map[string]string{"APP_ENV": "prod", "JWT_KEY": testKey("a"), "DATABASE_URL": localDB}, missingFile(t), noSSM(t))
	require.EqualError(t, err, `APP_ENV: "prod" is not dev, staging or production`)
}

func TestLoadDotenv(t *testing.T) {
	t.Parallel()
	path := writeDotenv(t, "APP_ENV=dev\nLOG_LEVEL=debug\nLOG_FORMAT=text\nJWT_KEY="+testKey("a")+"\nDATABASE_URL="+localDB+"\n")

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
		require.EqualError(t, err, "JWT_KEY is not set\nDATABASE_URL is not set")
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
				return map[string]string{"APP_ENV": "dev", "JWT_KEY": testKey("b"), "ORIGIN_SECRET": headerSecret + "\n", "INTERNAL_SECRET": headerSecret, "DATABASE_URL": remoteDB, "QUEUE_URL": queueURL, "MAIL_FROM": "login@example.com"}, nil
			})
			require.NoError(t, err)
			require.Equal(t, e, asked)
			require.Equal(t, e, c.Env, "SSM cannot change the environment")
			require.Equal(t, strings.Repeat("b", 32), string(c.JWTKey.Reveal()), "SSM wins")
			require.Equal(t, headerSecret, c.OriginSecret.Reveal(), "the newline is dropped")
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

func TestAppleTokenKeysRefusedWhenDeployed(t *testing.T) {
	t.Parallel()
	example, err := godotenv.Read(examplePath)
	require.NoError(t, err)
	for name, tc := range map[string]struct{ key, previous, want string }{
		"example":          {example["JWT_KEY"], testKey("c"), "APPLE_TOKEN_KEY is the public example key, refused in production"},
		"example previous": {testKey("b"), example["JWT_KEY"], "APPLE_TOKEN_KEY_PREVIOUS is the public example key, refused in production"},
		"same as JWT_KEY":  {testKey("a"), testKey("c"), "APPLE_TOKEN_KEY is the same as JWT_KEY, refused in production"},
		"its own":          {testKey("b"), testKey("c"), ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			vars := appleVars(t)
			maps.Copy(vars, map[string]string{
				"APP_ENV": "production", "DATABASE_URL": remoteDB, "ORIGIN_SECRET": headerSecret, "INTERNAL_SECRET": headerSecret,
				"QUEUE_URL": queueURL, "MAIL_FROM": "login@example.com",
				"APPLE_TOKEN_KEY": tc.key, "APPLE_TOKEN_KEY_PREVIOUS": tc.previous,
			})
			_, err := load(t.Context(), vars, missingFile(t), ssmReturns(nil))
			if tc.want == "" {
				require.NoError(t, err)
				return
			}
			require.EqualError(t, err, tc.want)
		})
	}
}

func TestShortSecretsRefusedWhenDeployed(t *testing.T) {
	t.Parallel()
	_, err := load(t.Context(), map[string]string{
		"APP_ENV": "production", "JWT_KEY": testKey("a"), "ORIGIN_SECRET": headerSecret[1:],
		"ORIGIN_SECRET_PREVIOUS": headerSecret[1:], "INTERNAL_SECRET": headerSecret[1:], "DATABASE_URL": remoteDB, "QUEUE_URL": queueURL, "MAIL_FROM": "login@example.com",
	}, missingFile(t), ssmReturns(nil))
	require.EqualError(t, err, "ORIGIN_SECRET needs at least 32 characters in production\n"+
		"ORIGIN_SECRET_PREVIOUS needs at least 32 characters in production\n"+
		"INTERNAL_SECRET needs at least 32 characters in production")
}

func TestEnvExample(t *testing.T) {
	t.Parallel()
	example, err := godotenv.Read(examplePath)
	require.NoError(t, err)

	var settings []string
	for f := range reflect.TypeFor[Config]().Fields() {
		require.NotEmpty(t, f.Tag.Get("env"), "%s has no env tag", f.Name)
		settings = append(settings, variable[Config](f.Name))
	}
	for f := range reflect.TypeFor[Migrate]().Fields() {
		// The rest are also in Config.
		if name := variable[Migrate](f.Name); !slices.Contains(settings, name) {
			settings = append(settings, name)
		}
	}
	require.ElementsMatch(t, settings, slices.Collect(maps.Keys(example)),
		".env.example must list exactly the settings in Config and Migrate")

	c, err := load(t.Context(), nil, examplePath, noSSM(t))
	require.NoError(t, err)
	require.Equal(t, Dev, c.Env)
	require.Equal(t, slog.LevelDebug, c.LogLevel)
	require.Equal(t, LogText, c.LogFormat)
	require.Equal(t, "127.0.0.1", c.Host, "local work is not open to the network")

	m, err := loadMigrate(nil, examplePath)
	require.NoError(t, err)
	require.True(t, m.AllowsDown())
	require.NotEqual(t, c.DatabaseURL.Reveal(), m.DatabaseURL.Reveal())
}

func TestDatabaseURL(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ env, address, want string }{
		"dev needs no TLS":       {"dev", localDB, ""},
		"not an address":         {"dev", "hunter2", "MIGRATOR_DATABASE_URL is not a postgres:// address"},
		"broken address":         {"dev", "postgres://a:hunter2@h:port/x", "MIGRATOR_DATABASE_URL is not a postgres:// address"},
		"another database":       {"dev", "mysql://a:hunter2@h/x", "MIGRATOR_DATABASE_URL is not a postgres:// address"},
		"verified":               {"production", remoteDB, ""},
		"no sslmode":             {"staging", localDB, "MIGRATOR_DATABASE_URL needs sslmode=verify-full in staging"},
		"unverified certificate": {"production", localDB + "?sslmode=require", "MIGRATOR_DATABASE_URL needs sslmode=verify-full in production"},
		"two values":             {"production", remoteDB + "&sslmode=disable", "MIGRATOR_DATABASE_URL needs sslmode=verify-full in production"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m, err := loadMigrate(map[string]string{"APP_ENV": tc.env, "MIGRATOR_DATABASE_URL": tc.address}, missingFile(t))
			if tc.want != "" {
				require.EqualError(t, err, tc.want)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.env == "dev", m.AllowsDown())
		})
	}
}
