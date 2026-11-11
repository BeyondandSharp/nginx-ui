package nodeapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"

	"github.com/0xJacky/Nginx-UI/internal/agentclient"
	"github.com/0xJacky/Nginx-UI/internal/modules/certnode"
	"github.com/0xJacky/Nginx-UI/internal/modules/certstore/nodeseed"
	"github.com/0xJacky/Nginx-UI/internal/nodedb/certshard"
	"github.com/0xJacky/Nginx-UI/model"
)

// CertificateWrite is the controller-shaped certificate payload of the add and
// modify routes. The adapter folds it into one certs.create or certs.update
// record: the scalar fields and ssl paths go to the record columns, the ACME
// flags and the controller configuration references go to the record payload,
// and the optional PEM pair travels separately so the node writes it only under
// the allowed roots.
//
// The adapter never copies the certificate row of the controller into a record:
// the record is built from this request alone, which keeps a node-native create
// independent of the controller certificate table.
type CertificateWrite struct {
	// Name is the human-readable certificate name.
	Name string
	// Domains lists the certificate domains.
	Domains []string
	// Filename is the nginx configuration filename the certificate belongs to.
	Filename string
	// SSLCertificatePath is the configured certificate file path. It is
	// required, absolute and bounded by the allowed roots when a PEM pair is
	// supplied.
	SSLCertificatePath string
	// SSLCertificateKeyPath is the configured private key file path. It is
	// required, absolute and bounded by the allowed roots when a PEM pair is
	// supplied.
	SSLCertificateKeyPath string
	// SSLCertificate is the optional PEM leaf certificate. It must be supplied
	// together with SSLCertificateKey.
	SSLCertificate string
	// SSLCertificateKey is the optional PEM private key. It must be supplied
	// together with SSLCertificate.
	SSLCertificateKey string
	// AutoCert is the controller auto-cert state.
	AutoCert int
	// ChallengeMethod is the ACME challenge method, empty, "http01" or "dns01".
	ChallengeMethod string
	// Profile is the ACME profile.
	Profile string
	// KeyType is the normalized certificate key type, for example "EC256" or
	// "RSA2048". An empty value leaves the selection to the caller.
	KeyType string
	// IssueNodeID records where the material is produced. The HTTP handler sets
	// it to the selected node (zero for the local full core).
	IssueNodeID uint64
	// SyncNodeIDs lists the deployment targets.
	SyncNodeIDs []uint64
	// DNSCredentialID references the controller DNS credential configuration.
	DNSCredentialID uint64
	// ACMEUserID references the controller ACME account configuration.
	ACMEUserID uint64
	// MustStaple requests the TLS must-staple extension on issuance.
	MustStaple bool
	// LegoDisableCNAMESupport disables the lego CNAME following of DNS-01.
	LegoDisableCNAMESupport bool
	// DisableAuthoritativeNSPropagation asks the DNS provider to skip
	// propagation checks against authoritative nameservers.
	DisableAuthoritativeNSPropagation bool
	// EnableCommonName asks the issuer for a common name in addition to SANs.
	EnableCommonName bool
	// RevokeOld revokes the superseded certificate after a renewal.
	RevokeOld bool
	// SelfSignedConfig carries the self-signed generation parameters of a
	// self-signed record: the IP SANs and the validity period. It is written
	// into the record payload only when it is not nil, so an ordinary ACME
	// write keeps the stored value of an existing record.
	SelfSignedConfig *SelfSignedConfig
	// AllowedRoots bounds the PEM pair write on the node. The HTTP handler
	// fills it from the nginx configuration directories; an empty list keeps a
	// supplied PEM pair unwritable.
	AllowedRoots []string
}

// Create creates one certificate record on the selected node through
// certs.create. It activates the module and seeds the node database exactly
// like Get, so the first create can initialize the local node database. The
// node allocates the external uid and the transitional legacy id; the returned
// certificate is the node record in the controller HTTP shape and never carries
// certificate or private key bytes.
func Create(ctx context.Context, node *model.Node, client *agentclient.Client, request CertificateWrite) (Certificate, error) {
	return defaultClient.Create(ctx, node, client, request)
}

// Create creates one certificate record on the selected node.
func (c *Client) Create(ctx context.Context, node *model.Node, client *agentclient.Client, request CertificateWrite) (Certificate, error) {
	if c == nil {
		return Certificate{}, errors.New("certificate node api client is nil")
	}
	nodeKey, err := c.prepare(ctx, node, client)
	if err != nil {
		return Certificate{}, err
	}
	raw, err := c.run.Run(ctx, node, client, ModuleName, ActionCreate, certificateWriteParams(nodeKey, request))
	if err != nil {
		return Certificate{}, fmt.Errorf("create certificate on node %s: %w", nodeKey, err)
	}
	if actionErr := nodeseed.ModuleActionError(raw); actionErr != nil {
		return Certificate{}, fmt.Errorf("create certificate on node %s: %w", nodeKey, actionErr)
	}
	certificate, err := decodeCertificateWrite(raw, nodeKey, "create")
	if err != nil {
		return Certificate{}, err
	}
	if certificate.LegacyID == 0 {
		return Certificate{}, fmt.Errorf("node %s created a certificate without a legacy id", nodeKey)
	}
	return certificate, nil
}

