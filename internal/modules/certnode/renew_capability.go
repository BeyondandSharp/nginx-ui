package certnode

import (
	"bytes"
	"crypto"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/go-acme/lego/v5/acme"
	"github.com/go-acme/lego/v5/certcrypto"
	"github.com/go-acme/lego/v5/registration"
)

// Challenge methods accepted by the renewal capability.
const (
	challengeHTTP01 = "http01"
	challengeDNS01  = "dns01"
)

// defaultHTTPChallengePort is the port lego falls back to for HTTP-01.
const defaultHTTPChallengePort = "80"

// RenewalCapability is the per-call ACME account and challenge capability of
// one renewal.run action. It is supplied by the controller in the action
// parameters and is never persisted: the node keeps only the sealed certificate
// material and the ACME results.
//
// The capability deliberately carries no certificate domains, paths or key
// material beyond the account key; those come from the node record.
type RenewalCapability struct {
	// CADir is the ACME directory URL. Empty uses the lego default.
	CADir string `json:"ca_dir,omitempty"`
	// Email is the ACME account email.
	Email string `json:"email,omitempty"`
	// AccountKeyPEM is the PEM encoded ACME account private key.
	AccountKeyPEM string `json:"account_key_pem,omitempty"`
	// Registration is the ACME account registration, either as a JSON string
	// or as a JSON object. Both the controller AcmeRegistration shape
	// ({body, uri}) and the lego ExtendedAccount shape (with accountURL) are
	// accepted.
	Registration string `json:"registration,omitempty"`
	// Proxy is an optional HTTP(S) proxy URL for the ACME client.
	Proxy string `json:"proxy,omitempty"`
	// ChallengeMethod is http01 (or http) or dns01 (or dns). Empty means
	// http01.
	ChallengeMethod string `json:"challenge_method,omitempty"`
	// DNSProvider is the lego DNS provider code for dns01.
	DNSProvider string `json:"dns_provider,omitempty"`
	// DNSEnv carries the provider credentials for dns01. They are applied to
	// the process environment only while the lego provider is constructed and
	// are restored immediately afterwards.
	DNSEnv map[string]string `json:"dns_env,omitempty"`
	// HTTPPort is the HTTP-01 listen port. A JSON string or integer is
	// accepted. Empty means 80.
	HTTPPort string `json:"http_port,omitempty"`
	// PreferredChain selects the issuer chain during renewal.
	PreferredChain string `json:"preferred_chain,omitempty"`
	// MustStaple requests an OCSP must-staple certificate.
	MustStaple bool `json:"must_staple,omitempty"`
	// Profile is the ACME profile of the renewal order.
	Profile string `json:"profile,omitempty"`
	// Bundle controls whether the certificate file contains the issuer
	// bundle. A nil value means true, matching the controller renewal options.
	Bundle *bool `json:"bundle,omitempty"`
	// EnableCommonName requests the common name in the certificate.
	EnableCommonName bool `json:"enable_common_name,omitempty"`
	// KeyType is advisory. The stored private key decides the renewed key
	// type, so the capability field is accepted but never overrides it.
	KeyType string `json:"key_type,omitempty"`
}

