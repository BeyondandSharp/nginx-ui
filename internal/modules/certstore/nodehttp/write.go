package nodehttp

import (
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"

	"github.com/0xJacky/Nginx-UI/internal/cert"
	"github.com/0xJacky/Nginx-UI/internal/helper"
	"github.com/0xJacky/Nginx-UI/internal/modules/certstore"
	"github.com/0xJacky/Nginx-UI/internal/modules/certstore/nodeapi"
	"github.com/0xJacky/Nginx-UI/internal/notification"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/gin-gonic/gin"
	"github.com/go-acme/lego/v5/certcrypto"
	"github.com/uozi-tech/cosy/logger"
)

// certificateWriteBody is the JSON body of POST /api/certs and
// POST /api/certs/:id. It intentionally excludes the allowed roots and the
// issue node: both are computed here, so a caller cannot widen the directories
// the node writes a PEM pair to or move the record to another owner.
type certificateWriteBody struct {
	Name                  string   `json:"name"`
	Domains               []string `json:"domains"`
	Filename              string   `json:"filename"`
	SSLCertificatePath    string   `json:"ssl_certificate_path"`
	SSLCertificateKeyPath string   `json:"ssl_certificate_key_path"`
	SSLCertificate        string   `json:"ssl_certificate"`
	SSLCertificateKey     string   `json:"ssl_certificate_key"`

	AutoCert        int    `json:"auto_cert"`
	ChallengeMethod string `json:"challenge_method"`
	Profile         string `json:"profile"`
	KeyType         string `json:"key_type"`

	DNSCredentialID uint64   `json:"dns_credential_id"`
	ACMEUserID      uint64   `json:"acme_user_id"`
	SyncNodeIDs     []uint64 `json:"sync_node_ids"`

	MustStaple                        bool `json:"must_staple"`
	LegoDisableCNAMESupport           bool `json:"lego_disable_cname_support"`
	DisableAuthoritativeNSPropagation bool `json:"disable_authoritative_ns_propagation"`
	EnableCommonName                  bool `json:"enable_common_name"`
	RevokeOld                         bool `json:"revoke_old"`
}

// ServeCreate serves POST /api/certs from the selected node's certificate
// module. The record is created on the node; no controller certificate row is
// written. The certificate renewal cron still enumerates controller rows, so a
// record created here is not auto-renewed until the renewal migration lands.
func ServeCreate(c *gin.Context) {
	defaultDispatcher.ServeCreate(c)
}

// ServeUpdate serves POST /api/certs/:id from the selected node's certificate
// module. The id is the transitional legacy id; no controller certificate row
// is read or written. Like ServeCreate, the record stays outside the controller
// renewal enumeration until that migration is done.
func ServeUpdate(c *gin.Context) {
	defaultDispatcher.ServeUpdate(c)
}

// ServeCreate creates one certificate record.
func (d *Dispatcher) ServeCreate(c *gin.Context) {
	request, ok := bindCertificateWrite(c)
	if !ok {
		return
	}
	node, client, err := d.target(c)
	if err != nil {
		writeServerError(c, "resolve the certificate node", err)
		return
	}
	request.IssueNodeID = certificateIssueNodeID(node)
	certificate, err := d.client.Create(c.Request.Context(), node, client, request)
	if err != nil {
		writeWriteError(c, err)
		return
	}
	d.respondCertificateWrite(c, certificate, node != nil)
}

// ServeUpdate replaces one certificate record selected by its transitional
// legacy id.
func (d *Dispatcher) ServeUpdate(c *gin.Context) {
	id := certificateID(c)
	if id == 0 {
		writeBadRequest(c, "certificate id must be a positive integer")
		return
	}
	request, ok := bindCertificateWrite(c)
	if !ok {
		return
	}
	node, client, err := d.target(c)
	if err != nil {
		writeServerError(c, "resolve the certificate node", err)
		return
	}
	request.IssueNodeID = certificateIssueNodeID(node)
	certificate, err := d.client.Update(c.Request.Context(), node, client, id, request)
	if err != nil {
		writeWriteError(c, err)
		return
	}
	d.respondCertificateWrite(c, certificate, node != nil)
}

