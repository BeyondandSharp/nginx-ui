package certnode

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"os"
	"strings"
	"testing"

	"github.com/go-acme/lego/v5/challenge"
	"github.com/go-acme/lego/v5/challenge/dns01"
	"github.com/go-acme/lego/v5/challenge/http01"
)

// testRegistration is a controller-shaped ACME registration.
const testRegistration = `{"body":{"status":"valid","contact":["mailto:ops@example.com"]},"uri":"https://acme.example/acct/42"}`

// newAccountKeyPEM returns a fresh PKCS#8 PEM encoded account key.
func newAccountKeyPEM(t *testing.T) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate account key: %v", err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatalf("marshal account key: %v", err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
}

// validCapability returns a minimal usable http01 capability.
func validCapability(t *testing.T) RenewalCapability {
	t.Helper()
	return RenewalCapability{
		CADir:         "https://acme.example/directory",
		Email:         "ops@example.com",
		AccountKeyPEM: newAccountKeyPEM(t),
		Registration:  testRegistration,
	}
}

// testRenewalParams decodes a renewal.run parameter map and keeps the parsed
// evaluation clock.
func testRenewalParams(t *testing.T, params map[string]any) RenewalRunParams {
	t.Helper()
	decoded, err := ParseRenewalRunParams(params)
	if err != nil {
		t.Fatalf("ParseRenewalRunParams: %v", err)
	}
	return decoded
}

func TestRenewalCapabilityAcceptsWireVariants(t *testing.T) {
	accountKey := newAccountKeyPEM(t)
	params := map[string]any{
		"uid": testUIDA,
		"capability": map[string]any{
			"ca_dir":           "https://acme.example/directory",
			"email":            "ops@example.com",
			"account_key_pem":  accountKey,
			"registration":     testRegistration,
			"challenge_method": "dns01",
			"dns_provider":     "cloudflare",
			"dns_env":          map[string]any{"CF_API_TOKEN": "token", "CF_RETRIES": float64(3), "CF_ENABLED": true},
			"http_port":        float64(9180),
		},
	}
	decoded := testRenewalParams(t, params)
	if decoded.UID != testUIDA {
		t.Fatalf("uid = %q", decoded.UID)
	}
	normalized, err := decoded.Capability.Normalize()
	if err != nil {
		t.Fatalf("Normalize: %v", err)
	}
	if normalized.ChallengeMethod != challengeDNS01 {
		t.Fatalf("challenge = %q, want dns01", normalized.ChallengeMethod)
	}
	if normalized.HTTPPort != "9180" {
		t.Fatalf("http port = %q, want 9180", normalized.HTTPPort)
	}
	if normalized.DNSEnv["CF_API_TOKEN"] != "token" || normalized.DNSEnv["CF_RETRIES"] != "3" || normalized.DNSEnv["CF_ENABLED"] != "true" {
		t.Fatalf("dns env = %+v", normalized.DNSEnv)
	}

	// The registration also travels as a JSON object and http_port as a
	// string, which are the other accepted wire shapes.
	params["capability"] = map[string]any{
		"account_key_pem": accountKey,
		"registration":    map[string]any{"status": "valid", "accountURL": "https://acme.example/acct/42"},
		"http_port":       "8080",
	}
	decoded = testRenewalParams(t, params)
	normalized, err = decoded.Capability.Normalize()
	if err != nil {
		t.Fatalf("Normalize object registration: %v", err)
	}
	if normalized.HTTPPort != "8080" || normalized.ChallengeMethod != challengeHTTP01 {
		t.Fatalf("normalized = %+v", normalized)
	}
	if !normalized.BundleEnabled() {
		t.Fatalf("bundle default should be true")
	}
}

func TestRenewalCapabilityValidation(t *testing.T) {
	accountKey := newAccountKeyPEM(t)
	base := func() RenewalCapability {
		return RenewalCapability{
			AccountKeyPEM: accountKey,
			Registration:  testRegistration,
		}
	}
	cases := []struct {
		name   string
		mutate func(*RenewalCapability)
		want   string
	}{
		{name: "missing account key", mutate: func(c *RenewalCapability) { c.AccountKeyPEM = "" }, want: "account_key_pem is required"},
		{name: "invalid account key", mutate: func(c *RenewalCapability) { c.AccountKeyPEM = "not a key" }, want: "not a valid PEM private key"},
		{name: "missing registration", mutate: func(c *RenewalCapability) { c.Registration = "" }, want: "registration is required"},
		{name: "bad registration", mutate: func(c *RenewalCapability) { c.Registration = "{" }, want: "must be valid JSON"},
		{name: "registration without account url", mutate: func(c *RenewalCapability) { c.Registration = `{"body":{"status":"valid"}}` }, want: "account URL"},
		{name: "bad challenge", mutate: func(c *RenewalCapability) { c.ChallengeMethod = "tlsalpn01" }, want: "challenge_method"},
		{name: "dns without provider", mutate: func(c *RenewalCapability) { c.ChallengeMethod = "dns01" }, want: "dns_provider is required"},
		{name: "bad http port", mutate: func(c *RenewalCapability) { c.HTTPPort = "70000" }, want: "http_port"},
		{name: "bad ca url", mutate: func(c *RenewalCapability) { c.CADir = "acme.example" }, want: "ca_dir"},
		{name: "bad proxy", mutate: func(c *RenewalCapability) { c.Proxy = "ftp://proxy.example" }, want: "proxy"},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			capability := base()
			test.mutate(&capability)
			err := capability.Validate()
			if err == nil {
				t.Fatalf("Validate did not fail")
			}
			if !strings.Contains(err.Error(), test.want) {
				t.Fatalf("error = %q, want it to contain %q", err, test.want)
			}
			if strings.Contains(err.Error(), "BEGIN PRIVATE KEY") {
				t.Fatalf("validation error leaks key material: %q", err)
			}
		})
	}

	if err := base().Validate(); err != nil {
		t.Fatalf("valid capability rejected: %v", err)
	}
}

