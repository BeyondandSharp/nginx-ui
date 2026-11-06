package plugins

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"testing"
)

func TestVerifyPluginSignature(t *testing.T) {
	publicKey, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("NGINX_UI_PLUGIN_PUBLIC_KEY", base64.StdEncoding.EncodeToString(publicKey))
	manifest := []byte(`{"name":"demo"}`)
	signature := base64.StdEncoding.EncodeToString(ed25519.Sign(privateKey, manifest))
	if err := verifyPluginSignature(manifest, signature); err != nil {
		t.Fatalf("valid signature rejected: %v", err)
	}
	if err := verifyPluginSignature([]byte(`{"name":"other"}`), signature); err == nil {
		t.Fatal("tampered manifest accepted")
	}
}
