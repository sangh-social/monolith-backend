package config

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"math/big"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSecretsAreNeverPrinted(t *testing.T) {
	t.Parallel()
	const plain = "hunter2-hunter2-hunter2-hunter2-hunter2"
	secret, key := NewSecret(plain), NewKey([]byte(plain))
	cfg := Config{Env: Dev, JWTKey: key, JWTKeyPrevious: key, OriginSecret: secret}
	type hidden struct { // fmt cannot call methods on unexported fields
		s Secret
		k Key
		p SigningKey
	}

	// Every form the value could take in the output.
	forms := []string{
		plain,
		hex.EncodeToString([]byte(plain)),
		base64.StdEncoding.EncodeToString([]byte(plain)),
		strings.Trim(fmt.Sprintf("%d", []byte(plain)), "[]"),
	}
	signing, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	d, err := signing.Bytes()
	require.NoError(t, err)
	forms = append(forms, hex.EncodeToString(d), new(big.Int).SetBytes(d).String(), base64.StdEncoding.EncodeToString(d))
	cfg.ApplePrivateKey = NewSigningKey(signing)
	check := func(t *testing.T, out string) {
		t.Helper()
		require.NotEmpty(t, out)
		for _, form := range forms {
			require.NotContains(t, strings.ToLower(out), strings.ToLower(form))
		}
	}

	for name, v := range map[string]any{
		"secret": secret, "secret pointer": &secret,
		"key": key, "key pointer": &key,
		"signing key": cfg.ApplePrivateKey, "signing key pointer": &cfg.ApplePrivateKey,
		"config": cfg, "config pointer": &cfg,
		"unexported fields": hidden{secret, key, cfg.ApplePrivateKey}, "unexported fields pointer": &hidden{secret, key, cfg.ApplePrivateKey},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%X", "% x", "%d"} {
				check(t, fmt.Sprintf(verb, v))
			}
			encoded, err := json.Marshal(v)
			require.NoError(t, err)
			check(t, string(encoded))

			var out bytes.Buffer
			slog.New(slog.NewTextHandler(&out, nil)).Info("m", "v", v)
			slog.New(slog.NewJSONHandler(&out, nil)).Info("m", "v", v)
			check(t, out.String())
		})
	}
	require.Equal(t, "[redacted] [redacted]", fmt.Sprintf("%s %x", secret, key))
}

func TestSecretZeroValue(t *testing.T) {
	t.Parallel()
	require.False(t, Secret{}.IsSet())
	require.Empty(t, Secret{}.Reveal())
	require.False(t, Key{}.IsSet())
	require.Nil(t, Key{}.Reveal())
}

func TestKeyRevealReturnsCopy(t *testing.T) {
	t.Parallel()
	k := NewKey([]byte("abc"))
	k.Reveal()[0] = 'x'
	require.Equal(t, "abc", string(k.Reveal()))
}
