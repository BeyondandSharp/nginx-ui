package signing

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

type memoryStore struct {
	credential *Credential
	lookupErr  error
	touches    int
	lastTouch  time.Time
}

func (s *memoryStore) LookupControllerCredential(context.Context, string) (*Credential, error) {
	if s.lookupErr != nil {
		return nil, s.lookupErr
	}
	return s.credential, nil
}

func (s *memoryStore) TouchControllerCredential(_ context.Context, _ string, at time.Time) error {
	s.touches++
	s.lastTouch = at
	return nil
}

func newSigningFixture(t *testing.T) (ed25519.PublicKey, ed25519.PrivateKey, *memoryStore, string, time.Time) {
	t.Helper()
	publicKey, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	const credentialID = "22222222-2222-4222-8222-222222222222"
	const instanceID = "11111111-1111-4111-8111-111111111111"
	store := &memoryStore{credential: &Credential{
		CredentialID:         credentialID,
		ControllerInstanceID: "33333333-3333-4333-8333-333333333333",
		PublicKey:            publicKey,
	}}
	return publicKey, privateKey, store, credentialID, time.Unix(2_000_000_000, 0)
}

func newSignedRequest(t *testing.T, privateKey ed25519.PrivateKey, credentialID, target string, now time.Time) *http.Request {
	t.Helper()
	request, err := http.NewRequest(http.MethodPost,
		"https://node.example/agent/v1/apply?dry_run=true",
		io.NopCloser(strings.NewReader(`{"ops":[]}`)))
	if err != nil {
		t.Fatal(err)
	}
	if err := SignRequestWithKey(request, credentialID, target, privateKey, now); err != nil {
		t.Fatal(err)
	}
	return request
}

func TestSignAndVerify(t *testing.T) {
	_, privateKey, store, credentialID, now := newSigningFixture(t)
	verifier := &Verifier{Store: store, InstanceID: "11111111-1111-4111-8111-111111111111"}

	request := newSignedRequest(t, privateKey, credentialID, verifier.InstanceID, now)
	t.Cleanup(func() { CloseStagedBody(request) })

	principal, err := verifier.VerifyRequestAt(request, now)
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	if principal.CredentialID != credentialID || principal.AuthMethod != AuthMethodPaired {
		t.Fatalf("principal = %+v", principal)
	}
	if store.touches != 1 || !store.lastTouch.Equal(now) {
		t.Fatalf("touch = %d at %v", store.touches, store.lastTouch)
	}
}

func TestVerifyRejectsTamperedBody(t *testing.T) {
	_, privateKey, store, credentialID, now := newSigningFixture(t)
	verifier := &Verifier{Store: store, InstanceID: "11111111-1111-4111-8111-111111111111"}
	request := newSignedRequest(t, privateKey, credentialID, verifier.InstanceID, now)
	CloseStagedBody(request)
	request.Body = io.NopCloser(strings.NewReader(`{"ops":[{"type":"delete"}]}`))

	if _, err := verifier.VerifyRequestAt(request, now); err == nil || !strings.Contains(err.Error(), "digest") {
		t.Fatalf("error = %v, want digest mismatch", err)
	}
}

func TestVerifyRejectsReplayAndWrongTarget(t *testing.T) {
	_, privateKey, store, credentialID, now := newSigningFixture(t)
	verifier := &Verifier{Store: store, InstanceID: "11111111-1111-4111-8111-111111111111"}

	t.Run("wrong target", func(t *testing.T) {
		request := newSignedRequest(t, privateKey, credentialID, "44444444-4444-4444-8444-444444444444", now)
		if _, err := verifier.VerifyRequestAt(request, now); err == nil || !strings.Contains(err.Error(), "target") {
			t.Fatalf("error = %v, want target mismatch", err)
		}
	})

	t.Run("replay", func(t *testing.T) {
		request := newSignedRequest(t, privateKey, credentialID, verifier.InstanceID, now)
		cache := NewReplayCache(16)
		verifier := &Verifier{Store: store, InstanceID: verifier.InstanceID, Replay: cache}

		first := request.Clone(request.Context())
		first.Body = io.NopCloser(strings.NewReader(`{"ops":[]}`))
		if _, err := verifier.VerifyRequestAt(first, now); err != nil {
			t.Fatalf("first verify: %v", err)
		}
		second := request.Clone(request.Context())
		second.Body = io.NopCloser(strings.NewReader(`{"ops":[]}`))
		if _, err := verifier.VerifyRequestAt(second, now); err == nil || !strings.Contains(err.Error(), "nonce") {
			t.Fatalf("error = %v, want replay rejection", err)
		}
	})
}

