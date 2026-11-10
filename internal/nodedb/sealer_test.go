package nodedb

import (
	"bytes"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
)

func TestAESSealerRoundTrip(t *testing.T) {
	sealer, err := NewAESSealer(newSealerKey(t))
	if err != nil {
		t.Fatalf("NewAESSealer: %v", err)
	}
	payloads := [][]byte{
		nil,
		{},
		[]byte("certificate private key material"),
		bytes.Repeat([]byte{0x42}, 1024),
	}
	for _, payload := range payloads {
		sealed, err := sealer.Seal(payload)
		if err != nil {
			t.Fatalf("Seal: %v", err)
		}
		if !strings.HasPrefix(sealed, SealedPrefix) {
			t.Errorf("sealed value %q is missing prefix %q", sealed, SealedPrefix)
		}
		opened, err := sealer.Open(sealed)
		if err != nil {
			t.Fatalf("Open: %v", err)
		}
		if !bytes.Equal(opened, payload) {
			t.Errorf("Open = %q, want %q", opened, payload)
		}
	}
	first, err := sealer.Seal([]byte("same plaintext"))
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	second, err := sealer.Seal([]byte("same plaintext"))
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	if first == second {
		t.Error("two seals of the same plaintext are identical, nonce was reused")
	}
}

func TestAESSealerWrongKey(t *testing.T) {
	sealer, err := NewAESSealer(newSealerKey(t))
	if err != nil {
		t.Fatalf("NewAESSealer: %v", err)
	}
	sealed, err := sealer.Seal([]byte("secret"))
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	other, err := NewAESSealer(newSealerKey(t))
	if err != nil {
		t.Fatalf("NewAESSealer: %v", err)
	}
	if _, err := other.Open(sealed); !errors.Is(err, ErrDecrypt) {
		t.Fatalf("Open with wrong key error = %v, want ErrDecrypt", err)
	}
}

func TestAESSealerTamperDetection(t *testing.T) {
	sealer, err := NewAESSealer(newSealerKey(t))
	if err != nil {
		t.Fatalf("NewAESSealer: %v", err)
	}
	sealed, err := sealer.Seal([]byte("secret value"))
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	payload := sealed[len(SealedPrefix):]
	index := len(payload) / 2
	replacement := byte('A')
	if payload[index] == 'A' {
		replacement = 'B'
	}
	tampered := sealed[:len(SealedPrefix)+index] + string(replacement) + sealed[len(SealedPrefix)+index+1:]
	if tampered == sealed {
		t.Fatal("tamper helper did not change the sealed value")
	}
	if _, err := sealer.Open(tampered); !errors.Is(err, ErrDecrypt) {
		t.Fatalf("Open of tampered value error = %v, want ErrDecrypt", err)
	}
}

func TestAESSealerMalformed(t *testing.T) {
	sealer, err := NewAESSealer(newSealerKey(t))
	if err != nil {
		t.Fatalf("NewAESSealer: %v", err)
	}
	cases := []string{
		"",
		"plaintext",
		SealedPrefix,
		SealedPrefix + "!!!!",
		SealedPrefix + base64.RawURLEncoding.EncodeToString([]byte("short")),
		SealedPrefix + "a",
	}
	for _, input := range cases {
		if _, err := sealer.Open(input); !errors.Is(err, ErrSealedMalformed) {
			t.Errorf("Open(%q) error = %v, want ErrSealedMalformed", input, err)
		}
	}
}

func TestAESSealerInvalidKey(t *testing.T) {
	for _, length := range []int{0, 1, 16, 31, 33, 64} {
		key := make([]byte, length)
		if _, err := NewAESSealer(key); !errors.Is(err, ErrInvalidKey) {
			t.Errorf("NewAESSealer(%d bytes) error = %v, want ErrInvalidKey", length, err)
		}
	}
	if _, err := NewAESSealer(nil); !errors.Is(err, ErrInvalidKey) {
		t.Errorf("NewAESSealer(nil) error = %v, want ErrInvalidKey", err)
	}
	if _, err := NewAESSealer(make([]byte, 32)); err != nil {
		t.Errorf("NewAESSealer(32 bytes) error = %v, want nil", err)
	}
}
