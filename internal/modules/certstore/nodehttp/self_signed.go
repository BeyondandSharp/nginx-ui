package nodehttp

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"path/filepath"
	"strings"

	"github.com/0xJacky/Nginx-UI/internal/cert"
	"github.com/0xJacky/Nginx-UI/internal/helper"
	"github.com/0xJacky/Nginx-UI/internal/modules/certstore"
	"github.com/0xJacky/Nginx-UI/internal/modules/certstore/nodeapi"
	"github.com/0xJacky/Nginx-UI/internal/nginx"
	"github.com/0xJacky/Nginx-UI/internal/nodescope"
	"github.com/0xJacky/Nginx-UI/internal/notification"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/gin-gonic/gin"
	"github.com/go-acme/lego/v5/certcrypto"
	"github.com/spf13/cast"
	"github.com/uozi-tech/cosy/logger"
	"golang.org/x/net/idna"
)

const (
	// defaultSelfSignedSlug is the fallback certificate-directory slug.
	defaultSelfSignedSlug = "self_signed"
	// maxSelfSignedSlugLength leaves room for the "_<legacy id>" suffix within
	// the 255 byte file name limit.
	maxSelfSignedSlugLength = 200
	// selfSignedCertificateFile is the leaf file name inside the generated
	// certificate directory.
	selfSignedCertificateFile = "fullchain.cer"
	// selfSignedPrivateKeyFile is the private key file name inside the
	// generated certificate directory.
	selfSignedPrivateKeyFile = "private.key"
)

// selfSignedBody is the JSON body of POST /api/self_signed_cert and
// POST /api/self_signed_cert/:id. It mirrors the old controller request; the
// node module owns the record, so the body carries no paths.
type selfSignedBody struct {
	Name         string   `json:"name"`
	Domains      []string `json:"domains"`
	IPAddresses  []string `json:"ip_addresses"`
	KeyType      string   `json:"key_type"`
	ValidityDays int      `json:"validity_days"`
	SyncNodeIDs  []uint64 `json:"sync_node_ids"`
}

// ServeSelfSignedCreate serves POST /api/self_signed_cert from the local
// certificate node module. The generated record lives on the node; no
// controller certificate row is written.
func ServeSelfSignedCreate(c *gin.Context) {
	defaultDispatcher.ServeSelfSignedCreate(c)
}

// ServeSelfSignedModify serves POST /api/self_signed_cert/:id from the local
// certificate node module. The id is the transitional legacy id; no controller
// certificate row is read or written.
func ServeSelfSignedModify(c *gin.Context) {
	defaultDispatcher.ServeSelfSignedModify(c)
}

// ServeSelfSignedCreate generates one self-signed certificate and records it on
// the local node module.
//
// The node allocates the transitional legacy id, so the final
// "<nginx ssl>/<slug>_<legacy id>" directory cannot be known before the record
// exists. The handler therefore creates a metadata-only record with provisional
// paths, then updates it with the final paths and the generated PEM pair. A
// failure at any step deletes the created record and removes the partial
// directory, so a failed generation leaves neither an orphan record nor orphan
// files.
func (d *Dispatcher) ServeSelfSignedCreate(c *gin.Context) {
	body, ok := bindSelfSignedBody(c)
	if !ok {
		return
	}
	if nodeID, runtime := nodescope.RuntimeNodeID(c); runtime {
		writeBadRequest(c, fmt.Sprintf(
			"self-signed certificate generation is only available on the local node; runtime node %d cannot write the controller certificate files",
			nodeID,
		))
		return
	}
	opts, failure := buildSelfSignedOptions(body)
	if failure != "" {
		writeBadRequest(c, failure)
		return
	}
	certPEM, keyPEM, err := cert.GenerateSelfSigned(opts)
	if err != nil {
		writeSelfSignedError(c, "generate the self-signed certificate", err)
		return
	}
	slug := selfSignedSlug(body.Name)
	if slug == defaultSelfSignedSlug {
		slug = selfSignedSlug(opts.CommonName)
	}
	sslDir := nginx.GetConfPath("ssl")
	provisionalDir := filepath.Join(sslDir, slug)
	ctx := c.Request.Context()
	created, err := d.client.Create(ctx, nil, nil, selfSignedWrite(body, opts,
		filepath.Join(provisionalDir, selfSignedCertificateFile),
		filepath.Join(provisionalDir, selfSignedPrivateKeyFile), "", ""))
	if err != nil {
		writeWriteError(c, err)
		return
	}
	if created.LegacyID == 0 {
		writeServerError(c, "create the self-signed certificate record",
			errors.New("the node created a certificate without a legacy id"))
		return
	}
	dir := filepath.Join(sslDir, slug+"_"+cast.ToString(created.LegacyID))
	updated, err := d.client.Update(ctx, nil, nil, created.LegacyID, selfSignedWrite(body, opts,
		filepath.Join(dir, selfSignedCertificateFile),
		filepath.Join(dir, selfSignedPrivateKeyFile), string(certPEM), string(keyPEM)))
	if err != nil {
		d.rollbackSelfSignedCreate(ctx, created.LegacyID, dir, err)
		writeWriteError(c, err)
		return
	}
	nginx.Reload()
	d.respondSelfSigned(c, updated)
}

