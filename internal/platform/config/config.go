// Package config reads every setting once at startup and checks it. Locally
// settings come from .env (see .env.example); on AWS from Lambda variables and,
// for secrets, SSM Parameter Store.
package config

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"net/mail"
	"net/url"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"github.com/caarlos0/env/v11"
	"github.com/joho/godotenv"

	"github.com/sangh-social/monolith-backend/internal/platform/appversion"
)

// minSecret is the shortest header secret staging and production accept.
const minSecret = 32

// Config holds every setting the program reads. A new setting needs a line in
// .env.example; a test checks this.
type Config struct {
	Env       Environment `env:"APP_ENV,required"`
	LogLevel  slog.Level  `env:"LOG_LEVEL" envDefault:"info"`
	LogFormat LogFormat   `env:"LOG_FORMAT" envDefault:"json"`

	// Host and Port are where the HTTP server listens. An empty Host means every
	// network interface.
	Host string `env:"HOST"`
	Port uint16 `env:"PORT" envDefault:"8080"`

	// JWTKey signs access tokens. JWTKeyPrevious is still accepted when
	// checking them, so the key can change without signing everyone out.
	JWTKey         Key `env:"JWT_KEY,required"`
	JWTKeyPrevious Key `env:"JWT_KEY_PREVIOUS"`

	// OriginSecret is the header value CloudFront adds to every request.
	// OriginSecretPrevious is still accepted while it changes.
	OriginSecret         Secret `env:"ORIGIN_SECRET"`
	OriginSecretPrevious Secret `env:"ORIGIN_SECRET_PREVIOUS"`

	// DatabaseURL signs in as sangh_app, which cannot change the schema.
	DatabaseURL Secret `env:"DATABASE_URL,required"`

	// InternalSecret opens the internal routes. Unset keeps them closed.
	InternalSecret Secret `env:"INTERNAL_SECRET"`

	// QueueURL is the SQS queue that starts the worker. Unset runs event handlers
	// in this process, right after the commit.
	QueueURL string `env:"QUEUE_URL"`

	// MailFrom is the sender of our emails. Unset writes emails to the log instead,
	// login codes included.
	MailFrom string `env:"MAIL_FROM"`

	// ReviewAccountEmail signs in with ReviewAccountCode instead of an emailed code,
	// for the people who review the app for the stores. Set both or neither.
	ReviewAccountEmail string `env:"REVIEW_ACCOUNT_EMAIL"`
	ReviewAccountCode  Secret `env:"REVIEW_ACCOUNT_CODE"`

	// GoogleClientIDs are the apps whose Google sign-ins are accepted. Unset turns
	// Google sign-in off.
	GoogleClientIDs []string `env:"GOOGLE_CLIENT_IDS"`

	// Sign in with Apple. Set every one or none, which turns it off. ApplePrivateKey
	// proves to Apple who we are. AppleTokenKey encrypts the refresh tokens Apple
	// gives us; ones encrypted with AppleTokenKeyPrevious can still be read.
	AppleClientID         string     `env:"APPLE_CLIENT_ID"`
	AppleTeamID           string     `env:"APPLE_TEAM_ID"`
	AppleKeyID            string     `env:"APPLE_KEY_ID"`
	ApplePrivateKey       SigningKey `env:"APPLE_PRIVATE_KEY"`
	AppleTokenKey         Key        `env:"APPLE_TOKEN_KEY"`
	AppleTokenKeyPrevious Key        `env:"APPLE_TOKEN_KEY_PREVIOUS"`

	// Apps below the minimum must update before they are served. Apps below the
	// latest offer an update.
	AndroidMinVersion    appversion.Version `env:"ANDROID_MIN_VERSION" envDefault:"0.0.0"`
	AndroidLatestVersion appversion.Version `env:"ANDROID_LATEST_VERSION" envDefault:"0.0.0"`
	IOSMinVersion        appversion.Version `env:"IOS_MIN_VERSION" envDefault:"0.0.0"`
	IOSLatestVersion     appversion.Version `env:"IOS_LATEST_VERSION" envDefault:"0.0.0"`
}

// Migrate holds the settings of `sangh migrate`. They are separate so that the
// API never holds the login that can change the schema.
type Migrate struct {
	Env         Environment `env:"APP_ENV,required"`
	LogLevel    slog.Level  `env:"LOG_LEVEL" envDefault:"info"`
	LogFormat   LogFormat   `env:"LOG_FORMAT" envDefault:"json"`
	DatabaseURL Secret      `env:"MIGRATOR_DATABASE_URL,required"`
}

