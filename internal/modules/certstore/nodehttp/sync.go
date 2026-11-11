package nodehttp

import (
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/0xJacky/Nginx-UI/internal/cert"
	"github.com/0xJacky/Nginx-UI/internal/config"
	"github.com/0xJacky/Nginx-UI/internal/helper"
	"github.com/0xJacky/Nginx-UI/internal/modules/certstore/nodeapi"
	"github.com/0xJacky/Nginx-UI/internal/nodescope"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/gin-gonic/gin"
	"github.com/go-acme/lego/v5/certcrypto"
	"github.com/uozi-tech/cosy/logger"
)

// ServeSync serves PUT /api/cert_sync from the local certificate node module.
// The route replicates one certificate pair: the controller validates the pair,
// writes it through the node module and lets the node record the fingerprint and
// file metadata. No controller certificate row is written and no certificate
// material is returned.
func ServeSync(c *gin.Context) {
	defaultDispatcher.ServeSync(c)
}

// ServeSync stores one supplied certificate pair on the local certificate node
// module.
//
// The flow keeps the ordering of the old controller handler: validate the pair,
// resolve the node record, take the metadata-only shortcut when the files
// already match, then serialize the replacement with the configuration apply
// lock, snapshot both files, write through the node module, run the nginx
// configuration test and reload. A failed write restores the snapshots; a
// healthy configuration that fails the test or the reload is rolled back and
// reloaded, while an already unhealthy configuration stages the pair and
// reports reload_pending instead of rolling back a valid pair.
func (d *Dispatcher) ServeSync(c *gin.Context) {
	var payload cert.SyncCertificatePayload
	if err := c.ShouldBindJSON(&payload); err != nil {
		writeBadRequest(c, "certificate sync request is invalid: "+err.Error())
		return
	}
	if nodeID, runtime := nodescope.RuntimeNodeID(c); runtime {
		writeBadRequest(c, fmt.Sprintf(
			"certificate sync is only available on the local node; runtime node %d cannot write the controller certificate files",
			nodeID,
		))
		return
	}

	content := &cert.Content{
		SSLCertificatePath:    payload.SSLCertificatePath,
		SSLCertificateKeyPath: payload.SSLCertificateKeyPath,
		SSLCertificate:        payload.SSLCertificate,
		SSLCertificateKey:     payload.SSLCertificateKey,
	}
	// A sync requires a complete, matching pair; an ordinary edit may omit one
	// unchanged half, but a replication request may not.
	if err := content.ValidateSync(); err != nil {
		writeBadRequest(c, "certificate sync is invalid: "+err.Error())
		return
	}
	normalizedKeyType := helper.GetKeyType(payload.KeyType)

	ctx := c.Request.Context()
	existing, lookupErr := d.client.GetByPath(ctx, nil, nil, payload.SSLCertificatePath)
	if lookupErr != nil && !errors.Is(lookupErr, nodeapi.ErrNotFound) {
		writeWriteError(c, lookupErr)
		return
	}
	hasRecord := lookupErr == nil
	request := certificateSyncWrite(payload, normalizedKeyType)
	if hasRecord {
		request = mergeSyncCertificateWrite(request, existing)
	}

	// Every save of a site replicates its certificates. An unchanged pair keeps
	// the existing no-write/no-reload behavior: only the node record metadata is
	// ensured and the request succeeds without touching nginx.
	if content.MatchesFiles() {
		if hasRecord && syncRecordMatches(existing, payload, normalizedKeyType) {
			c.JSON(http.StatusOK, gin.H{"message": "ok"})
			return
		}
		metadata := certificateSyncMetadataWrite(request)
		var err error
		if hasRecord {
			if existing.LegacyID == 0 {
				writeServerError(c, "update the certificate record",
					fmt.Errorf("node record %s has no transitional legacy id", existing.UID))
				return
			}
			_, err = d.client.Update(ctx, nil, nil, existing.LegacyID, metadata)
		} else {
			_, err = d.client.Create(ctx, nil, nil, metadata)
		}
		if err != nil {
			writeWriteError(c, err)
			return
		}
		c.JSON(http.StatusOK, gin.H{"message": "ok"})
		return
	}

	if hasRecord && existing.LegacyID == 0 {
		// The HTTP write surface addresses a node record by its transitional
		// legacy id, so a record without one cannot be updated here. Creating a
		// second record for the same path would duplicate it.
		writeServerError(c, "update the certificate record",
			fmt.Errorf("node record %s has no transitional legacy id", existing.UID))
		return
	}

	// Serialize target validation and replacement with ordinary config saves.
	release := config.LockApply()
	defer release()

	snapshots := make(map[string]config.FileSnapshot, 2)
	for _, path := range []string{payload.SSLCertificatePath, payload.SSLCertificateKeyPath} {
		snapshot, captureErr := config.CaptureFile(path)
		if captureErr != nil {
			writeServerError(c, "capture the certificate snapshots", captureErr)
			return
		}
		snapshots[path] = snapshot
	}
	rollback := func() error {
		var failures []error
		for path, snapshot := range snapshots {
			if restoreErr := snapshot.Restore(path); restoreErr != nil {
				failures = append(failures, restoreErr)
			}
		}
		return errors.Join(failures...)
	}
	restoreAndReload := func() error {
		if restoreErr := rollback(); restoreErr != nil {
			return restoreErr
		}
		if testErr := d.testConfig(); testErr != nil {
			return testErr
		}
		return d.reload()
	}

	// Certificates are also staged ahead of site/config deployments. An already
	// broken configuration may reference several missing pairs; rolling back
	// each valid pair would prevent that node from ever recovering. Previously
	// healthy configurations still get transactional rollback.
	wasHealthy := d.testConfig() == nil

	var writeErr error
	if hasRecord {
		_, writeErr = d.client.Update(ctx, nil, nil, existing.LegacyID, request)
	} else {
		_, writeErr = d.client.Create(ctx, nil, nil, request)
	}
	if writeErr != nil {
		if restoreErr := rollback(); restoreErr != nil {
			writeErr = errors.Join(writeErr, fmt.Errorf("rollback failed: %w", restoreErr))
		}
		// The module lookup already succeeded, so a failed create or update is a
		// server-side pair write failure, not an availability answer.
		writeServerError(c, "write the certificate pair", writeErr)
		return
	}

	if testErr := d.testConfig(); testErr != nil {
		if wasHealthy {
			writeServerError(c, "test the nginx configuration", config.RollbackError(testErr, restoreAndReload))
			return
		}
		logger.Warnf("Certificate sync stored a valid pair; nginx reload deferred until configuration is healthy: %v", testErr)
		c.JSON(http.StatusOK, gin.H{"message": "ok", "reload_pending": true})
		return
	}
	if reloadErr := d.reload(); reloadErr != nil {
		if !wasHealthy {
			logger.Warnf("Certificate sync stored a valid pair; nginx reload is pending: %v", reloadErr)
			c.JSON(http.StatusOK, gin.H{"message": "ok", "reload_pending": true})
			return
		}
		writeServerError(c, "reload nginx", config.RollbackError(reloadErr, restoreAndReload))
		return
	}
	c.JSON(http.StatusOK, gin.H{"message": "ok"})
}

