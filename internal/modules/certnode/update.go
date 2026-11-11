package certnode

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/nodedb/certshard"
)

// UpdateRequest is the certs.update action payload. The record addressed by uid
// or legacy_id is replaced with the request fields; uid and legacy_id are kept.
type UpdateRequest struct {
	// UID selects the record by its external identity. It wins over LegacyID.
	UID string `json:"uid,omitempty"`
	// LegacyID selects the record by its node-local transitional id.
	LegacyID *int64 `json:"legacy_id,omitempty"`
	// Record carries the replacement certificate metadata.
	Record SeedCertificate `json:"record"`
	// CertificatePEM is the optional replacement PEM leaf certificate.
	CertificatePEM string `json:"certificate_pem,omitempty"`
	// KeyPEM is the optional replacement PEM private key. It must be supplied
	// together with CertificatePEM.
	KeyPEM string `json:"key_pem,omitempty"`
	// AllowedRoots lists the directories a supplied PEM pair may be written
	// under. Writing files requires at least one root.
	AllowedRoots []string `json:"allowed_roots,omitempty"`
}

// Update replaces the metadata of one stored certificate record. The request
// record is a full-field update mirroring the HTTP modify route: paths, name,
// domains, auto-cert state, challenge method, profile, key type, issue node,
// sync nodes and the payload flags follow the request. The stored uid, legacy
// id, fingerprint and issuance status are node-owned and survive the update; a
// supplied PEM pair replaces the recorded files atomically and refreshes the
// fingerprint and file metadata. The response is the stored CertView and never
// carries the certificate or private key bytes.
func (n *Node) Update(ctx context.Context, req UpdateRequest) (CertView, error) {
	current, err := n.resolveUpdateTarget(ctx, req)
	if err != nil {
		return CertView{}, err
	}
	record := req.Record
	if err := rejectWriteMaterial(record.Material, "certs.update"); err != nil {
		return CertView{}, err
	}
	certificatePath := strings.TrimSpace(record.SSLCertificatePath)
	keyPath := strings.TrimSpace(record.SSLCertificateKeyPath)
	if certificatePath == "" || keyPath == "" {
		return CertView{}, fmt.Errorf("record.ssl_certificate_path and record.ssl_certificate_key_path are required")
	}
	pair, err := parseCertificatePair(req.CertificatePEM, req.KeyPEM)
	if err != nil {
		return CertView{}, err
	}
	if pair != nil {
		if err := writeCertificatePair(certificatePath, keyPath, pair, req.AllowedRoots); err != nil {
			return CertView{}, err
		}
	}
	updated, err := applyCertificateRecord(current, record)
	if err != nil {
		return CertView{}, err
	}
	if pair != nil {
		updated.Fingerprint = certificateFingerprint(pair.leaf)
		updated.Files = certificateWriteFiles(current.Files, certificatePath, keyPath, pair.certificatePEM, pair.keyPEM, time.Now().UTC())
	} else {
		// A metadata-only update leaves the recorded file set untouched.
		updated.Files = nil
	}
	stored, err := n.store.Update(ctx, updated)
	if err != nil {
		return CertView{}, err
	}
	return newCertView(stored)
}

// resolveUpdateTarget selects the record named by the update request.
func (n *Node) resolveUpdateTarget(ctx context.Context, req UpdateRequest) (certshard.Cert, error) {
	if uid := strings.TrimSpace(req.UID); uid != "" {
		return n.store.Get(ctx, uid)
	}
	if req.LegacyID != nil {
		if *req.LegacyID <= 0 {
			return certshard.Cert{}, fmt.Errorf("params.legacy_id must be greater than zero: %d", *req.LegacyID)
		}
		view, err := n.getByLegacyID(ctx, *req.LegacyID)
		if err != nil {
			return certshard.Cert{}, err
		}
		return view.Cert, nil
	}
	return certshard.Cert{}, errors.New("params.uid or params.legacy_id is required")
}