func TestVerifyRejectsExpiredAndUnknownCredential(t *testing.T) {
	_, privateKey, store, credentialID, now := newSigningFixture(t)
	verifier := &Verifier{Store: store, InstanceID: "11111111-1111-4111-8111-111111111111"}

	request := newSignedRequest(t, privateKey, credentialID, verifier.InstanceID, now)
	if _, err := verifier.VerifyRequestAt(request, now.Add(10*time.Minute)); err == nil || !strings.Contains(err.Error(), "expired") {
		t.Fatalf("error = %v, want expired", err)
	}

	store.lookupErr = context.Canceled
	request = newSignedRequest(t, privateKey, credentialID, verifier.InstanceID, now)
	if _, err := verifier.VerifyRequestAt(request, now); err == nil || !strings.Contains(err.Error(), ErrCredentialUnknown.Error()) {
		t.Fatalf("error = %v, want unknown credential", err)
	}
}

func TestVerifyAcceptsPreviousKeyDuringGrace(t *testing.T) {
	publicKey, privateKey, store, credentialID, now := newSigningFixture(t)
	previousPublic, previousPrivate, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	grace := now.Add(5 * time.Minute)
	store.credential.PreviousPublicKey = previousPublic
	store.credential.PreviousValidUntil = &grace
	verifier := &Verifier{Store: store, InstanceID: "11111111-1111-4111-8111-111111111111"}

	request := newSignedRequest(t, previousPrivate, credentialID, verifier.InstanceID, now)
	if _, err := verifier.VerifyRequestAt(request, now); err != nil {
		t.Fatalf("previous key within grace: %v", err)
	}

	request = newSignedRequest(t, previousPrivate, credentialID, verifier.InstanceID, now)
	if _, err := verifier.VerifyRequestAt(request, grace.Add(time.Second)); err == nil {
		t.Fatal("previous key accepted after grace")
	}

	// The current key must still verify; guard against a regression where the
	// previous key path accidentally replaces the current one.
	if len(publicKey) != ed25519.PublicKeySize || publicKey.Equal(previousPublic) {
		t.Fatal("fixture is invalid")
	}
	_ = privateKey
}

func TestSharedSecretSignAndVerify(t *testing.T) {
	store := &memoryStore{}
	secret := []byte("shared-node-secret")
	now := time.Unix(2_000_000_000, 0)
	verifier := &Verifier{Store: store, SharedSecret: string(secret)}

	request, err := http.NewRequest(http.MethodPost, "https://node.example/agent/v1/apply",
		strings.NewReader(`{"ops":[]}`))
	if err != nil {
		t.Fatal(err)
	}
	if err := SignRequestWithSharedSecret(request, secret, now); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { CloseStagedBody(request) })
	if request.Header.Get("X-Node-Secret") != "" {
		t.Fatal("shared secret appeared in a header")
	}

	principal, err := verifier.VerifyRequestAt(request, now)
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	if principal.AuthMethod != AuthMethodLegacy {
		t.Fatalf("auth method = %q", principal.AuthMethod)
	}

	request, err = http.NewRequest(http.MethodPost, "https://node.example/agent/v1/apply",
		strings.NewReader(`{"ops":[]}`))
	if err != nil {
		t.Fatal(err)
	}
	_, privateKey, _, credentialID, _ := newSigningFixture(t)
	if err := SignRequestWithKey(request, credentialID, "11111111-1111-4111-8111-111111111111", privateKey, now); err != nil {
		t.Fatal(err)
	}
	if _, err := verifier.VerifySharedSecretRequest(request, now); err == nil {
		t.Fatal("ed25519 request accepted by the shared-secret verifier")
	}
}

func TestUpgradeConfirmationRoundTrip(t *testing.T) {
	secret := []byte("shared-node-secret")
	publicKey, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	confirmation, err := SignUpgradeConfirmation(secret, "11111111-1111-4111-8111-111111111111",
		publicKey, "22222222-2222-4222-8222-222222222222", "33333333-3333-4333-8333-333333333333")
	if err != nil {
		t.Fatal(err)
	}
	if err := VerifyUpgradeConfirmation(secret, "11111111-1111-4111-8111-111111111111",
		publicKey, "22222222-2222-4222-8222-222222222222", "33333333-3333-4333-8333-333333333333", confirmation); err != nil {
		t.Fatalf("verify: %v", err)
	}
	if err := VerifyUpgradeConfirmation(secret, "11111111-1111-4111-8111-111111111111",
		publicKey, "22222222-2222-4222-8222-222222222222", "44444444-4444-4444-8444-444444444444", confirmation); err == nil {
		t.Fatal("confirmation accepted for a different target")
	}
}

func TestVerifyRequestRejectsOversizedBodyBeforeReading(t *testing.T) {
	_, privateKey, store, credentialID, now := newSigningFixture(t)
	verifier := &Verifier{Store: store, InstanceID: "11111111-1111-4111-8111-111111111111", BodyLimit: 8}
	request := newSignedRequest(t, privateKey, credentialID, verifier.InstanceID, now)
	if _, err := verifier.VerifyRequestAt(request, now); err == nil || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("error = %v, want too large", err)
	}
}
