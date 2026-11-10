package nodedb

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"strings"
)

// SealedPrefix starts every sealed value produced by NewAESSealer.
const SealedPrefix = "nodedb:v1:"

const (
	aesKeySize = 32
	// nonceSize is the AES-GCM standard nonce length used by the envelope.
	nonceSize = 12
)

// Sealer encrypts and authenticates small values at rest. Seal returns an
// opaque string; Open reverses it.
type Sealer interface {
	// Seal encrypts plaintext and returns the envelope string.
	Seal(plaintext []byte) (string, error)
	// Open decrypts a previously sealed envelope.
	Open(sealed string) ([]byte, error)
}

// aesSealer is the AES-256-GCM Sealer returned by NewAESSealer.
type aesSealer struct {
	aead cipher.AEAD
}

// NewAESSealer builds an AES-256-GCM Sealer from a 32-byte key. Any other key
// length returns ErrInvalidKey. The key is copied by the cipher; callers remain
// responsible for storing it outside the database.
func NewAESSealer(key []byte) (Sealer, error) {
	if len(key) != aesKeySize {
		return nil, fmt.Errorf("%w: got %d bytes", ErrInvalidKey, len(key))
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("nodedb: build cipher: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("nodedb: build GCM: %w", err)
	}
	return &aesSealer{aead: aead}, nil
}

// Seal encrypts plaintext with a fresh random nonce and returns
// "nodedb:v1:" followed by the base64url (unpadded) encoding of
// nonce||ciphertext||tag.
func (s *aesSealer) Seal(plaintext []byte) (string, error) {
	nonce := make([]byte, nonceSize)
	if _, err := rand.Read(nonce); err != nil {
		return "", fmt.Errorf("nodedb: generate nonce: %w", err)
	}
	sealed := s.aead.Seal(nonce, nonce, plaintext, nil)
	return SealedPrefix + base64.RawURLEncoding.EncodeToString(sealed), nil
}

// Open decrypts a sealed envelope. A missing prefix, invalid base64 or a
// payload shorter than one nonce plus tag returns ErrSealedMalformed. An
// authentication failure, which covers both a wrong key and a tampered
// ciphertext, returns ErrDecrypt.
func (s *aesSealer) Open(sealed string) ([]byte, error) {
	if !strings.HasPrefix(sealed, SealedPrefix) {
		return nil, fmt.Errorf("%w: missing %q prefix", ErrSealedMalformed, SealedPrefix)
	}
	payload, err := base64.RawURLEncoding.DecodeString(sealed[len(SealedPrefix):])
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrSealedMalformed, err)
	}
	if len(payload) < nonceSize+s.aead.Overhead() {
		return nil, fmt.Errorf("%w: payload is %d bytes, want at least %d", ErrSealedMalformed, len(payload), nonceSize+s.aead.Overhead())
	}
	nonce, ciphertext := payload[:nonceSize], payload[nonceSize:]
	plaintext, err := s.aead.Open(nil, nonce, ciphertext, nil)
	if err != nil {
		return nil, fmt.Errorf("%w: authentication failed", ErrDecrypt)
	}
	return plaintext, nil
}
