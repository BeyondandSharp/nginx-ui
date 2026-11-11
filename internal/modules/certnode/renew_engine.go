package certnode

import (
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/nodedb/certshard"
	"github.com/go-acme/lego/v5/certcrypto"
	"github.com/go-acme/lego/v5/certificate"
	"github.com/go-acme/lego/v5/challenge"
	"github.com/go-acme/lego/v5/challenge/dns01"
	"github.com/go-acme/lego/v5/challenge/http01"
	"github.com/go-acme/lego/v5/lego"
	dnsproviders "github.com/go-acme/lego/v5/providers/dns"
)

const (
	// renewalTimeout bounds one ACME renewal when the caller did not set a
	// shorter deadline.
	renewalTimeout = 10 * time.Minute
	// certificateFileMode is the mode of the renewed leaf certificate file.
	certificateFileMode = os.FileMode(0o644)
	// privateKeyFileMode is the mode of the renewed private key file.
	privateKeyFileMode = os.FileMode(0o600)
	// certificateDirectoryMode is the mode used when creating missing
	// certificate directories.
	certificateDirectoryMode = os.FileMode(0o755)
)

// RenewalResource is the existing lego certificate resource rebuilt from the
// stored sealed material and the non-secret record fields.
type RenewalResource struct {
	// ID is the optional stored resource id.
	ID string
	// Domains are the identifiers requested in the renewal order.
	Domains []string
	// KeyType is derived from the stored private key.
	KeyType certcrypto.KeyType
	// PreferredChain, Profile and the certificate URLs come from the record or
	// its payload.
	PreferredChain string
	Profile        string
	CertURL        string
	CertStableURL  string
	// PrivateKey, Certificate, IssuerCertificate and CSR are the PEM encoded
	// material read from the sealed record. They are never logged.
	PrivateKey        []byte
	Certificate       []byte
	IssuerCertificate []byte
	CSR               []byte
}

// certificateResource renders the lego resource. It mirrors
// model.CertificateResource.GetResource so the node and the controller renew
// from the same fields.
func (r RenewalResource) certificateResource() certificate.Resource {
	return certificate.Resource{
		ID:                r.ID,
		Domains:           r.Domains,
		KeyType:           r.KeyType,
		PreferredChain:    r.PreferredChain,
		Profile:           r.Profile,
		CertURL:           r.CertURL,
		CertStableURL:     r.CertStableURL,
		PrivateKey:        r.PrivateKey,
		Certificate:       r.Certificate,
		IssuerCertificate: r.IssuerCertificate,
		CSR:               r.CSR,
	}
}

// RenewRequest is the input of one renewal execution.
type RenewRequest struct {
	// Capability is the normalized per-call ACME capability.
	Capability RenewalCapability
	// Resource is the stored certificate resource.
	Resource RenewalResource
}

// Renewer executes one ACME renewal. LegoRenewer is the production
// implementation; tests inject a fake so no live ACME server is needed.
type Renewer interface {
	Renew(ctx context.Context, request RenewRequest) (certificate.Resource, error)
}

// LegoRenewer renews a certificate with lego v5 using the capability of the
// action call.
type LegoRenewer struct{}

// Renew builds the lego client from the scoped capability, configures the
// challenge provider and calls Certificate.Renew with the rebuilt resource.
// The private key is reused when lego needs to create a new order, so the
// renewed certificate always matches the stored key material.
func (LegoRenewer) Renew(ctx context.Context, request RenewRequest) (certificate.Resource, error) {
	capability, err := request.Capability.Normalize()
	if err != nil {
		return certificate.Resource{}, err
	}
	user, err := capability.accountUser()
	if err != nil {
		return certificate.Resource{}, err
	}
	config := lego.NewConfig(user)
	if capability.CADir != "" {
		config.CADirURL = capability.CADir
	}
	if capability.Proxy != "" {
		proxyURL, err := url.Parse(capability.Proxy)
		if err != nil {
			return certificate.Resource{}, fmt.Errorf("capability.proxy: %w", err)
		}
		config.HTTPClient.Transport = &http.Transport{Proxy: http.ProxyURL(proxyURL)}
	}
	client, err := lego.NewClient(config)
	if err != nil {
		return certificate.Resource{}, fmt.Errorf("create ACME client: %w", err)
	}
	if err := configureChallenge(client.Challenge, capability); err != nil {
		return certificate.Resource{}, err
	}
	options := &certificate.RenewOptions{
		Bundle:           capability.BundleEnabled(),
		MustStaple:       capability.MustStaple,
		Profile:          request.Resource.Profile,
		PreferredChain:   request.Resource.PreferredChain,
		EnableCommonName: capability.EnableCommonName,
	}
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, renewalTimeout)
		defer cancel()
	}
	renewed, err := client.Certificate.Renew(ctx, request.Resource.certificateResource(), options)
	if err != nil {
		return certificate.Resource{}, fmt.Errorf("renew certificate: %w", err)
	}
	if renewed == nil {
		return certificate.Resource{}, fmt.Errorf("renew certificate: empty result")
	}
	return *renewed, nil
}

