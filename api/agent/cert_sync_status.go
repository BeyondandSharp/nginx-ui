package agent

import (
	"errors"
	"net/http"

	"github.com/0xJacky/Nginx-UI/internal/agentnode"
	"github.com/0xJacky/Nginx-UI/internal/cert"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/query"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// Certificate synchronization of a standalone agent node is answered locally:
// the controller keeps the certificate authority and only pushes the files to
// the node through the cert_sync primitive. These endpoints therefore live in
// the controller-local route group and never reach a node.

// GetCertSyncStatus reports the synchronization state between the controller
// certificate store, the agent's certificate records and the files on the node.
//
// It answers 200 with one of synced/drift/missing/unmanaged, or 503 with
// state=offline and a message when the node could not be asked at all. The
// response carries both sides and their digests, so the caller can show what
// differs and a retry can be offered.
func GetCertSyncStatus(c *gin.Context) {
	node, certModel, ok := certSyncRequestTargets(c)
	if !ok {
		return
	}

	status, err := cert.CertificateSyncStatus(c.Request.Context(), certModel, node)
	if err != nil {
		if status != nil && status.State == cert.CertSyncStateOffline {
			c.AbortWithStatusJSON(http.StatusServiceUnavailable, status)
			return
		}
		writeCertSyncError(c, err)
		return
	}
	c.JSON(http.StatusOK, status)
}

// PostCertSyncResync pushes the controller copy of a certificate to the node
// again. It is the manual retry behind the synchronization card: a drift, a
// missing file or a push that failed while the node was offline is repaired
// without reissuing the certificate.
func PostCertSyncResync(c *gin.Context) {
	node, certModel, ok := certSyncRequestTargets(c)
	if !ok {
		return
	}
	if !cert.SyncedToNode(certModel, node.ID) {
		c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{
			"message": "the certificate is not managed for this node; select the node it belongs to and retry",
		})
		return
	}

	remoteID, err := cert.PushCertificateToNode(c.Request.Context(), node, certModel)
	if err != nil {
		writeCertSyncError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"message":               "ok",
		"node_id":               node.ID,
		"cert_id":               certModel.ID,
		"remote_certificate_id": remoteID,
	})
}

// writeCertSyncError relays a failed certificate sync request. A node error
// carries the status and message the caller should see; anything else is a
// controller-side failure and is reported without internals.
func writeCertSyncError(c *gin.Context, err error) {
	var requestErr *cert.AgentRequestError
	if errors.As(err, &requestErr) && requestErr.Status != 0 {
		c.AbortWithStatusJSON(requestErr.Status, gin.H{"message": requestErr.Message})
		return
	}
	agentnode.WriteError(c, err)
}

// certSyncRequestTargets loads the node and the certificate named by the
// node_id and cert_id query parameters, answering the request on failure.
func certSyncRequestTargets(c *gin.Context) (*model.Node, *model.Cert, bool) {
	nodeID, err := parseNodeID(c.Query("node_id"))
	if err != nil {
		c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return nil, nil, false
	}
	if nodeID == 0 {
		c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"message": "node_id is required"})
		return nil, nil, false
	}

	certID, err := parseNodeID(c.Query("cert_id"))
	if err != nil {
		c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"message": "cert_id must be a non-negative integer"})
		return nil, nil, false
	}
	if certID == 0 {
		c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"message": "cert_id is required"})
		return nil, nil, false
	}

	node, err := query.Node.FirstByID(nodeID)
	if err != nil {
		abortCertSyncLookupError(c, err, "node")
		return nil, nil, false
	}
	certModel, err := query.Cert.FirstByID(certID)
	if err != nil {
		abortCertSyncLookupError(c, err, "certificate")
		return nil, nil, false
	}
	return node, certModel, true
}

func abortCertSyncLookupError(c *gin.Context, err error, kind string) {
	if errors.Is(err, gorm.ErrRecordNotFound) {
		c.AbortWithStatusJSON(http.StatusNotFound, gin.H{
			"message": kind + " not found",
		})
		return
	}
	c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{
		"message": "failed to load the " + kind,
	})
}