// certificateSyncWrite builds the node write payload of one sync. The record
// carries the supplied certificate identity; the optional PEM pair travels to
// the node, which validates it, writes it under the allowed roots and records
// the fingerprint and file metadata.
func certificateSyncWrite(payload cert.SyncCertificatePayload, keyType certcrypto.KeyType) nodeapi.CertificateWrite {
	return nodeapi.CertificateWrite{
		Name:                  strings.TrimSpace(payload.Name),
		SSLCertificatePath:    strings.TrimSpace(payload.SSLCertificatePath),
		SSLCertificateKeyPath: strings.TrimSpace(payload.SSLCertificateKeyPath),
		SSLCertificate:        payload.SSLCertificate,
		SSLCertificateKey:     payload.SSLCertificateKey,
		AutoCert:              model.AutoCertSync,
		KeyType:               string(keyType),
		AllowedRoots:          certificateAllowedRoots(),
	}
}

// certificateSyncMetadataWrite drops the PEM pair so a record whose files
// already match is only registered, never rewritten.
func certificateSyncMetadataWrite(request nodeapi.CertificateWrite) nodeapi.CertificateWrite {
	request.SSLCertificate = ""
	request.SSLCertificateKey = ""
	return request
}

// mergeSyncCertificateWrite keeps the record fields a sync does not own. The
// node update is a full-field update, so a replication of an existing record
// must carry the current filename, domains, auto-cert state, ACME configuration,
// flags and deployment targets instead of clearing them. The supplied name wins
// when it is not empty; the key type and both ssl paths always come from the
// sync request.
func mergeSyncCertificateWrite(request nodeapi.CertificateWrite, existing nodeapi.Certificate) nodeapi.CertificateWrite {
	if request.Name == "" {
		request.Name = existing.Name
	}
	request.Domains = existing.Domains
	request.Filename = existing.Filename
	request.AutoCert = existing.AutoCert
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
	request.SelfSignedConfig = existing.SelfSignedConfig
	return request
}

// syncRecordMatches reports whether the node record already carries the
// metadata of the sync payload. The files match in this path, so a matching
// record needs no node action at all.
func syncRecordMatches(existing nodeapi.Certificate, payload cert.SyncCertificatePayload, keyType certcrypto.KeyType) bool {
	name := strings.TrimSpace(payload.Name)
	if name == "" {
		name = existing.Name
	}
	return existing.Name == name &&
		existing.SSLCertificatePath == strings.TrimSpace(payload.SSLCertificatePath) &&
		existing.SSLCertificateKeyPath == strings.TrimSpace(payload.SSLCertificateKeyPath) &&
		existing.KeyType == string(keyType)
}