// AllowsDown reports whether migrations may be undone. On live data that can
// lose it, so staging and production fix mistakes with a new migration.
func (m Migrate) AllowsDown() bool { return !m.Env.deployed() }

// Environment says where the program runs. Only this package may branch on it:
// every other difference between environments is a setting of its own.
type Environment string

// The three environments.
const (
	Dev        Environment = "dev"
	Staging    Environment = "staging"
	Production Environment = "production"
)

// UnmarshalText accepts only the three known environments.
func (e *Environment) UnmarshalText(text []byte) error {
	switch v := Environment(text); v {
	case Dev, Staging, Production:
		*e = v
		return nil
	default:
		return fmt.Errorf("%q is not dev, staging or production", text)
	}
}

func (e Environment) deployed() bool { return e == Staging || e == Production }

// LogFormat is how log lines are written.
type LogFormat string

// The two log formats.
const (
	LogText LogFormat = "text"
	LogJSON LogFormat = "json"
)

// UnmarshalText accepts only the two known formats.
func (f *LogFormat) UnmarshalText(text []byte) error {
	switch v := LogFormat(text); v {
	case LogText, LogJSON:
		*f = v
		return nil
	default:
		return fmt.Errorf("%q is not text or json", text)
	}
}

// Load reads and checks the settings. Its error lists every problem.
func Load(ctx context.Context) (Config, error) {
	return load(ctx, env.ToMap(os.Environ()), ".env", fetchSSM)
}

// LoadMigrate reads and checks the settings of `sangh migrate`. It never reads
// SSM: whoever runs it passes the login, and needs none of the app's secrets.
func LoadMigrate() (Migrate, error) {
	return loadMigrate(env.ToMap(os.Environ()), ".env")
}

func loadMigrate(vars map[string]string, dotenv string) (Migrate, error) {
	vars, err := withDotenv(vars, dotenv)
	if err != nil {
		return Migrate{}, err
	}
	m, errs := parse[Migrate](vars)
	errs = append(errs, checkDatabaseURL("MIGRATOR_DATABASE_URL", m.DatabaseURL, m.Env)...)
	if err := errors.Join(errs...); err != nil {
		return Migrate{}, err
	}
	return m, nil
}

// fetchFunc returns the secrets stored for an environment, by variable name.
type fetchFunc func(context.Context, Environment) (map[string]string, error)

// load merges the sources in a map, never in the process environment, so child
// processes do not inherit the secrets.
func load(ctx context.Context, vars map[string]string, dotenv string, fetch fetchFunc) (Config, error) {
	vars, err := withDotenv(vars, dotenv)
	if err != nil {
		return Config{}, err
	}

	if e := Environment(vars["APP_ENV"]); e.deployed() {
		secrets, err := fetch(ctx, e)
		if err != nil {
			return Config{}, fmt.Errorf("load secrets for %s: %w", e, err)
		}
		maps.Copy(vars, secrets)
		vars["APP_ENV"] = string(e) // a stored parameter cannot switch the environment
		dropEmpty(vars)
	}

	c, errs := parse[Config](vars)
	errs = append(errs, checkDatabaseURL("DATABASE_URL", c.DatabaseURL, c.Env)...)
	errs = append(errs, c.checkVersions()...)
	errs = append(errs, c.checkEmail()...)
	errs = append(errs, c.checkGoogle()...)
	errs = append(errs, c.checkApple(vars)...)
	errs = append(errs, c.unsafe()...)
	if err := errors.Join(errs...); err != nil {
		return Config{}, err
	}
	return c, nil
}

// withDotenv returns a copy of vars, with the settings file added when APP_ENV
// is unset. AWS always sets APP_ENV, so it never reads a stray .env.
func withDotenv(vars map[string]string, path string) (map[string]string, error) {
	vars = maps.Clone(vars)
	dropEmpty(vars)
	if vars["APP_ENV"] != "" {
		return vars, nil
	}
	file, err := readDotenv(path)
	if err != nil {
		return nil, err
	}
	maps.Copy(file, vars) // variables already set win
	dropEmpty(file)
	return file, nil
}

// parse fills a settings struct and lists every problem.
func parse[T any](vars map[string]string) (T, []error) {
	var settings T
	err := env.ParseWithOptions(&settings, env.Options{Environment: vars})
	return settings, describe[T](err)
}

// dropEmpty makes a variable set to nothing or only spaces, as in "JWT_KEY=",
// count as unset.
func dropEmpty(vars map[string]string) {
	maps.DeleteFunc(vars, func(_, v string) bool { return strings.TrimSpace(v) == "" })
}