// Update replaces one certificate record selected by its transitional legacy id
// through certs.update. The request is a full-field update of the record: the
// stored uid, legacy id, fingerprint, issuance status and file metadata stay
// node-owned, and an optional PEM pair replaces the recorded files under the
// allowed roots. A missing record is reported as ErrNotFound. The returned
// certificate never carries certificate or private key bytes.
func Update(ctx context.Context, node *model.Node, client *agentclient.Client, legacyID uint64, request CertificateWrite) (Certificate, error) {
	return defaultClient.Update(ctx, node, client, legacyID, request)
}

// Update replaces one certificate record selected by its transitional legacy
// id.
func (c *Client) Update(ctx context.Context, node *model.Node, client *agentclient.Client, legacyID uint64, request CertificateWrite) (Certificate, error) {
	if c == nil {
		return Certificate{}, errors.New("certificate node api client is nil")
	}
	if legacyID == 0 {
		return Certificate{}, ErrInvalidLegacyID
	}
	if legacyID > uint64(math.MaxInt64) {
		return Certificate{}, fmt.Errorf("%w: %d is beyond the signed integer range", ErrInvalidLegacyID, legacyID)
	}
	nodeKey, err := c.prepare(ctx, node, client)
	if err != nil {
		return Certificate{}, err
	}
	params := certificateWriteParams(nodeKey, request)
	params["legacy_id"] = int64(legacyID)
	raw, err := c.run.Run(ctx, node, client, ModuleName, ActionUpdate, params)
	if err != nil {
		return Certificate{}, fmt.Errorf("update certificate %d on node %s: %w", legacyID, nodeKey, err)
	}
	if actionErr := nodeseed.ModuleActionError(raw); actionErr != nil {
		if moduleReportedNotFound(raw, actionErr) {
			return Certificate{}, fmt.Errorf("%w: legacy id %d on node %s", ErrNotFound, legacyID, nodeKey)
		}
		return Certificate{}, fmt.Errorf("update certificate %d on node %s: %w", legacyID, nodeKey, actionErr)
	}
	certificate, err := decodeCertificateWrite(raw, nodeKey, "update")
	if err != nil {
		return Certificate{}, err
	}
	if certificate.LegacyID != legacyID {
		return Certificate{}, fmt.Errorf("node %s returned certificate %d for legacy id %d", nodeKey, certificate.LegacyID, legacyID)
	}
	return certificate, nil
}

// certificateWriteParams renders the certs.create or certs.update parameters.
// An update adds its legacy id selector to the returned map.
func certificateWriteParams(nodeKey string, request CertificateWrite) map[string]any {
	record := certnode.SeedCertificate{
		Name:                  request.Name,
		Filename:              request.Filename,
		SSLCertificatePath:    request.SSLCertificatePath,
		SSLCertificateKeyPath: request.SSLCertificateKeyPath,
		Domains:               nonNilStrings(request.Domains),
		AutoCert:              request.AutoCert,
		ChallengeMethod:       request.ChallengeMethod,
		Profile:               request.Profile,
		KeyType:               request.KeyType,
		IssueNodeID:           request.IssueNodeID,
		SyncNodeIDs:           nonNilUint64s(request.SyncNodeIDs),
		Payload:               certificateWritePayload(request),
	}
	params := map[string]any{
		"node_key": nodeKey,
		"record":   record,
	}
	if value := strings.TrimSpace(request.SSLCertificate); value != "" {
		params["certificate_pem"] = value
	}
	if value := strings.TrimSpace(request.SSLCertificateKey); value != "" {
		params["key_pem"] = value
	}
	if roots := nonEmptyRoots(request.AllowedRoots); len(roots) > 0 {
		params["allowed_roots"] = roots
	}
	return params
}

// certificateWritePayload folds the controller fields without a shard column
// into the record payload. The known keys are always written, including a false
// flag or a zero reference: certs.update applies the payload as a full-field
// update, so an omitted key would keep the previous value instead of clearing
// it. Unrelated keys already stored on the record stay untouched.
func certificateWritePayload(request CertificateWrite) certshard.Payload {
	payload := certshard.Payload{}
	add := func(key string, value any) {
		encoded, err := json.Marshal(value)
		if err != nil {
			// The values are plain integers and booleans, so encoding cannot
			// fail; drop the key instead of writing an invalid payload.
			return
		}
		payload[key] = encoded
	}
	add("dns_credential_id", request.DNSCredentialID)
	add("acme_user_id", request.ACMEUserID)
	add("must_staple", request.MustStaple)
	add("lego_disable_cname_support", request.LegoDisableCNAMESupport)
	add("disable_authoritative_ns_propagation", request.DisableAuthoritativeNSPropagation)
	add("enable_common_name", request.EnableCommonName)
	add("revoke_old", request.RevokeOld)
	if request.SelfSignedConfig != nil {
		// The self-signed parameters are optional: only a self-signed write
		// owns them, so an ordinary write must not clear a stored value.
		add("self_signed_config", request.SelfSignedConfig)
	}
	return payload
}

// decodeCertificateWrite validates and decodes one certs.create or certs.update
// result. The action name keeps a decode failure recognizable to the HTTP
// error mapping.
func decodeCertificateWrite(raw []byte, nodeKey, action string) (Certificate, error) {
	var envelope getEnvelope
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return Certificate{}, fmt.Errorf("decode certificate %s of node %s: %w", action, nodeKey, err)
	}
	if envelope.Certificate == nil {
		return Certificate{}, fmt.Errorf("node %s reported a certificate %s without a record", nodeKey, action)
	}
	certificate, err := mapRecord(*envelope.Certificate, nodeKey)
	if err != nil {
		return Certificate{}, fmt.Errorf("map certificate %s of node %s: %w", action, nodeKey, err)
	}
	return certificate, nil
}
