package nodehttp

import (
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"

	"github.com/0xJacky/Nginx-UI/internal/cert"
	"github.com/0xJacky/Nginx-UI/internal/modules/certstore"
	"github.com/0xJacky/Nginx-UI/internal/modules/certstore/nodeapi"
	"github.com/0xJacky/Nginx-UI/internal/nginx"
	"github.com/0xJacky/Nginx-UI/internal/nodescope"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/gin-gonic/gin"
	"github.com/go-acme/lego/v5/certcrypto"
)

// certificateImportBody is the JSON body of POST /api/cert_import. The import
// records a PEM pair that already lives on the controller filesystem, so the
// body names the pair instead of carrying certificate material.
type certificateImportBody struct {
	Name                  string `json:"name"`
	SSLCertificatePath    string `json:"ssl_certificate_path"`
	SSLCertificateKeyPath string `json:"ssl_certificate_key_path"`
	KeyType               string `json:"key_type"`
}

// ServeImport serves POST /api/cert_import from the local certificate node
// module. Import is a local-node operation: the controller resolves and
// validates the existing PEM pair on its own filesystem, reads it and lets the
// local node module (node key 0) record it. A runtime node selection is refused
// because that node cannot read the controller files.
func ServeImport(c *gin.Context) {
	defaultDispatcher.ServeImport(c)
}

// ServeImport imports one existing certificate pair into the local node
// module. The record already configured for the resolved ssl_certificate_path
// is updated, so a repeated import does not duplicate it; otherwise a new node
// record is created. The node validates the pair, writes it and records the
// fingerprint and file metadata; the controller never writes a certificate row.
func (d *Dispatcher) ServeImport(c *gin.Context) {
	var body certificateImportBody
	if err := c.ShouldBindJSON(&body); err != nil {
		writeBadRequest(c, "certificate import request is invalid: "+err.Error())
		return
	}
	if nodeID, runtime := nodescope.RuntimeNodeID(c); runtime {
		writeBadRequest(c, fmt.Sprintf(
			"certificate import is only available on the local node; runtime node %d cannot read the controller certificate files",
			nodeID,
		))
		return
	}
	pair, certificatePEM, keyPEM, ok := resolveImportPair(c, body)
	if !ok {
		return
	}
	request := certificateImportWrite(body, pair, certificatePEM, keyPEM)
	ctx := c.Request.Context()
	existing, err := d.client.GetByPath(ctx, nil, nil, request.SSLCertificatePath)
	if err != nil && !errors.Is(err, nodeapi.ErrNotFound) {
		writeWriteError(c, err)
		return
	}
	var certificate nodeapi.Certificate
	if err == nil {
		if existing.LegacyID == 0 {
			// The HTTP write surface addresses a node record by its
			// transitional legacy id, so a record without one cannot be
			// updated here. Creating a second record for the same pair would
			// duplicate it, so report the unusable record instead.
			writeServerError(c, "update the imported certificate record",
				fmt.Errorf("node record %s has no transitional legacy id", existing.UID))
			return
		}
		request = mergeImportCertificateWrite(request, existing)
		certificate, err = d.client.Update(ctx, nil, nil, existing.LegacyID, request)
	} else {
		certificate, err = d.client.Create(ctx, nil, nil, request)
	}
	if err != nil {
		writeWriteError(c, err)
		return
	}
	respondCertificateImport(c, certificate, pair)
}

