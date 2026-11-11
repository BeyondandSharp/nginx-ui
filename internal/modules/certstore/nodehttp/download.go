package nodehttp

import (
	"fmt"
	"net/http"

	"github.com/0xJacky/Nginx-UI/internal/audit"
	"github.com/0xJacky/Nginx-UI/internal/modules/certstore"
	"github.com/gin-gonic/gin"
)

// downloadRequest is the body of POST /api/certs/:id/download. Format is one
// of crt, key, pfx and zip; Formats lists the archive entries of a zip and
// defaults to the certificate and key; PFXPassword protects the PKCS#12 file.
type downloadRequest struct {
	Format      string   `json:"format"`
	Formats     []string `json:"formats"`
	PFXPassword string   `json:"pfx_password"`
}

// downloadFormats are the single-file formats the route serves.
var downloadFormats = map[string]bool{"crt": true, "key": true, "pfx": true, "zip": true}

// zipFormats are the archive entries a zip download may request.
var zipFormats = map[string]bool{"crt": true, "key": true, "pfx": true}

// ServeDownload serves POST /api/certs/:id/download from the selected node's
// certificate module.
func ServeDownload(c *gin.Context) {
	defaultDispatcher.ServeDownload(c)
}

// ServeDownload serves one certificate file export. The record is read from the
// node module, its PEM certificate and private key are read from the files the
// record points at, and the crt/key/pfx/zip encodings the controller handler
// produced are rebuilt from them. The response carries private key material, so
// the audit middleware is told to redact it.
func (d *Dispatcher) ServeDownload(c *gin.Context) {
	id := certificateID(c)
	if id == 0 {
		c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{
			"code":    http.StatusBadRequest,
			"message": "certificate id must be a positive integer",
		})
		return
	}
	request, ok := bindDownloadRequest(c)
	if !ok {
		return
	}
	// The optional pfx_password travels in the request body, so the audit
	// middleware must not copy it into audit storage.
	audit.MarkSensitiveRequest(c)

	node, client, err := d.target(c)
	if err != nil {
		writeServerError(c, "resolve the certificate node", err)
		return
	}
	// The record also supplies the attachment base name, so it is read under
	// the same node selection and module policy as GET /api/certs/:id.
	certificate, err := d.client.Get(c.Request.Context(), node, client, id)
	if err != nil {
		writeGetError(c, err)
		return
	}
	certPEM, keyPEM, err := d.client.Export(c.Request.Context(), node, client, id)
	if err != nil {
		writeGetError(c, err)
		return
	}
	// The response carries the private key by design for an authenticated
	// caller; the audit middleware marks it sensitive instead of logging it.
	audit.MarkSensitiveResponse(c)
	writeDownload(c, certificate.Name, request, []byte(certPEM), []byte(keyPEM))
}

// bindDownloadRequest reads and validates the download body. The controller
// binding accepted the same values: format is mandatory and one of the four
// supported formats, and every requested zip entry is crt, key or pfx.
func bindDownloadRequest(c *gin.Context) (downloadRequest, bool) {
	var request downloadRequest
	if err := c.ShouldBindJSON(&request); err != nil {
		c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{
			"code":    http.StatusBadRequest,
			"message": "certificate download request is invalid: " + err.Error(),
		})
		return downloadRequest{}, false
	}
	if !downloadFormats[request.Format] {
		c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{
			"code":    http.StatusBadRequest,
			"message": fmt.Sprintf("unsupported download format %q", request.Format),
		})
		return downloadRequest{}, false
	}
	for _, format := range request.Formats {
		if !zipFormats[format] {
			c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{
				"code":    http.StatusBadRequest,
				"message": fmt.Sprintf("unsupported zip entry format %q", format),
			})
			return downloadRequest{}, false
		}
	}
	return request, true
}

// writeDownload encodes the fetched PEMs in the requested format and writes the
// same headers, file names and content types the controller handler used.
func writeDownload(c *gin.Context, name string, request downloadRequest, certPEM, keyPEM []byte) {
	filename := certstore.DownloadCertFileName(name)

	switch request.Format {
	case "crt":
		c.Header("Content-Type", "application/x-x509-ca-cert")
		c.Header("Content-Disposition", fmt.Sprintf("attachment; filename=\"%s.crt\"", filename))
		c.Data(http.StatusOK, "application/x-x509-ca-cert", certPEM)
	case "key":
		c.Header("Content-Type", "application/x-pem-file")
		c.Header("Content-Disposition", fmt.Sprintf("attachment; filename=\"%s.key\"", filename))
		c.Data(http.StatusOK, "application/x-pem-file", keyPEM)
	case "pfx":
		pfxBytes, err := certstore.EncodePFX(certPEM, keyPEM, request.PFXPassword)
		if err != nil {
			writeServerError(c, "encode the certificate download", err)
			return
		}
		c.Header("Content-Type", "application/x-pkcs12")
		c.Header("Content-Disposition", fmt.Sprintf("attachment; filename=\"%s.pfx\"", filename))
		c.Data(http.StatusOK, "application/x-pkcs12", pfxBytes)
	case "zip":
		zipBytes, err := certstore.BuildCertificateZip(filename, request.Formats, certPEM, keyPEM, request.PFXPassword)
		if err != nil {
			writeServerError(c, "encode the certificate download", err)
			return
		}
		c.Header("Content-Disposition", fmt.Sprintf("attachment; filename=\"%s.zip\"", filename))
		c.Data(http.StatusOK, "application/zip", zipBytes)
	default:
		// bindDownloadRequest already rejected an unknown format.
		writeServerError(c, "encode the certificate download", fmt.Errorf("unsupported download format %q", request.Format))
	}
}