// bindCertificateWrite reads and validates the controller write body. The old
// handlers required both ssl paths, accepted only http01/dns01 as challenge
// method, normalized the key type and validated a supplied certificate and
// private key; those rules are kept here so invalid input answers 400 before
// the node action runs.
func bindCertificateWrite(c *gin.Context) (nodeapi.CertificateWrite, bool) {
	var body certificateWriteBody
	if err := c.ShouldBindJSON(&body); err != nil {
		writeBadRequest(c, "certificate request is invalid: "+err.Error())
		return nodeapi.CertificateWrite{}, false
	}
	request := nodeapi.CertificateWrite{
		Name:                              strings.TrimSpace(body.Name),
		Domains:                           body.Domains,
		Filename:                          strings.TrimSpace(body.Filename),
		SSLCertificatePath:                strings.TrimSpace(body.SSLCertificatePath),
		SSLCertificateKeyPath:             strings.TrimSpace(body.SSLCertificateKeyPath),
		SSLCertificate:                    body.SSLCertificate,
		SSLCertificateKey:                 body.SSLCertificateKey,
		AutoCert:                          body.AutoCert,
		ChallengeMethod:                   strings.TrimSpace(body.ChallengeMethod),
		Profile:                           strings.TrimSpace(body.Profile),
		KeyType:                           strings.TrimSpace(body.KeyType),
		DNSCredentialID:                   body.DNSCredentialID,
		ACMEUserID:                        body.ACMEUserID,
		SyncNodeIDs:                       body.SyncNodeIDs,
		MustStaple:                        body.MustStaple,
		LegoDisableCNAMESupport:           body.LegoDisableCNAMESupport,
		DisableAuthoritativeNSPropagation: body.DisableAuthoritativeNSPropagation,
		EnableCommonName:                  body.EnableCommonName,
		RevokeOld:                         body.RevokeOld,
		AllowedRoots:                      certificateAllowedRoots(),
	}
	if !validateCertificateWrite(c, &request) {
		return nodeapi.CertificateWrite{}, false
	}
	return request, true
}

// validateCertificateWrite applies the controller-side validation of the write
// payload. Paths must be absolute and distinct, the challenge method is limited
// to the two ACME methods, the key type is checked before normalization, and a
// supplied PEM pair must be complete and valid. The node still enforces the
// allowed roots and the certificate/key match before it writes a byte.
func validateCertificateWrite(c *gin.Context, request *nodeapi.CertificateWrite) bool {
	switch {
	case request.SSLCertificatePath == "":
		writeBadRequest(c, "ssl_certificate_path is required")
		return false
	case !filepath.IsAbs(request.SSLCertificatePath):
		writeBadRequest(c, "ssl_certificate_path must be an absolute path")
		return false
	case request.SSLCertificateKeyPath == "":
		writeBadRequest(c, "ssl_certificate_key_path is required")
		return false
	case !filepath.IsAbs(request.SSLCertificateKeyPath):
		writeBadRequest(c, "ssl_certificate_key_path must be an absolute path")
		return false
	case request.SSLCertificatePath == request.SSLCertificateKeyPath:
		writeBadRequest(c, "ssl_certificate_path and ssl_certificate_key_path must differ")
		return false
	}
	switch request.ChallengeMethod {
	case "", model.CertChallengeMethodHTTP01, model.CertChallengeMethodDNS01:
	default:
		writeBadRequest(c, fmt.Sprintf("challenge_method %q must be http01 or dns01", request.ChallengeMethod))
		return false
	}
	if request.KeyType != "" && !helper.IsValidKeyType(certcrypto.KeyType(request.KeyType)) {
		writeBadRequest(c, fmt.Sprintf("key_type %q is not supported", request.KeyType))
		return false
	}
	request.KeyType = normalizeCertificateKeyType(request.KeyType, request.SSLCertificate)
	certificatePEM := strings.TrimSpace(request.SSLCertificate)
	keyPEM := strings.TrimSpace(request.SSLCertificateKey)
	switch {
	case certificatePEM == "" && keyPEM == "":
		return true
	case certificatePEM == "" || keyPEM == "":
		writeBadRequest(c, "ssl_certificate and ssl_certificate_key must be supplied together")
		return false
	case !cert.IsCertificate(certificatePEM):
		writeBadRequest(c, "ssl_certificate is not a PEM certificate")
		return false
	case !cert.IsPrivateKey(keyPEM):
		writeBadRequest(c, "ssl_certificate_key is not a PEM private key")
		return false
	}
	return true
}