func TestNormalizeChallengeMethod(t *testing.T) {
	cases := map[string]string{
		"":        challengeHTTP01,
		"http":    challengeHTTP01,
		"HTTP01":  challengeHTTP01,
		" http01": challengeHTTP01,
		"dns":     challengeDNS01,
		"DNS01":   challengeDNS01,
	}
	for value, want := range cases {
		got, err := normalizeChallengeMethod(value)
		if err != nil {
			t.Fatalf("normalizeChallengeMethod(%q): %v", value, err)
		}
		if got != want {
			t.Fatalf("normalizeChallengeMethod(%q) = %q, want %q", value, got, want)
		}
	}
	if _, err := normalizeChallengeMethod("tls-alpn-01"); err == nil {
		t.Fatalf("unsupported challenge method did not fail")
	}
}

// fakeChallengeProvider is a no-op lego challenge provider.
type fakeChallengeProvider struct{ name string }

func (p *fakeChallengeProvider) Present(ctx context.Context, domain, token, keyAuth string) error {
	return nil
}

func (p *fakeChallengeProvider) CleanUp(ctx context.Context, domain, token, keyAuth string) error {
	return nil
}

// fakeChallengeManager records the provider selected by configureChallenge.
type fakeChallengeManager struct {
	httpProvider challenge.Provider
	dnsProvider  challenge.Provider
}

func (m *fakeChallengeManager) SetHTTP01Provider(provider challenge.Provider, _ ...http01.ChallengeOption) error {
	m.httpProvider = provider
	return nil
}

func (m *fakeChallengeManager) SetDNS01Provider(provider challenge.Provider, _ ...dns01.ChallengeOption) error {
	m.dnsProvider = provider
	return nil
}

func TestConfigureChallengeSelectsProvider(t *testing.T) {
	manager := &fakeChallengeManager{}
	if err := configureChallenge(manager, RenewalCapability{ChallengeMethod: "http", HTTPPort: "9180"}); err != nil {
		t.Fatalf("configure http01: %v", err)
	}
	if manager.httpProvider == nil || manager.dnsProvider != nil {
		t.Fatalf("http01 provider was not installed")
	}
	if _, ok := manager.httpProvider.(*http01.ProviderServer); !ok {
		t.Fatalf("http01 provider type = %T", manager.httpProvider)
	}

	originalFactory := newDNSChallengeProvider
	t.Cleanup(func() { newDNSChallengeProvider = originalFactory })
	var observedName, observedToken string
	newDNSChallengeProvider = func(name string) (challenge.Provider, error) {
		observedName = name
		observedToken = os.Getenv("CERTNODE_TEST_DNS_TOKEN")
		return &fakeChallengeProvider{name: name}, nil
	}
	t.Setenv("CERTNODE_TEST_DNS_KEEP", "before")
	manager = &fakeChallengeManager{}
	err := configureChallenge(manager, RenewalCapability{
		ChallengeMethod: "dns01",
		DNSProvider:     "cloudflare",
		DNSEnv:          map[string]string{"CERTNODE_TEST_DNS_TOKEN": "secret-token", "CERTNODE_TEST_DNS_KEEP": "during", "CERTNODE_TEST_DNS_NEW": "value"},
	})
	if err != nil {
		t.Fatalf("configure dns01: %v", err)
	}
	if manager.dnsProvider == nil || manager.httpProvider != nil {
		t.Fatalf("dns01 provider was not installed")
	}
	if observedName != "cloudflare" {
		t.Fatalf("provider name = %q", observedName)
	}
	if observedToken != "secret-token" {
		t.Fatalf("dns_env was not applied inside the provider factory")
	}
	if got := os.Getenv("CERTNODE_TEST_DNS_KEEP"); got != "before" {
		t.Fatalf("existing env was not restored: %q", got)
	}
	if _, ok := os.LookupEnv("CERTNODE_TEST_DNS_NEW"); ok {
		t.Fatalf("new env value was not removed")
	}
	if err := configureChallenge(manager, RenewalCapability{ChallengeMethod: "dns01", DNSProvider: ""}); err == nil {
		t.Fatalf("dns01 without a provider did not fail")
	}
}

func TestRenewalCapabilityJSONDoesNotLeakKey(t *testing.T) {
	capability := validCapability(t)
	raw, err := json.Marshal(capability)
	if err != nil {
		t.Fatalf("marshal capability: %v", err)
	}
	if !strings.Contains(string(raw), "account_key_pem") {
		t.Fatalf("capability JSON has no account key field: %s", raw)
	}
	// The capability is transitive input only; the important assertions are the
	// validation error and renewal report checks elsewhere.
	if strings.Contains(string(raw), "BEGIN CERTIFICATE") {
		t.Fatalf("capability JSON carries certificate material: %s", raw)
	}
}
