package config

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
)

const (
	redactedText = "[redacted]"
	minKeyBytes  = 32
	// The key in .env.example decodes to text that starts with this.
	exampleKeyPrefix = "dev-only-"
)

// redacted gives the types that embed it a safe form everywhere Go prints
// values: every fmt verb, JSON and other encoders, and slog.
type redacted struct{}

// Format implements fmt.Formatter.
func (redacted) Format(s fmt.State, _ rune) { _, _ = io.WriteString(s, redactedText) }

// MarshalText implements encoding.TextMarshaler, which JSON also uses.
func (redacted) MarshalText() ([]byte, error) { return []byte(redactedText), nil }

// LogValue implements slog.LogValuer.
func (redacted) LogValue() slog.Value { return slog.StringValue(redactedText) }

// Secret is a text setting that never prints its value through fmt, encoders or
// slog. A failed testify comparison does print it, so tests must use fake values.
type Secret struct {
	redacted
	// A pointer to a string, because fmt cannot call our methods on a Secret
	// held in an unexported field. It then prints this address, not the text.
	value *string
}

// NewSecret wraps a value, for tests that build a Config directly.
func NewSecret(value string) Secret { return Secret{value: &value} }

// UnmarshalText reads the secret from a setting. Surrounding spaces are dropped:
// a value stored from a file often ends in a newline.
func (s *Secret) UnmarshalText(text []byte) error {
	*s = NewSecret(strings.TrimSpace(string(text)))
	return nil
}

// IsSet reports whether the secret has a value.
func (s Secret) IsSet() bool { return s.value != nil && *s.value != "" }

// Reveal returns the real value. Never log or print it.
func (s Secret) Reveal() string {
	if s.value == nil {
		return ""
	}
	return *s.value
}

// Key is a secret key of at least 32 bytes, given as base64. It never prints
// its value.
type Key struct {
	redacted
	// A string and not a []byte: fmt follows a pointer to a slice and would
	// print the bytes. See Secret.
	value *string
}

// NewKey wraps raw key bytes, for tests that build a Config directly.
func NewKey(raw []byte) Key {
	value := string(raw)
	return Key{value: &value}
}

// UnmarshalText decodes the key. Its errors never contain the value.
func (k *Key) UnmarshalText(text []byte) error {
	raw, err := base64.StdEncoding.DecodeString(string(text))
	if err != nil {
		return errors.New("not valid base64")
	}
	if len(raw) < minKeyBytes {
		return fmt.Errorf("decodes to %d bytes, needs at least %d", len(raw), minKeyBytes)
	}
	*k = NewKey(raw)
	return nil
}

// IsSet reports whether the key has a value.
func (k Key) IsSet() bool { return k.value != nil && *k.value != "" }

// Reveal returns a copy of the real key bytes, or nil if unset. Never log or
// print them.
func (k Key) Reveal() []byte {
	if k.value == nil {
		return nil
	}
	return []byte(*k.value)
}

func (k Key) isExample() bool {
	return k.value != nil && strings.HasPrefix(*k.value, exampleKeyPrefix)
}

// SigningKey is an ES256 private key, given as the text of the .p8 file Apple
// offers for download. It never prints its value.
type SigningKey struct {
	redacted
	value *ecdsa.PrivateKey
}

// NewSigningKey wraps a key, for tests that build a Config directly.
func NewSigningKey(key *ecdsa.PrivateKey) SigningKey { return SigningKey{value: key} }

// UnmarshalText reads the key. Its errors never contain the value.
func (k *SigningKey) UnmarshalText(text []byte) error {
	block, _ := pem.Decode(text)
	if block == nil {
		return errors.New("not the text of a .p8 file")
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	key, ok := parsed.(*ecdsa.PrivateKey)
	if err != nil || !ok || key.Curve != elliptic.P256() {
		return errors.New("not an ES256 private key")
	}
	*k = NewSigningKey(key)
	return nil
}

// Reveal returns the real key, or nil if unset. Never log or print it.
func (k SigningKey) Reveal() *ecdsa.PrivateKey { return k.value }