func readDotenv(path string) (map[string]string, error) {
	vars, err := godotenv.Read(path)
	var pathErr *fs.PathError
	switch {
	case err == nil:
		return vars, nil
	case errors.Is(err, fs.ErrNotExist):
		return map[string]string{}, nil
	case errors.As(err, &pathErr):
		return nil, fmt.Errorf("read settings file: %w", err)
	default:
		// The library quotes the bad line, which may hold a secret.
		return nil, fmt.Errorf("%s has a line that is not NAME=value", path)
	}
}

// checkDatabaseURL never quotes the address, which holds a password. A missing
// one is already reported.
func checkDatabaseURL(name string, address Secret, e Environment) []error {
	if !address.IsSet() {
		return nil
	}
	u, err := url.Parse(address.Reveal())
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") || u.Host == "" {
		return []error{fmt.Errorf("%s is not a postgres:// address", name)}
	}
	// Weaker modes may fall back to plain text or accept any certificate.
	if e.deployed() && !slices.Equal(u.Query()["sslmode"], []string{"verify-full"}) {
		return []error{fmt.Errorf("%s needs sslmode=verify-full in %s", name, e)}
	}
	return nil
}

// checkVersions refuses a minimum above the latest version: every app would be
// told to update to a version that does not exist.
func (c Config) checkVersions() []error {
	var errs []error
	if c.AndroidLatestVersion.Less(c.AndroidMinVersion) {
		errs = append(errs, errors.New("ANDROID_MIN_VERSION is above ANDROID_LATEST_VERSION"))
	}
	if c.IOSLatestVersion.Less(c.IOSMinVersion) {
		errs = append(errs, errors.New("IOS_MIN_VERSION is above IOS_LATEST_VERSION"))
	}
	return errs
}

var (
	sixDigits = regexp.MustCompile(`^[0-9]{6}$`)
	// plainAddress has no display name: it must equal what the reviewer types.
	plainAddress = regexp.MustCompile(`^[!-;=?A-~]+@[A-Za-z0-9-]+(\.[A-Za-z0-9-]+)+$`)
)

func (c Config) checkEmail() []error {
	var errs []error
	if c.MailFrom != "" && !isAddress(c.MailFrom) {
		errs = append(errs, errors.New("MAIL_FROM is not an email address"))
	}
	if (c.ReviewAccountEmail != "") != c.ReviewAccountCode.IsSet() {
		return append(errs, errors.New("REVIEW_ACCOUNT_EMAIL and REVIEW_ACCOUNT_CODE must be set together"))
	}
	if c.ReviewAccountEmail != "" && !plainAddress.MatchString(strings.TrimSpace(c.ReviewAccountEmail)) {
		errs = append(errs, errors.New("REVIEW_ACCOUNT_EMAIL is not a plain email address, such as review@example.com"))
	}
	if c.ReviewAccountCode.IsSet() && !sixDigits.MatchString(c.ReviewAccountCode.Reveal()) {
		errs = append(errs, errors.New("REVIEW_ACCOUNT_CODE is not 6 digits"))
	}
	return errs
}

var (
	googleClientID = regexp.MustCompile(`^[0-9a-z-]+\.apps\.googleusercontent\.com$`)
	appleBundleID  = regexp.MustCompile(`^[A-Za-z0-9-]+(\.[A-Za-z0-9-]+)+$`)
	appleShortID   = regexp.MustCompile(`^[A-Z0-9]{10}$`)
)

// checkGoogle does not quote a bad entry, which may be a client secret.
func (c Config) checkGoogle() []error {
	for _, id := range c.GoogleClientIDs {
		if !googleClientID.MatchString(id) {
			return []error{errors.New("GOOGLE_CLIENT_IDS is not a list such as 1-a.apps.googleusercontent.com,1-b.apps.googleusercontent.com")}
		}
	}
	return nil
}

// checkApple looks for missing settings in vars, because a setting that could not
// be read is unset in c but already reported.
func (c Config) checkApple(vars map[string]string) []error {
	required := []string{"APPLE_CLIENT_ID", "APPLE_TEAM_ID", "APPLE_KEY_ID", "APPLE_PRIVATE_KEY", "APPLE_TOKEN_KEY"}
	isSet := func(name string) bool { return vars[name] != "" }
	if !slices.ContainsFunc(required, isSet) && !isSet("APPLE_TOKEN_KEY_PREVIOUS") {
		return nil
	}
	var errs []error
	for _, name := range required {
		if !isSet(name) {
			errs = append(errs, fmt.Errorf("%s is not set, but other APPLE_ settings are", name))
		}
	}
	if c.AppleClientID != "" && !appleBundleID.MatchString(c.AppleClientID) {
		errs = append(errs, errors.New("APPLE_CLIENT_ID is not a bundle id, such as com.example.app"))
	}
	if c.AppleTeamID != "" && !appleShortID.MatchString(c.AppleTeamID) {
		errs = append(errs, errors.New("APPLE_TEAM_ID is not 10 capital letters and digits"))
	}
	if c.AppleKeyID != "" && !appleShortID.MatchString(c.AppleKeyID) {
		errs = append(errs, errors.New("APPLE_KEY_ID is not 10 capital letters and digits"))
	}
	return errs
}

