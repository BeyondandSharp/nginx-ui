package noderenewal

import (
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"strings"

	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/settings"
)

// Capability is the scoped ACME/DNS credential one certificate renewal needs.
// It is built per call from the controller configuration, handed to the
// cert-store-node renewal.run action in the action parameters, and never
// persisted or logged. The JSON names are the renewal.run contract.
type Capability struct {
	// CADir is the ACME directory URL of the account.
	CADir string `json:"ca_dir,omitempty"`
	// Email is the ACME account contact address.
	Email string `json:"email,omitempty"`
	// AccountKeyPEM is the PKCS#8 PEM of the ACME account key.
	AccountKeyPEM string `json:"account_key_pem,omitempty"`
	// Registration is the serialized ACME account registration. It follows the
	// lego ExtendedAccount shape (account fields plus accountURL) and is sent as
	// a JSON string, the same shape the acme-node module has always received.
	Registration string `json:"registration,omitempty"`
	// Proxy is the HTTP proxy of the ACME account.
	Proxy string `json:"proxy,omitempty"`
	// ChallengeMethod is the ACME challenge method.
	ChallengeMethod string `json:"challenge_method,omitempty"`
	// DNSProvider is the lego provider code of a DNS-01 challenge.
	DNSProvider string `json:"dns_provider,omitempty"`
	// DNSEnv is the provider configuration of a DNS-01 challenge.
	DNSEnv map[string]string `json:"dns_env,omitempty"`
	// HTTPPort is the port the HTTP-01 challenge listener binds.
	HTTPPort string `json:"http_port,omitempty"`
	// PreferredChain is the preferred issuer chain of the certificate.
	PreferredChain string `json:"preferred_chain,omitempty"`
	// MustStaple requests an OCSP must-staple certificate.
	MustStaple bool `json:"must_staple"`
	// Profile is the ACME certificate profile.
	Profile string `json:"profile,omitempty"`
	// Bundle always requests the full chain.
	Bundle bool `json:"bundle"`
	// EnableCommonName adds the first domain to the common name.
	EnableCommonName bool `json:"enable_common_name"`
	// KeyType is the requested certificate key type.
	KeyType string `json:"key_type,omitempty"`
}

// capabilityDependencies are the controller lookups of the builder. Tests
// replace them with fixtures.
var capabilityDependencies = struct {
	loadACMEUser        func(id uint64) (*model.AcmeUser, error)
	loadDefaultACMEUser func() (*model.AcmeUser, error)
	loadDNSCredential   func(id uint64) (*model.DnsCredential, error)
	httpChallengePort   func() string
	defaultCADir        func() string
}{
	loadACMEUser:        loadACMEUserByID,
	loadDefaultACMEUser: loadDefaultACMEUser,
	loadDNSCredential:   loadDNSCredentialByID,
	httpChallengePort: func() string {
		return strings.TrimSpace(settings.CertSettings.HTTPChallengePort)
	},
	defaultCADir: settings.CertSettings.GetCADir,
}

// BuildCapability renders the scoped renewal capability of one certificate.
//
// The ACME account key is decrypted through the model serializer from the
// controller row; the DNS credential configuration is likewise decrypted. No
// caller may store or log the result.
func BuildCapability(cert *model.Cert) (Capability, error) {
	if cert == nil {
		return Capability{}, errors.New("certificate is nil")
	}
	user, err := resolveACMEUser(cert)
	if err != nil {
		return Capability{}, err
	}
	accountKey, err := accountKeyPEM(user)
	if err != nil {
		return Capability{}, err
	}
	capability := Capability{
		CADir:            firstNonEmpty(user.CADir, capabilityDependencies.defaultCADir()),
		Email:            strings.TrimSpace(user.Email),
		AccountKeyPEM:    accountKey,
		Registration:     registrationJSON(user),
		Proxy:            strings.TrimSpace(user.Proxy),
		ChallengeMethod:  strings.TrimSpace(cert.ChallengeMethod),
		HTTPPort:         capabilityDependencies.httpChallengePort(),
		PreferredChain:   preferredChain(cert),
		MustStaple:       cert.MustStaple,
		Profile:          cert.Profile,
		Bundle:           true,
		EnableCommonName: cert.EnableCommonName,
		KeyType:          string(cert.GetKeyType()),
	}
	if isDNSChallenge(capability.ChallengeMethod) {
		if err := applyDNSChallenge(cert, &capability); err != nil {
			return Capability{}, err
		}
	}
	return capability, nil
}

// resolveACMEUser loads the account recorded on the certificate, or the
// controller default account when the certificate does not name one.
func resolveACMEUser(cert *model.Cert) (*model.AcmeUser, error) {
	if cert.ACMEUserID != 0 {
		user, err := capabilityDependencies.loadACMEUser(cert.ACMEUserID)
		if err != nil {
			return nil, fmt.Errorf("load ACME account %d: %w", cert.ACMEUserID, err)
		}
		return user, nil
	}
	user, err := capabilityDependencies.loadDefaultACMEUser()
	if err != nil {
		return nil, fmt.Errorf("load default ACME account: %w", err)
	}
	return user, nil
}

