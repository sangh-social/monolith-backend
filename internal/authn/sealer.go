package authn

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"errors"
	"fmt"

	"github.com/sangh-social/monolith-backend/internal/platform/config"
)

const sealKeyIDLen = 4

// sealer encrypts Apple refresh tokens with AES-256-GCM. A sealed token is the id
// of its key, a random nonce and the encrypted text. The id is made from the key, so
// a new key needs no number of its own.
type sealer struct{ keys []sealKey } // the first one encrypts

// errNoSealKey can be fixed in the settings. Any other failure to open a token
// means the token itself is damaged.
var errNoSealKey = errors.New("its key is not in the settings")

type sealKey struct{ id, key []byte }

func newSealer(key, previous config.Key) sealer {
	var s sealer
	for _, k := range []config.Key{key, previous} {
		if k.IsSet() {
			s.keys = append(s.keys, sealKey{
				id:  mac(k.Reveal(), []byte("apple token key id"))[:sealKeyIDLen],
				key: mac(k.Reveal(), []byte("apple token")), // always 32 bytes, for AES-256
			})
		}
	}
	return s
}

// seal encrypts the token of an Apple user. It opens only for the same user, so a
// token copied to another row is useless.
func (s sealer) seal(token, appleUser string) ([]byte, error) {
	if len(s.keys) == 0 {
		return nil, errors.New("seal apple token: no key")
	}
	box, err := s.keys[0].box()
	if err != nil {
		return nil, err
	}
	text := box.Seal(nil, nil, []byte(token), []byte(appleUser)) //nolint:gosec // nil because box adds a random nonce
	return append(bytes.Clone(s.keys[0].id), text...), nil
}

// open decrypts what seal returned for the same Apple user.
func (s sealer) open(sealed []byte, appleUser string) (string, error) {
	for _, k := range s.keys {
		text, ok := bytes.CutPrefix(sealed, k.id)
		if !ok {
			continue
		}
		box, err := k.box()
		if err != nil {
			return "", err
		}
		token, err := box.Open(nil, nil, text, []byte(appleUser))
		if err != nil {
			return "", fmt.Errorf("open apple token: %w", err)
		}
		return string(token), nil
	}
	return "", fmt.Errorf("open apple token: %w", errNoSealKey)
}

// box adds the random nonce itself, in front of the encrypted text.
func (k sealKey) box() (cipher.AEAD, error) {
	block, err := aes.NewCipher(k.key)
	if err != nil {
		return nil, fmt.Errorf("apple token cipher: %w", err)
	}
	box, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, fmt.Errorf("apple token cipher: %w", err)
	}
	return box, nil
}