// challengeManager is the part of the lego solver manager the renewal uses.
type challengeManager interface {
	SetHTTP01Provider(provider challenge.Provider, opts ...http01.ChallengeOption) error
	SetDNS01Provider(provider challenge.Provider, opts ...dns01.ChallengeOption) error
}

// newDNSChallengeProvider is the lego DNS provider factory. Tests replace it to
// inspect provider selection and the applied dns_env without network access.
var newDNSChallengeProvider = dnsproviders.NewDNSChallengeProviderByName

// configureChallenge installs the challenge provider selected by the
// capability. For dns01 the provider credentials are applied only while the
// lego provider is constructed and then restored, so a long-lived worker does
// not keep another account's secrets in its environment.
func configureChallenge(manager challengeManager, capability RenewalCapability) error {
	method, err := normalizeChallengeMethod(capability.ChallengeMethod)
	if err != nil {
		return err
	}
	switch method {
	case challengeHTTP01:
		port, err := normalizeHTTPChallengePort(capability.HTTPPort)
		if err != nil {
			return err
		}
		return manager.SetHTTP01Provider(http01.NewProviderServer("", port))
	case challengeDNS01:
		if capability.DNSProvider == "" {
			return fmt.Errorf("capability.dns_provider is required for dns01")
		}
		provider, err := withDNSEnv(capability.DNSEnv, func() (challenge.Provider, error) {
			return newDNSChallengeProvider(capability.DNSProvider)
		})
		if err != nil {
			return fmt.Errorf("create dns01 provider %q: %w", capability.DNSProvider, err)
		}
		return manager.SetDNS01Provider(provider)
	default:
		return fmt.Errorf("capability.challenge_method must be http01 or dns01")
	}
}

// withDNSEnv applies the provider environment while fn runs. Every variable is
// restored or unset afterwards, also when fn fails.
func withDNSEnv(env map[string]string, fn func() (challenge.Provider, error)) (challenge.Provider, error) {
	if len(env) == 0 {
		return fn()
	}
	type savedValue struct {
		value   string
		present bool
	}
	saved := make(map[string]savedValue, len(env))
	restore := func() {
		for key, item := range saved {
			if item.present {
				_ = os.Setenv(key, item.value)
				continue
			}
			_ = os.Unsetenv(key)
		}
	}
	for key, value := range env {
		if current, present := os.LookupEnv(key); present {
			saved[key] = savedValue{value: current, present: true}
		} else {
			saved[key] = savedValue{}
		}
		if err := os.Setenv(key, value); err != nil {
			restore()
			return nil, fmt.Errorf("apply dns_env %s: %w", key, err)
		}
	}
	defer restore()
	return fn()
}

// buildRenewalResource rebuilds the lego certificate resource from the stored
// material and the non-secret record fields. The payload may carry the
// certificate URLs, preferred chain and profile produced by an earlier
// issuance.
func buildRenewalResource(cert certshard.Cert, material certshard.Material, capability RenewalCapability) (RenewalResource, error) {
	if len(material.PrivateKey) == 0 {
		return RenewalResource{}, fmt.Errorf("certificate material has no private key; seed the material before renewal")
	}
	if len(material.Certificate) == 0 {
		return RenewalResource{}, fmt.Errorf("certificate material has no certificate; seed the material before renewal")
	}
	signer, err := certcrypto.ParsePEMPrivateKey(material.PrivateKey)
	if err != nil {
		return RenewalResource{}, fmt.Errorf("certificate material private key cannot be parsed: %w", err)
	}
	keyType, err := certcrypto.GetPrivateKeyType(signer)
	if err != nil {
		return RenewalResource{}, fmt.Errorf("certificate material private key type cannot be determined: %w", err)
	}
	domains := nonNilStrings(cert.Domains)
	if len(domains) == 0 && strings.TrimSpace(material.Domain) != "" {
		domains = []string{material.Domain}
	}
	if len(domains) == 0 {
		return RenewalResource{}, fmt.Errorf("certificate record %s has no domains", cert.UID)
	}
	payload := cert.Payload
	return RenewalResource{
		ID:                payloadString(payload, "resource_id", "resourceId"),
		Domains:           domains,
		KeyType:           keyType,
		PreferredChain:    firstNonEmpty(capability.PreferredChain, payloadString(payload, "preferred_chain", "preferredChain")),
		Profile:           firstNonEmpty(capability.Profile, cert.Profile, payloadString(payload, "profile")),
		CertURL:           payloadString(payload, "cert_url", "certUrl", "certURL"),
		CertStableURL:     payloadString(payload, "cert_stable_url", "certStableUrl", "certStableURL"),
		PrivateKey:        material.PrivateKey,
		Certificate:       material.Certificate,
		IssuerCertificate: material.IssuerCertificate,
		CSR:               material.CSR,
	}, nil
}