// resolveImportPair resolves and validates the existing pair on the controller
// with the certificate import helper and reads the PEM files back. Every
// controller-side validation failure answers 400: an empty, malformed,
// missing or outside-root path never reaches the node module. The returned
// PEMs are the exact file contents, so the node can validate and record them.
func resolveImportPair(c *gin.Context, body certificateImportBody) (*cert.DiscoveredCertificatePair, string, string, bool) {
	options := cert.ImportCertificateOptions{
		Name:     strings.TrimSpace(body.Name),
		CertPath: strings.TrimSpace(body.SSLCertificatePath),
		KeyPath:  strings.TrimSpace(body.SSLCertificateKeyPath),
		KeyType:  certcrypto.KeyType(strings.TrimSpace(body.KeyType)),
	}
	pair, err := cert.ResolveExistingCertificate(options)
	if err != nil {
		if errors.Is(err, cert.ErrCertPathIsNotUnderTheNginxConfDir) {
			writeBadRequest(c, fmt.Sprintf(
				"certificate import paths must stay under the nginx configuration directory %s",
				nginx.GetConfPath(),
			))
			return nil, "", "", false
		}
		writeBadRequest(c, "certificate import is invalid: "+err.Error())
		return nil, "", "", false
	}
	certificatePEM, err := nginx.ReadFile(pair.SSLCertificatePath)
	if err != nil {
		writeBadRequest(c, fmt.Sprintf("read certificate %s: %v", pair.SSLCertificatePath, err))
		return nil, "", "", false
	}
	keyPEM, err := nginx.ReadFile(pair.SSLCertificateKeyPath)
	if err != nil {
		writeBadRequest(c, fmt.Sprintf("read private key %s: %v", pair.SSLCertificateKeyPath, err))
		return nil, "", "", false
	}
	return pair, string(certificatePEM), string(keyPEM), true
}

// certificateImportWrite builds the node write payload of one import. The name
// falls back to the directory of the resolved pair, mirroring the old import
// handler; the domains come from the pair certificate info and the record is
// always an imported (auto-cert disabled) record.
func certificateImportWrite(body certificateImportBody, pair *cert.DiscoveredCertificatePair, certificatePEM, keyPEM string) nodeapi.CertificateWrite {
	name := strings.TrimSpace(body.Name)
	if name == "" {
		name = filepath.Base(filepath.Dir(pair.SSLCertificatePath))
	}
	return nodeapi.CertificateWrite{
		Name:                  name,
		Domains:               importCertificateDomains(pair.CertificateInfo),
		SSLCertificatePath:    pair.SSLCertificatePath,
		SSLCertificateKeyPath: pair.SSLCertificateKeyPath,
		SSLCertificate:        certificatePEM,
		SSLCertificateKey:     keyPEM,
		AutoCert:              model.AutoCertDisabled,
		KeyType:               string(pair.KeyType),
		AllowedRoots:          certificateAllowedRoots(),
	}
}

// mergeImportCertificateWrite keeps the node-owned record fields that an
// import does not own. The node update is a full-field update, so an import of
// an existing record must carry the current filename, ACME configuration,
// flags and deployment targets instead of clearing them.
func mergeImportCertificateWrite(request nodeapi.CertificateWrite, existing nodeapi.Certificate) nodeapi.CertificateWrite {
	request.Filename = existing.Filename
	request.ChallengeMethod = existing.ChallengeMethod
	request.Profile = existing.Profile
	request.DNSCredentialID = existing.DNSCredentialID
	request.ACMEUserID = existing.ACMEUserID
	request.SyncNodeIDs = existing.SyncNodeIDs
	request.IssueNodeID = existing.IssueNodeID
	request.MustStaple = existing.MustStaple
	request.LegoDisableCNAMESupport = existing.LegoDisableCNAMESupport
	request.DisableAuthoritativeNSPropagation = existing.DisableAuthoritativeNSPropagation
	request.EnableCommonName = existing.EnableCommonName
	request.RevokeOld = existing.RevokeOld
	return request
}

// importCertificateDomains renders the imported domains from the resolved
// certificate info, matching the old import handler.
func importCertificateDomains(info *cert.Info) []string {
	if info == nil || info.SubjectName == "" {
		return []string{}
	}
	return []string{info.SubjectName}
}

// respondCertificateImport writes the imported record through the local
// transformer, so the response keeps the file-backed ssl_certificate,
// ssl_certificate_key, certificate_info, deployment_status and used_by shape
// of the old handler. It never writes a controller certificate row.
func respondCertificateImport(c *gin.Context, certificate nodeapi.Certificate, pair *cert.DiscoveredCertificatePair) {
	response := certstore.Transformer(nodeCertificate(&certificate))
	if pair != nil && pair.CertificateInfo != nil {
		// The resolved pair is the imported certificate; prefer its info so
		// the response does not depend on a second read of the file.
		response.CertificateInfo = pair.CertificateInfo
	}
	redactReadOnlyServiceTokenKey(c, response)
	c.JSON(http.StatusOK, response)
}