// ServeSelfSignedModify re-issues one self-signed certificate stored on the
// local node module. The existing paths and private key are reused so sites
// referencing them keep working; only the name, domains, self-signed parameters,
// sync nodes and PEM pair are replaced. The stored uid and legacy id survive the
// update.
func (d *Dispatcher) ServeSelfSignedModify(c *gin.Context) {
	id := certificateID(c)
	if id == 0 {
		writeBadRequest(c, "certificate id must be a positive integer")
		return
	}
	body, ok := bindSelfSignedBody(c)
	if !ok {
		return
	}
	if nodeID, runtime := nodescope.RuntimeNodeID(c); runtime {
		writeBadRequest(c, fmt.Sprintf(
			"self-signed certificate modification is only available on the local node; runtime node %d cannot write the controller certificate files",
			nodeID,
		))
		return
	}
	opts, failure := buildSelfSignedOptions(body)
	if failure != "" {
		writeBadRequest(c, failure)
		return
	}
	ctx := c.Request.Context()
	existing, err := d.client.Get(ctx, nil, nil, id)
	if err != nil {
		writeWriteError(c, err)
		return
	}
	if existing.AutoCert != model.AutoCertSelfSigned {
		writeBadRequest(c, cert.ErrCertIsNotSelfSigned.Error())
		return
	}
	if strings.TrimSpace(existing.SSLCertificatePath) == "" ||
		strings.TrimSpace(existing.SSLCertificateKeyPath) == "" {
		writeBadRequest(c, cert.ErrCertPathIsEmpty.Error())
		return
	}
	// Reuse the existing file paths and private key: the stored key type must
	// keep describing the reused key.
	existingModel := nodeCertificate(&existing)
	opts.KeyType = existingModel.GetKeyType()
	certPEM, keyPEM, err := cert.RegenerateSelfSignedWithOptions(existingModel, opts)
	if err != nil {
		writeSelfSignedError(c, "regenerate the self-signed certificate", err)
		return
	}
	request := selfSignedWrite(body, opts,
		existing.SSLCertificatePath, existing.SSLCertificateKeyPath,
		string(certPEM), string(keyPEM))
	request = mergeSelfSignedWrite(request, existing)
	updated, err := d.client.Update(ctx, nil, nil, id, request)
	if err != nil {
		writeWriteError(c, err)
		return
	}
	nginx.Reload()
	d.respondSelfSigned(c, updated)
}

// bindSelfSignedBody reads and trims the self-signed request body.
func bindSelfSignedBody(c *gin.Context) (selfSignedBody, bool) {
	var body selfSignedBody
	if err := c.ShouldBindJSON(&body); err != nil {
		writeBadRequest(c, "self-signed certificate request is invalid: "+err.Error())
		return selfSignedBody{}, false
	}
	body.Name = strings.TrimSpace(body.Name)
	return body, true
}