// parseRenewedCertificate returns the leaf of a PEM bundle returned by lego.
func parseRenewedCertificate(data []byte) (*x509.Certificate, error) {
	bundle, err := certcrypto.ParsePEMBundle(data)
	if err != nil {
		return nil, fmt.Errorf("renewed certificate cannot be parsed: %w", err)
	}
	if len(bundle) == 0 {
		return nil, fmt.Errorf("renewed certificate is empty")
	}
	return bundle[0], nil
}

// certificateFingerprint returns the lower-case hex SHA-256 of the certificate
// DER, the format the controller stores.
func certificateFingerprint(leaf *x509.Certificate) string {
	return sha256Hex(leaf.Raw)
}

// certificateNotAfterPEM returns the leaf expiry of a stored PEM bundle.
func certificateNotAfterPEM(data []byte) (time.Time, error) {
	bundle, err := certcrypto.ParsePEMBundle(data)
	if err != nil {
		return time.Time{}, fmt.Errorf("stored certificate cannot be parsed: %w", err)
	}
	if len(bundle) == 0 {
		return time.Time{}, fmt.Errorf("stored certificate is empty")
	}
	return bundle[0].NotAfter.UTC(), nil
}

// privateKeyFilePath returns the recorded private key path of a record. The
// recorded file entry wins over the configured path.
func privateKeyFilePath(cert certshard.Cert) string {
	for _, file := range cert.Files {
		if file.Kind == certshard.FileKindPrivateKey && strings.TrimSpace(file.Path) != "" {
			return file.Path
		}
	}
	return strings.TrimSpace(cert.SSLCertificateKeyPath)
}

// writeRenewedFiles writes the renewed certificate and private key
// atomically: both targets are validated, then both files are staged as
// exclusive temporary files next to their targets, and only then renamed over
// them. A staging failure leaves the previous target files in place.
func writeRenewedFiles(certificatePath, keyPath string, certificatePEM, keyPEM []byte) error {
	if strings.TrimSpace(certificatePath) == "" {
		return fmt.Errorf("certificate path is not recorded")
	}
	if strings.TrimSpace(keyPath) == "" {
		return fmt.Errorf("private key path is not recorded")
	}
	if len(certificatePEM) == 0 {
		return fmt.Errorf("renewed certificate is empty")
	}
	if len(keyPEM) == 0 {
		return fmt.Errorf("renewed private key is empty")
	}
	if err := ensureReplaceableFile(certificatePath); err != nil {
		return fmt.Errorf("certificate path %s: %w", certificatePath, err)
	}
	if err := ensureReplaceableFile(keyPath); err != nil {
		return fmt.Errorf("private key path %s: %w", keyPath, err)
	}
	certificateTemp, err := stageFile(certificatePath, certificatePEM, certificateFileMode)
	if err != nil {
		return fmt.Errorf("stage renewed certificate: %w", err)
	}
	defer removeStaged(certificateTemp)
	keyTemp, err := stageFile(keyPath, keyPEM, privateKeyFileMode)
	if err != nil {
		return fmt.Errorf("stage renewed private key: %w", err)
	}
	defer removeStaged(keyTemp)
	if err := os.Rename(certificateTemp, certificatePath); err != nil {
		return fmt.Errorf("replace certificate file %s: %w", certificatePath, err)
	}
	certificateTemp = ""
	if err := os.Rename(keyTemp, keyPath); err != nil {
		return fmt.Errorf("replace private key file %s: %w", keyPath, err)
	}
	keyTemp = ""
	return nil
}

// ensureReplaceableFile rejects a target that cannot be atomically replaced,
// such as a directory or a non-regular file, before either file is renamed.
func ensureReplaceableFile(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.IsDir() {
		return fmt.Errorf("is a directory")
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("is not a regular file")
	}
	return nil
}