// UnmarshalJSON accepts the flexible wire forms of the capability: the
// registration may be a JSON string or an object, http_port may be a string or
// a number, and dns_env values may be any JSON scalar.
func (c *RenewalCapability) UnmarshalJSON(data []byte) error {
	var raw struct {
		CADir            string                     `json:"ca_dir"`
		Email            string                     `json:"email"`
		AccountKeyPEM    string                     `json:"account_key_pem"`
		Registration     json.RawMessage            `json:"registration"`
		Proxy            string                     `json:"proxy"`
		ChallengeMethod  string                     `json:"challenge_method"`
		DNSProvider      string                     `json:"dns_provider"`
		DNSEnv           map[string]json.RawMessage `json:"dns_env"`
		HTTPPort         json.RawMessage            `json:"http_port"`
		PreferredChain   string                     `json:"preferred_chain"`
		MustStaple       bool                       `json:"must_staple"`
		Profile          string                     `json:"profile"`
		Bundle           *bool                      `json:"bundle"`
		EnableCommonName bool                       `json:"enable_common_name"`
		KeyType          string                     `json:"key_type"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	registration, err := decodeRegistrationValue(raw.Registration)
	if err != nil {
		return err
	}
	httpPort, err := decodeHTTPPortValue(raw.HTTPPort)
	if err != nil {
		return err
	}
	dnsEnv, err := decodeDNSEnv(raw.DNSEnv)
	if err != nil {
		return err
	}
	*c = RenewalCapability{
		CADir:            raw.CADir,
		Email:            raw.Email,
		AccountKeyPEM:    raw.AccountKeyPEM,
		Registration:     registration,
		Proxy:            raw.Proxy,
		ChallengeMethod:  raw.ChallengeMethod,
		DNSProvider:      raw.DNSProvider,
		DNSEnv:           dnsEnv,
		HTTPPort:         httpPort,
		PreferredChain:   raw.PreferredChain,
		MustStaple:       raw.MustStaple,
		Profile:          raw.Profile,
		Bundle:           raw.Bundle,
		EnableCommonName: raw.EnableCommonName,
		KeyType:          raw.KeyType,
	}
	return nil
}

// Normalize validates the capability and returns its canonical form: trimmed
// strings, a canonical challenge method and a decimal HTTP port. Every error
// names the offending field and never includes key material.
func (c RenewalCapability) Normalize() (RenewalCapability, error) {
	normalized := c
	normalized.CADir = strings.TrimSpace(normalized.CADir)
	normalized.Email = strings.TrimSpace(normalized.Email)
	normalized.AccountKeyPEM = strings.TrimSpace(normalized.AccountKeyPEM)
	normalized.Registration = strings.TrimSpace(normalized.Registration)
	normalized.Proxy = strings.TrimSpace(normalized.Proxy)
	normalized.DNSProvider = strings.TrimSpace(normalized.DNSProvider)
	normalized.PreferredChain = strings.TrimSpace(normalized.PreferredChain)
	normalized.Profile = strings.TrimSpace(normalized.Profile)
	normalized.KeyType = strings.TrimSpace(normalized.KeyType)

	method, err := normalizeChallengeMethod(normalized.ChallengeMethod)
	if err != nil {
		return RenewalCapability{}, err
	}
	normalized.ChallengeMethod = method

	port, err := normalizeHTTPChallengePort(normalized.HTTPPort)
	if err != nil {
		return RenewalCapability{}, err
	}
	normalized.HTTPPort = port

	if normalized.CADir != "" {
		if err := validateCapabilityURL("ca_dir", normalized.CADir); err != nil {
			return RenewalCapability{}, err
		}
	}
	if normalized.Proxy != "" {
		if err := validateCapabilityURL("proxy", normalized.Proxy); err != nil {
			return RenewalCapability{}, err
		}
	}
	if method == challengeDNS01 && normalized.DNSProvider == "" {
		return RenewalCapability{}, fmt.Errorf("capability.dns_provider is required for dns01")
	}
	if _, err := parseACMEAccountKey(normalized.AccountKeyPEM); err != nil {
		return RenewalCapability{}, err
	}
	if _, err := parseACMERegistration(normalized.Registration); err != nil {
		return RenewalCapability{}, err
	}
	return normalized, nil
}

// Validate reports whether the capability is usable.
func (c RenewalCapability) Validate() error {
	_, err := c.Normalize()
	return err
}

// BundleEnabled reports whether the renewed certificate should include its
// issuer bundle. The default is true, matching the controller renewal options.
func (c RenewalCapability) BundleEnabled() bool {
	if c.Bundle == nil {
		return true
	}
	return *c.Bundle
}

// acmeAccount is the registration.User implementation passed to lego.
type acmeAccount struct {
	Email        string
	Key          crypto.Signer
	Registration *acme.ExtendedAccount
}

// GetEmail implements registration.User.
func (a *acmeAccount) GetEmail() string { return a.Email }

// GetPrivateKey implements registration.User.
func (a *acmeAccount) GetPrivateKey() crypto.Signer { return a.Key }

// GetRegistration implements registration.User.
func (a *acmeAccount) GetRegistration() *acme.ExtendedAccount { return a.Registration }

// accountUser parses the account key and registration of a normalized
// capability.
func (c RenewalCapability) accountUser() (*acmeAccount, error) {
	signer, err := parseACMEAccountKey(c.AccountKeyPEM)
	if err != nil {
		return nil, err
	}
	registration, err := parseACMERegistration(c.Registration)
	if err != nil {
		return nil, err
	}
	return &acmeAccount{Email: c.Email, Key: signer, Registration: registration}, nil
}

// normalizeChallengeMethod maps the accepted spellings to the two canonical
// challenge methods.
func normalizeChallengeMethod(value string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "", "http", "http01":
		return challengeHTTP01, nil
	case "dns", "dns01":
		return challengeDNS01, nil
	default:
		return "", fmt.Errorf("capability.challenge_method must be http01 or dns01")
	}
}

// normalizeHTTPChallengePort validates a decimal TCP port and returns it
// without leading zeros. An empty value means the lego default of 80.
func normalizeHTTPChallengePort(value string) (string, error) {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return defaultHTTPChallengePort, nil
	}
	port, err := strconv.Atoi(trimmed)
	if err != nil || port < 1 || port > 65535 {
		return "", fmt.Errorf("capability.http_port must be a TCP port between 1 and 65535")
	}
	return strconv.Itoa(port), nil
}

// validateCapabilityURL validates an optional ACME directory or proxy URL.
func validateCapabilityURL(field, value string) error {
	parsed, err := url.Parse(value)
	if err != nil {
		return fmt.Errorf("capability.%s is not a valid URL: %w", field, err)
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return fmt.Errorf("capability.%s must be an http or https URL", field)
	}
	if parsed.Host == "" {
		return fmt.Errorf("capability.%s must include a host", field)
	}
	return nil
}

// parseACMEAccountKey parses a PEM encoded ACME account private key.
func parseACMEAccountKey(pemValue string) (crypto.Signer, error) {
	if strings.TrimSpace(pemValue) == "" {
		return nil, fmt.Errorf("capability.account_key_pem is required")
	}
	signer, err := certcrypto.ParsePEMPrivateKey([]byte(pemValue))
	if err != nil {
		return nil, fmt.Errorf("capability.account_key_pem is not a valid PEM private key: %w", err)
	}
	return signer, nil
}

// parseACMERegistration parses the ACME account registration in either the
// controller AcmeRegistration shape ({body, uri}) or the lego ExtendedAccount
// shape (with accountURL). The account URL is required for a renewal.
func parseACMERegistration(value string) (*acme.ExtendedAccount, error) {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return nil, fmt.Errorf("capability.registration is required")
	}
	var shape struct {
		Body json.RawMessage `json:"body"`
		URI  string          `json:"uri"`
	}
	if err := json.Unmarshal([]byte(trimmed), &shape); err != nil {
		return nil, fmt.Errorf("capability.registration must be valid JSON: %w", err)
	}
	account := &acme.ExtendedAccount{}
	if len(shape.Body) > 0 && !bytes.Equal(bytes.TrimSpace(shape.Body), []byte("null")) {
		if err := json.Unmarshal(shape.Body, &account.Account); err != nil {
			return nil, fmt.Errorf("capability.registration body is invalid: %w", err)
		}
		account.Location = strings.TrimSpace(shape.URI)
	} else {
		if err := json.Unmarshal([]byte(trimmed), account); err != nil {
			return nil, fmt.Errorf("capability.registration must be a JSON object: %w", err)
		}
		if account.Location == "" {
			account.Location = strings.TrimSpace(shape.URI)
		}
	}
	if strings.TrimSpace(account.Location) == "" {
		return nil, fmt.Errorf("capability.registration must include the account URL")
	}
	return account, nil
}

// decodeRegistrationValue accepts a JSON string or a JSON object and stores the
// canonical JSON text.
func decodeRegistrationValue(raw json.RawMessage) (string, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return "", nil
	}
	switch trimmed[0] {
	case '"':
		var text string
		if err := json.Unmarshal(trimmed, &text); err != nil {
			return "", fmt.Errorf("capability.registration must be a JSON string or object: %w", err)
		}
		return strings.TrimSpace(text), nil
	case '{':
		return string(trimmed), nil
	default:
		return "", fmt.Errorf("capability.registration must be a JSON string or object")
	}
}

// decodeHTTPPortValue accepts a JSON string or integer port.
func decodeHTTPPortValue(raw json.RawMessage) (string, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return "", nil
	}
	if trimmed[0] == '"' {
		var text string
		if err := json.Unmarshal(trimmed, &text); err != nil {
			return "", fmt.Errorf("capability.http_port must be a string or integer: %w", err)
		}
		return text, nil
	}
	var number json.Number
	if err := json.Unmarshal(trimmed, &number); err != nil {
		return "", fmt.Errorf("capability.http_port must be a string or integer: %w", err)
	}
	return number.String(), nil
}

// decodeDNSEnv converts a dns_env object into a string map. Scalar values are
// stringified; nested objects and arrays are rejected because lego providers
// only read environment strings.
func decodeDNSEnv(raw map[string]json.RawMessage) (map[string]string, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	out := make(map[string]string, len(raw))
	for key, value := range raw {
		trimmed := bytes.TrimSpace(value)
		if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
			out[key] = ""
			continue
		}
		switch trimmed[0] {
		case '"':
			var text string
			if err := json.Unmarshal(trimmed, &text); err != nil {
				return nil, fmt.Errorf("capability.dns_env.%s must be a string", key)
			}
			out[key] = text
		case '{', '[':
			return nil, fmt.Errorf("capability.dns_env.%s must be a scalar value", key)
		default:
			var literal any
			if err := json.Unmarshal(trimmed, &literal); err != nil {
				return nil, fmt.Errorf("capability.dns_env.%s must be a scalar value", key)
			}
			out[key] = fmt.Sprint(literal)
		}
	}
	return out, nil
}

// Ensure the account type satisfies the lego registration contract.
var _ registration.User = (*acmeAccount)(nil)