// normalizeCertificateKeyType applies the old controller normalization: an
// explicit key type wins, otherwise a supplied certificate decides, and an
// empty payload keeps the empty value so the add/modify route does not invent a
// key type the caller did not choose.
func normalizeCertificateKeyType(keyType, sslCertificate string) string {
	if keyType != "" {
		return string(helper.GetKeyType(certcrypto.KeyType(keyType)))
	}
	if certificatePEM := strings.TrimSpace(sslCertificate); certificatePEM != "" {
		if detected, err := cert.GetKeyType(certificatePEM); err == nil && detected != "" {
			return string(helper.GetKeyType(certcrypto.KeyType(detected)))
		}
	}
	return ""
}

// certificateIssueNodeID returns the node that owns the new record: the
// selected runtime node, or zero for the local full core.
func certificateIssueNodeID(node *model.Node) uint64 {
	if node == nil {
		return 0
	}
	return node.ID
}

// respondCertificateWrite writes the created or updated record. The local full
// core reads the certificate files through the shared transformer and answers
// the same APICertificate the old handler returned from its GetCert follow-up.
// A runtime node cannot read the controller filesystem, so it answers the
// record fields only and never returns certificate or private key bytes.
//
// For the local core the handler also attempts the transitional replica sync
// the old handler performed: the written record carries sync_node_ids, and the
// certificate files are pushed to those nodes. The sync is best-effort, so a
// failure is logged and notified but never fails the write. A runtime node does
// not sync here; its record is local to that node, and cross-node replication
// stays transitional until the root ownership migration.
func (d *Dispatcher) respondCertificateWrite(c *gin.Context, certificate nodeapi.Certificate, runtime bool) {
	certModel := nodeCertificate(&certificate)
	if runtime {
		c.JSON(http.StatusOK, certstore.APICertificate{Cert: certModel})
		return
	}
	if err := d.syncReplicas(certModel); err != nil {
		logger.Errorf("sync certificate %d to replica nodes failed: %v", certModel.ID, err)
		notification.Error("Sync Certificate Error", err.Error(), nil)
	}
	response := certstore.Transformer(certModel)
	redactReadOnlyServiceTokenKey(c, response)
	c.JSON(http.StatusOK, response)
}

// writeWriteError maps one add or modify failure. The mapping matches the read
// handlers: a missing record is 404, an unusable id is 400, a malformed node
// answer is 500 and every module or action failure is 409.
func writeWriteError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, nodeapi.ErrNotFound):
		c.AbortWithStatusJSON(http.StatusNotFound, gin.H{
			"code":    http.StatusNotFound,
			"message": "certificate not found on the selected node",
		})
	case errors.Is(err, nodeapi.ErrInvalidLegacyID):
		writeBadRequest(c, "certificate id is not a usable integer id")
	case isDecodeFailure(err):
		writeServerError(c, "decode the certificate node answer", err)
	default:
		writeModuleUnavailable(c, err)
	}
}

// writeBadRequest answers a request that fails controller-side validation
// before any node action runs.
func writeBadRequest(c *gin.Context, message string) {
	c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{
		"code":    http.StatusBadRequest,
		"message": message,
	})
}