// buildSelfSignedOptions validates and normalizes the request exactly like the
// old controller handler: a name and at least one domain or IP SAN are
// required, IP entries must parse, the key type is checked before
// normalization, and the validity period is capped at the model bound. An empty
// validity period selects the default. The second result is the human-readable
// validation failure that answers 400.
func buildSelfSignedOptions(body selfSignedBody) (cert.SelfSignedOptions, string) {
	switch {
	case body.Name == "":
		return cert.SelfSignedOptions{}, "name is required"
	case body.KeyType != "" && !helper.IsValidKeyType(certcrypto.KeyType(body.KeyType)):
		return cert.SelfSignedOptions{}, fmt.Sprintf("key_type %q is not supported", body.KeyType)
	case body.ValidityDays < 0 || body.ValidityDays > cert.SelfSignedMaxValidityDays:
		return cert.SelfSignedOptions{}, fmt.Sprintf("validity_days must be between 1 and %d", cert.SelfSignedMaxValidityDays)
	}
	domains := normalizeSelfSignedStrings(body.Domains)
	ipAddresses := normalizeSelfSignedStrings(body.IPAddresses)
	for _, address := range ipAddresses {
		if net.ParseIP(address) == nil {
			return cert.SelfSignedOptions{}, fmt.Sprintf("ip_addresses contains an invalid IP address: %s", address)
		}
	}
	if len(domains) == 0 && len(ipAddresses) == 0 {
		return cert.SelfSignedOptions{}, cert.ErrSelfSignedNoSAN.Error()
	}
	var commonName string
	switch {
	case len(domains) > 0:
		commonName = domains[0]
	case len(ipAddresses) > 0:
		commonName = ipAddresses[0]
	}
	validityDays := body.ValidityDays
	if validityDays <= 0 {
		validityDays = cert.SelfSignedDefaultValidityDays
	}
	return cert.SelfSignedOptions{
		CommonName:   commonName,
		DNSNames:     domains,
		IPAddresses:  ipAddresses,
		KeyType:      helper.GetKeyType(certcrypto.KeyType(body.KeyType)),
		ValidityDays: validityDays,
	}, ""
}

// selfSignedWrite builds the node write payload of one self-signed record. The
// same request shape serves the metadata-only create (empty PEM pair) and the
// final update (final paths plus PEM pair).
func selfSignedWrite(body selfSignedBody, opts cert.SelfSignedOptions, certPath, keyPath, certPEM, keyPEM string) nodeapi.CertificateWrite {
	return nodeapi.CertificateWrite{
		Name:                  body.Name,
		Domains:               opts.DNSNames,
		SSLCertificatePath:    certPath,
		SSLCertificateKeyPath: keyPath,
		SSLCertificate:        certPEM,
		SSLCertificateKey:     keyPEM,
		AutoCert:              model.AutoCertSelfSigned,
		KeyType:               string(opts.KeyType),
		SyncNodeIDs:           body.SyncNodeIDs,
		SelfSignedConfig:      selfSignedConfig(opts),
		AllowedRoots:          certificateAllowedRoots(),
	}
}

// selfSignedConfig renders the generation parameters stored on the record so a
// later renewal can regenerate the certificate with the same IP SANs and
// validity period.
func selfSignedConfig(opts cert.SelfSignedOptions) *nodeapi.SelfSignedConfig {
	return &nodeapi.SelfSignedConfig{
		IPAddresses:  opts.IPAddresses,
		ValidityDays: opts.ValidityDays,
	}
}