// loadACMEUserByID reads one ACME account. The model serializer decrypts the
// account key.
func loadACMEUserByID(id uint64) (*model.AcmeUser, error) {
	db := model.UseDB()
	if db == nil {
		return nil, errors.New("controller database is unavailable")
	}
	var user model.AcmeUser
	if err := db.First(&user, id).Error; err != nil {
		return nil, err
	}
	return &user, nil
}

// loadDefaultACMEUser resolves the controller default account from the
// certificate settings. The account must already be registered: renewal does
// not create a new ACME identity behind the operator's back.
func loadDefaultACMEUser() (*model.AcmeUser, error) {
	email := strings.TrimSpace(settings.CertSettings.Email)
	if email == "" {
		return nil, errors.New("no certificate email is configured for the default ACME account")
	}
	db := model.UseDB()
	if db == nil {
		return nil, errors.New("controller database is unavailable")
	}
	var user model.AcmeUser
	if err := db.Where("email = ? AND ca_dir = ?", email, settings.CertSettings.GetCADir()).First(&user).Error; err != nil {
		return nil, fmt.Errorf("find the default ACME account (register it again from the certificate page): %w", err)
	}
	return &user, nil
}

// loadDNSCredentialByID reads one DNS credential. The model serializer decrypts
// the provider configuration.
func loadDNSCredentialByID(id uint64) (*model.DnsCredential, error) {
	db := model.UseDB()
	if db == nil {
		return nil, errors.New("controller database is unavailable")
	}
	var credential model.DnsCredential
	if err := db.First(&credential, id).Error; err != nil {
		return nil, err
	}
	return &credential, nil
}

// accountKeyPEM encodes the ACME account key as a PKCS#8 PEM block.
func accountKeyPEM(user *model.AcmeUser) (string, error) {
	if user == nil {
		return "", errors.New("ACME account is nil")
	}
	if user.Key.D == nil || user.Key.X == nil || user.Key.Y == nil {
		return "", errors.New("ACME account key is missing")
	}
	der, err := x509.MarshalPKCS8PrivateKey(user.GetPrivateKey())
	if err != nil {
		return "", fmt.Errorf("encode ACME account key: %w", err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})), nil
}

// registrationJSON serializes the ACME account registration in the
// ExtendedAccount shape the renewal engine parses.
func registrationJSON(user *model.AcmeUser) string {
	if user == nil {
		return ""
	}
	body, err := json.Marshal(user.Registration.Body)
	if err != nil {
		return ""
	}
	var account map[string]any
	if err := json.Unmarshal(body, &account); err != nil {
		return ""
	}
	account["accountURL"] = strings.TrimSpace(user.Registration.URI)
	encoded, err := json.Marshal(account)
	if err != nil {
		return ""
	}
	return string(encoded)
}

// applyDNSChallenge fills the DNS provider and its environment from the
// credential the certificate references.
func applyDNSChallenge(cert *model.Cert, capability *Capability) error {
	if cert.DnsCredentialID == 0 {
		return errors.New("the certificate uses DNS-01 but has no DNS credential")
	}
	credential, err := capabilityDependencies.loadDNSCredential(cert.DnsCredentialID)
	if err != nil {
		return fmt.Errorf("load DNS credential %d: %w", cert.DnsCredentialID, err)
	}
	provider := strings.TrimSpace(credential.ProviderCode)
	if provider == "" {
		provider = strings.TrimSpace(credential.Provider)
	}
	if provider == "" {
		return fmt.Errorf("DNS credential %d has no provider code", credential.ID)
	}
	capability.DNSProvider = provider
	capability.DNSEnv = dnsEnvironment(credential)
	return nil
}

// dnsEnvironment merges the credential provider configuration into the
// environment the lego DNS provider expects. A missing configuration yields an
// empty map.
func dnsEnvironment(credential *model.DnsCredential) map[string]string {
	env := make(map[string]string)
	if credential == nil || credential.Config == nil || credential.Config.Configuration == nil {
		return env
	}
	for key, value := range credential.Config.Configuration.Credentials {
		env[key] = value
	}
	for key, value := range credential.Config.Configuration.Additional {
		env[key] = value
	}
	return env
}

// preferredChain returns the chain the certificate resource recorded, when the
// row was loaded with its resource.
func preferredChain(cert *model.Cert) string {
	if cert == nil || cert.Resource == nil || cert.Resource.Resource == nil {
		return ""
	}
	return strings.TrimSpace(cert.Resource.Resource.PreferredChain)
}

// isDNSChallenge reports whether the method selects a DNS-01 challenge.
func isDNSChallenge(method string) bool {
	switch strings.ToLower(strings.TrimSpace(method)) {
	case "dns01", "dns":
		return true
	default:
		return false
	}
}

// firstNonEmpty returns fallback when value is blank.
func firstNonEmpty(value, fallback string) string {
	if strings.TrimSpace(value) == "" {
		return fallback
	}
	return value
}
