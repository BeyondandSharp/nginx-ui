package agent

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/nodeauth/signing"
)

func newKey(t *testing.T) (ed25519.PublicKey, ed25519.PrivateKey) {
	t.Helper()
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return public, private
}

func TestStoreInstancePersists(t *testing.T) {
	dir := t.TempDir()
	store, err := OpenStore(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	instance := store.InstanceID()
	if instance == "" {
		t.Fatal("instance ID is empty")
	}

	reopened, err := OpenStore(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	if reopened.InstanceID() != instance {
		t.Fatalf("instance = %q, want %q", reopened.InstanceID(), instance)
	}
	info, err := os.Stat(filepath.Join(dir, "instance"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("instance mode = %o", info.Mode().Perm())
	}
}

func TestStorePairLookupAndRotation(t *testing.T) {
	store, err := OpenStore(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	public, _ := newKey(t)
	ctx := context.Background()

	result, err := store.Pair(ctx, "controller-1", public)
	if err != nil {
		t.Fatal(err)
	}
	credential, err := store.LookupControllerCredential(ctx, result.CredentialID)
	if err != nil {
		t.Fatal(err)
	}
	if string(credential.PublicKey) != string(public) || credential.ControllerInstanceID != "controller-1" {
		t.Fatalf("credential = %+v", credential)
	}

	nextPublic, _ := newKey(t)
	if err := store.BeginRotation(result.CredentialID, nextPublic); err != nil {
		t.Fatal(err)
	}
	if err := store.ConfirmRotation(result.CredentialID); err != nil {
		t.Fatal(err)
	}
	rotated, err := store.LookupControllerCredential(ctx, result.CredentialID)
	if err != nil {
		t.Fatal(err)
	}
	if string(rotated.PublicKey) != string(nextPublic) {
		t.Fatal("new public key not active")
	}
	if string(rotated.PreviousPublicKey) != string(public) {
		t.Fatal("previous key not retained")
	}
	if rotated.PreviousValidUntil == nil || time.Until(*rotated.PreviousValidUntil) <= 0 {
		t.Fatal("previous key grace is missing")
	}
}

func TestStorePairReplacesSameController(t *testing.T) {
	store, err := OpenStore(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	firstPublic, _ := newKey(t)
	first, err := store.Pair(ctx, "controller-1", firstPublic)
	if err != nil {
		t.Fatal(err)
	}
	secondPublic, _ := newKey(t)
	second, err := store.Pair(ctx, "controller-1", secondPublic)
	if err != nil {
		t.Fatal(err)
	}
	if first.CredentialID == second.CredentialID {
		t.Fatal("pairing did not issue a new credential")
	}
	if _, err := store.LookupControllerCredential(ctx, first.CredentialID); err == nil {
		t.Fatal("replaced credential is still trusted")
	}
	if _, err := store.LookupControllerCredential(ctx, second.CredentialID); err != nil {
		t.Fatal(err)
	}
}

func TestStoreRevokeAndTouch(t *testing.T) {
	store, err := OpenStore(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	public, _ := newKey(t)
	result, err := store.Pair(ctx, "controller-1", public)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Add(time.Hour)
	if err := store.TouchControllerCredential(ctx, result.CredentialID, now); err != nil {
		t.Fatal(err)
	}
	if err := store.Revoke(result.CredentialID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.LookupControllerCredential(ctx, result.CredentialID); err == nil {
		t.Fatal("revoked credential still trusted")
	}
}

func TestStoreReloadsCredentials(t *testing.T) {
	dir := t.TempDir()
	store, err := OpenStore(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	public, _ := newKey(t)
	result, err := store.Pair(context.Background(), "controller-1", public)
	if err != nil {
		t.Fatal(err)
	}

	reopened, err := OpenStore(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reopened.LookupControllerCredential(context.Background(), result.CredentialID); err != nil {
		t.Fatalf("credential not persisted: %v", err)
	}
	info, err := os.Stat(filepath.Join(dir, "credentials.json"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("credentials mode = %o", info.Mode().Perm())
	}
}

func TestStoreRejectsCorruptCredentials(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "credentials.json"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenStore(dir, ""); err == nil {
		t.Fatal("corrupt credentials accepted")
	}
}

func TestStoreRejectsUnknownCredential(t *testing.T) {
	store, err := OpenStore(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.LookupControllerCredential(context.Background(), "missing"); err != signing.ErrCredentialUnknown {
		t.Fatalf("error = %v", err)
	}
}
