// Package config reads every setting once at startup and checks it. Locally
// settings come from .env (see .env.example); on AWS from Lambda variables and,
// for secrets, SSM Parameter Store.
package config

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"reflect"
	"strings"

	"github.com/caarlos0/env/v11"
	"github.com/joho/godotenv"
)

// minOriginSecret is the shortest origin secret staging and production accept.
const minOriginSecret = 32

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
}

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

// fetchFunc returns the secrets stored for an environment, by variable name.
type fetchFunc func(context.Context, Environment) (map[string]string, error)

// load merges the sources in a map, never in the process environment, so child
// processes do not inherit the secrets.
func load(ctx context.Context, vars map[string]string, dotenv string, fetch fetchFunc) (Config, error) {
	vars = maps.Clone(vars)
	dropEmpty(vars)

	// AWS always sets APP_ENV, so it never reads a stray .env.
	if vars["APP_ENV"] == "" {
		file, err := readDotenv(dotenv)
		if err != nil {
			return Config{}, err
		}
		maps.Copy(file, vars) // variables already set win
		vars = file
		dropEmpty(vars)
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

	var c Config
	err := env.ParseWithOptions(&c, env.Options{Environment: vars})
	if err := errors.Join(append(describe(err), c.unsafe()...)...); err != nil {
		return Config{}, err
	}
	return c, nil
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

// unsafe lists settings that staging and production refuse.
func (c Config) unsafe() []error {
	if !c.Env.deployed() {
		return nil
	}
	var errs []error
	if !c.OriginSecret.IsSet() {
		errs = append(errs, fmt.Errorf("ORIGIN_SECRET is required in %s", c.Env))
	} else if len(c.OriginSecret.Reveal()) < minOriginSecret {
		errs = append(errs, fmt.Errorf("ORIGIN_SECRET needs at least %d characters in %s", minOriginSecret, c.Env))
	}
	if c.OriginSecretPrevious.IsSet() && len(c.OriginSecretPrevious.Reveal()) < minOriginSecret {
		errs = append(errs, fmt.Errorf("ORIGIN_SECRET_PREVIOUS needs at least %d characters in %s", minOriginSecret, c.Env))
	}
	if c.JWTKey.isExample() {
		errs = append(errs, fmt.Errorf("JWT_KEY is the public example key, refused in %s", c.Env))
	}
	if c.JWTKeyPrevious.isExample() {
		errs = append(errs, fmt.Errorf("JWT_KEY_PREVIOUS is the public example key, refused in %s", c.Env))
	}
	return errs
}

// describe rewrites the library's errors to name the variable, not the Go field.
func describe(err error) []error {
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
			e = fmt.Errorf("%s: %w", variable(bad.Name), bad.Err)
		}
		errs = append(errs, e)
	}
	return errs
}

// variable returns the environment variable a Config field is read from.
func variable(field string) string {
	f, ok := reflect.TypeFor[Config]().FieldByName(field)
	if !ok {
		return field
	}
	name, _, _ := strings.Cut(f.Tag.Get("env"), ",")
	return name
}
