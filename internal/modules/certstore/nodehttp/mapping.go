package nodehttp

import (
	"github.com/0xJacky/Nginx-UI/internal/modules/certstore/nodeapi"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/go-acme/lego/v5/certcrypto"
)

// nodeCertificate maps one node record to the controller certificate model.
// The node record carries metadata only; the resource column (ACME material)
// is intentionally absent, so the mapped model has no Resource.
func nodeCertificate(record *nodeapi.Certificate) *model.Cert {
	if record == nil {
		return &model.Cert{}
	}
	certModel := &model.Cert{
		Model: model.Model{
			ID:        record.ID,
			CreatedAt: record.CreatedAt,
			UpdatedAt: record.UpdatedAt,
		},
		Name:                              record.Name,
		Domains:                           record.Domains,
		Filename:                          record.Filename,
		SSLCertificatePath:                record.SSLCertificatePath,
		SSLCertificateKeyPath:             record.SSLCertificateKeyPath,
		Fingerprint:                       record.Fingerprint,
		AutoCert:                          record.AutoCert,
		ChallengeMethod:                   record.ChallengeMethod,
		Profile:                           record.Profile,
		DnsCredentialID:                   record.DNSCredentialID,
		ACMEUserID:                        record.ACMEUserID,
		KeyType:                           certcrypto.KeyType(record.KeyType),
		SyncNodeIds:                       record.SyncNodeIDs,
		IssueNodeID:                       record.IssueNodeID,
		MustStaple:                        record.MustStaple,
		LegoDisableCNAMESupport:           record.LegoDisableCNAMESupport,
		DisableAuthoritativeNSPropagation: record.DisableAuthoritativeNSPropagation,
		EnableCommonName:                  record.EnableCommonName,
		RevokeOld:                         record.RevokeOld,
		Status:                            record.Status,
		LastError:                         record.LastError,
		LastAttemptAt:                     record.LastAttemptAt,
	}
	if certModel.ID == 0 {
		// A record that was never seeded from a controller row has no legacy
		// integer id; the HTTP surface then addresses it by uid only, and the
		// zero id is the visible marker.
		certModel.ID = record.LegacyID
	}
	if record.SelfSignedConfig != nil {
		certModel.SelfSignedConfig = &model.SelfSignedCertConfig{
			IPAddresses:  record.SelfSignedConfig.IPAddresses,
			ValidityDays: record.SelfSignedConfig.ValidityDays,
		}
	}
	return certModel
}