// mergeSelfSignedWrite keeps the record fields a self-signed modification does
// not own. The node update is a full-field update and writes the boolean flags
// and controller references explicitly, so the current values must be carried
// over instead of being cleared.
func mergeSelfSignedWrite(request nodeapi.CertificateWrite, existing nodeapi.Certificate) nodeapi.CertificateWrite {
	request.Filename = existing.Filename
	request.ChallengeMethod = existing.ChallengeMethod
	request.Profile = existing.Profile
	request.DNSCredentialID = existing.DNSCredentialID
	request.ACMEUserID = existing.ACMEUserID
	request.IssueNodeID = existing.IssueNodeID
	request.MustStaple = existing.MustStaple
	request.LegoDisableCNAMESupport = existing.LegoDisableCNAMESupport
	request.DisableAuthoritativeNSPropagation = existing.DisableAuthoritativeNSPropagation
	request.EnableCommonName = existing.EnableCommonName
	request.RevokeOld = existing.RevokeOld
	return request
}

// rollbackSelfSignedCreate deletes the record created for a failed generation
// and removes the partial certificate directory. Both cleanups are best-effort:
// the original failure is what the handler reports.
func (d *Dispatcher) rollbackSelfSignedCreate(ctx context.Context, legacyID uint64, dir string, cause error) {
	if _, err := d.client.Delete(ctx, nil, nil, legacyID, certificateAllowedRoots()); err != nil {
		logger.Errorf("self-signed certificate record %d rollback failed after %v: %v", legacyID, cause, err)
	}
	if err := nginx.RemoveAll(dir); err != nil {
		logger.Errorf("self-signed certificate directory %s cleanup failed after %v: %v", dir, cause, err)
	}
}

// respondSelfSigned writes one generated or modified record through the local
// transformer, so the response keeps the file-backed ssl_certificate,
// ssl_certificate_key, certificate_info, deployment_status and self_signed_config
// fields of the old handler. The transitional replica sync runs best-effort,
// exactly like the old handlers: a failure is logged and notified but never
// fails the write.
func (d *Dispatcher) respondSelfSigned(c *gin.Context, certificate nodeapi.Certificate) {
	certModel := nodeCertificate(&certificate)
	if err := d.syncReplicas(certModel); err != nil {
		logger.Errorf("sync certificate %d to replica nodes failed: %v", certModel.ID, err)
		notification.Error("Sync Certificate Error", err.Error(), nil)
	}
	response := certstore.Transformer(certModel)
	redactReadOnlyServiceTokenKey(c, response)
	c.JSON(http.StatusOK, response)
}

// writeSelfSignedError maps one generation failure. Missing SAN and invalid IP
// errors are caller input and answer 400; key generation and certificate
// creation failures are server-side and answer 500.
func writeSelfSignedError(c *gin.Context, action string, err error) {
	if errors.Is(err, cert.ErrSelfSignedNoSAN) {
		writeBadRequest(c, err.Error())
		return
	}
	writeServerError(c, action, err)
}

// normalizeSelfSignedStrings trims entries and drops empty strings.
func normalizeSelfSignedStrings(in []string) []string {
	out := make([]string, 0, len(in))
	for _, value := range in {
		if value = strings.TrimSpace(value); value != "" {
			out = append(out, value)
		}
	}
	return out
}

// selfSignedSlug builds a filesystem-safe directory slug from a name. It
// mirrors the controller helper so a certificate generated here lands in the
// same directory shape the old handler used.
func selfSignedSlug(name string) string {
	name = strings.TrimSpace(name)
	if asciiName, err := idna.Lookup.ToASCII(name); err == nil {
		name = asciiName
	}
	var builder strings.Builder
	for _, r := range strings.ToLower(name) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-', r == '.':
			builder.WriteRune(r)
		case r == ' ' || r == '_':
			builder.WriteRune('_')
		}
	}
	slug := builder.String()
	// The directory name also carries "_<legacy id>", and a longer name would
	// exceed the file name limit and send the files to the nginx configuration
	// root.
	if len(slug) > maxSelfSignedSlugLength {
		slug = slug[:maxSelfSignedSlugLength]
	}
	slug = strings.Trim(slug, "._-")
	if slug == "" {
		slug = defaultSelfSignedSlug
	}
	return slug
}