// stageFile writes content to an exclusive temporary file in the target
// directory and applies perm before closing it. The target itself is never
// opened, so a half-written file can never be observed under the final name.
func stageFile(path string, content []byte, perm os.FileMode) (string, error) {
	directory := filepath.Dir(path)
	if err := os.MkdirAll(directory, certificateDirectoryMode); err != nil {
		return "", fmt.Errorf("create directory %s: %w", directory, err)
	}
	file, err := os.CreateTemp(directory, "."+filepath.Base(path)+".*.tmp")
	if err != nil {
		return "", err
	}
	tempPath := file.Name()
	cleanup := func() {
		_ = file.Close()
		_ = os.Remove(tempPath)
	}
	if _, err := file.Write(content); err != nil {
		cleanup()
		return "", err
	}
	if err := file.Chmod(perm); err != nil {
		cleanup()
		return "", err
	}
	if err := file.Sync(); err != nil {
		cleanup()
		return "", err
	}
	if err := file.Close(); err != nil {
		_ = os.Remove(tempPath)
		return "", err
	}
	return tempPath, nil
}

// removeStaged removes a temporary file that was not renamed into place.
func removeStaged(path string) {
	if path == "" {
		return
	}
	_ = os.Remove(path)
}

// updatedRenewedFiles returns the record file set with the renewed certificate
// and private key digests, sizes and timestamps. Missing entries are added so
// the record describes the files it actually wrote.
func updatedRenewedFiles(files []certshard.CertFile, certificatePath, keyPath string, certificatePEM, keyPEM []byte, now time.Time) []certshard.CertFile {
	updated := make([]certshard.CertFile, 0, len(files)+2)
	seenCertificate := false
	seenKey := false
	for _, file := range files {
		switch {
		case file.Kind == certshard.FileKindCertificate && file.Path == certificatePath:
			file.SHA256 = sha256Hex(certificatePEM)
			file.Size = int64(len(certificatePEM))
			file.UpdatedAt = timePointer(now)
			seenCertificate = true
		case file.Kind == certshard.FileKindPrivateKey && file.Path == keyPath:
			file.SHA256 = sha256Hex(keyPEM)
			file.Size = int64(len(keyPEM))
			file.UpdatedAt = timePointer(now)
			seenKey = true
		}
		updated = append(updated, file)
	}
	if !seenCertificate {
		updated = append(updated, certshard.CertFile{
			Kind: certshard.FileKindCertificate, Path: certificatePath,
			SHA256: sha256Hex(certificatePEM), Size: int64(len(certificatePEM)), UpdatedAt: timePointer(now),
		})
	}
	if !seenKey {
		updated = append(updated, certshard.CertFile{
			Kind: certshard.FileKindPrivateKey, Path: keyPath,
			SHA256: sha256Hex(keyPEM), Size: int64(len(keyPEM)), UpdatedAt: timePointer(now),
		})
	}
	return updated
}

// updatedRenewalPayload records the non-secret renewal results in the payload.
// The legacy id and every unrelated payload key are preserved.
func updatedRenewalPayload(payload certshard.Payload, notAfter time.Time, renewed certificate.Resource, now time.Time) certshard.Payload {
	updated := clonePayload(payload)
	setPayloadString(updated, "not_after", notAfter.UTC().Format(time.RFC3339))
	setPayloadString(updated, "last_renewed_at", now.UTC().Format(time.RFC3339))
	if value := strings.TrimSpace(renewed.CertURL); value != "" {
		setPayloadString(updated, "cert_url", value)
	}
	if value := strings.TrimSpace(renewed.CertStableURL); value != "" {
		setPayloadString(updated, "cert_stable_url", value)
	}
	if value := strings.TrimSpace(renewed.PreferredChain); value != "" {
		setPayloadString(updated, "preferred_chain", value)
	}
	if value := strings.TrimSpace(renewed.Profile); value != "" {
		setPayloadString(updated, "profile", value)
	}
	return updated
}

// payloadString returns the first non-empty string value among keys.
func payloadString(payload certshard.Payload, keys ...string) string {
	for _, key := range keys {
		raw, ok := payload[key]
		if !ok {
			continue
		}
		var value string
		if err := json.Unmarshal(raw, &value); err != nil {
			continue
		}
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

// setPayloadString stores a canonical JSON string in the payload.
func setPayloadString(payload certshard.Payload, key, value string) {
	encoded, err := json.Marshal(value)
	if err != nil {
		return
	}
	payload[key] = encoded
}

// sha256Hex returns the lower-case hex SHA-256 of data.
func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// timePointer returns a pointer to a UTC copy of now.
func timePointer(now time.Time) *time.Time {
	value := now.UTC()
	return &value
}

// firstNonEmpty returns the first non-empty trimmed value.
func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			return trimmed
		}
	}
	return ""
}