func isAddress(s string) bool {
	_, err := mail.ParseAddress(s)
	return err == nil
}

// AllowsDevToken reports whether `sangh token` may sign in as anyone.
func (c Config) AllowsDevToken() bool { return c.Env == Dev }

// unsafe lists settings that staging and production refuse.
func (c Config) unsafe() []error {
	if !c.Env.deployed() {
		return nil
	}
	var errs []error
	if !c.OriginSecret.IsSet() {
		errs = append(errs, fmt.Errorf("ORIGIN_SECRET is required in %s", c.Env))
	} else if len(c.OriginSecret.Reveal()) < minSecret {
		errs = append(errs, fmt.Errorf("ORIGIN_SECRET needs at least %d characters in %s", minSecret, c.Env))
	}
	if c.OriginSecretPrevious.IsSet() && len(c.OriginSecretPrevious.Reveal()) < minSecret {
		errs = append(errs, fmt.Errorf("ORIGIN_SECRET_PREVIOUS needs at least %d characters in %s", minSecret, c.Env))
	}
	if len(c.InternalSecret.Reveal()) < minSecret {
		errs = append(errs, fmt.Errorf("INTERNAL_SECRET needs at least %d characters in %s", minSecret, c.Env))
	}
	// In-process, a failed job would wait for the daily sweep.
	if u, err := url.Parse(c.QueueURL); err != nil || u.Scheme != "https" || u.Host == "" {
		errs = append(errs, fmt.Errorf("QUEUE_URL needs an https:// address in %s", c.Env))
	}
	if c.MailFrom == "" { // the log would hold login codes
		errs = append(errs, fmt.Errorf("MAIL_FROM is required in %s", c.Env))
	}
	if c.JWTKey.isExample() {
		errs = append(errs, fmt.Errorf("JWT_KEY is the public example key, refused in %s", c.Env))
	}
	if c.JWTKeyPrevious.isExample() {
		errs = append(errs, fmt.Errorf("JWT_KEY_PREVIOUS is the public example key, refused in %s", c.Env))
	}
	if c.AppleTokenKey.isExample() {
		errs = append(errs, fmt.Errorf("APPLE_TOKEN_KEY is the public example key, refused in %s", c.Env))
	}
	if c.AppleTokenKeyPrevious.isExample() {
		errs = append(errs, fmt.Errorf("APPLE_TOKEN_KEY_PREVIOUS is the public example key, refused in %s", c.Env))
	}
	// Changing the JWT_KEY would then lose the stored tokens.
	if c.AppleTokenKey.IsSet() && bytes.Equal(c.AppleTokenKey.Reveal(), c.JWTKey.Reveal()) {
		errs = append(errs, fmt.Errorf("APPLE_TOKEN_KEY is the same as JWT_KEY, refused in %s", c.Env))
	}
	return errs
}

// describe rewrites the library's errors to name the variable, not the Go field.
func describe[T any](err error) []error {
	if err == nil {
		return nil
	}
	var all env.AggregateError
	if !errors.As(err, &all) {
		return []error{err}
	}
	errs := make([]error, 0, len(all.Errors))
	for _, e := range all.Errors {
		var missing env.VarIsNotSetError
		var bad env.ParseError
		switch {
		case errors.As(e, &missing) && missing.Key == "APP_ENV":
			e = errors.New("APP_ENV is not set (for local work, copy .env.example to .env)")
		case errors.As(e, &missing):
			e = fmt.Errorf("%s is not set", missing.Key)
		case errors.As(e, &bad):
			e = fmt.Errorf("%s: %w", variable[T](bad.Name), bad.Err)
		}
		errs = append(errs, e)
	}
	return errs
}

// variable returns the environment variable a field of T is read from.
func variable[T any](field string) string {
	f, ok := reflect.TypeFor[T]().FieldByName(field)
	if !ok {
		return field
	}
	name, _, _ := strings.Cut(f.Tag.Get("env"), ",")
	return name
}
