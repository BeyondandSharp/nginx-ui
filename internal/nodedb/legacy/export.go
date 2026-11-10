package legacy

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/nodedb/legacy/archive"
	"github.com/0xJacky/Nginx-UI/model"
	"gorm.io/gorm"
)

// ExportOptions configures Export.
type ExportOptions struct {
	// NodeKey selects the target node. An empty value is the local full core
	// ("0"), which exports every record.
	NodeKey string
	// IncludeLocal includes records without a sync-node policy (access lists,
	// upstream configs and records with empty SyncNodeIDs) in a filtered
	// export. A local full core export always includes them.
	IncludeLocal bool
	// WithSecrets includes certificate material. The caller must have
	// bootstrapped settings so the controller certificate resource can be
	// decrypted; the exporter never includes material otherwise.
	WithSecrets bool
	// AppVersion is recorded in the archive metadata.
	AppVersion string
	// Database is the controller database path recorded in the archive
	// metadata.
	Database string
	// Now overrides the archive creation time. Nil uses time.Now.
	Now time.Time
}

// Export reads the legacy controller rows through db and builds a sealed
// node-db-export/v1 archive for the target node. The query runs read-only; the
// exporter never writes the controller database.
//
// The default export is the local full core: every live site, stream, access
// list, upstream config and certificate. A filtered export (NodeKey != "0")
// keeps only the records whose SyncNodeIDs contain the target node; records
// without a sync policy are left out unless IncludeLocal is set, and the
// local-only access lists and upstream configs follow the same rule.
func Export(ctx context.Context, db *gorm.DB, opts ExportOptions) (*archive.Archive, error) {
	if db == nil {
		return nil, errors.New("legacy export: database handle is required")
	}
	nodeKey := strings.TrimSpace(opts.NodeKey)
	if nodeKey == "" {
		nodeKey = "0"
	}
	nodeID, err := strconv.ParseUint(nodeKey, 10, 64)
	if err != nil {
		return nil, fmt.Errorf("legacy export: node key %q is not a non-negative decimal integer", nodeKey)
	}
	includeLocal := opts.IncludeLocal || nodeID == 0
	now := opts.Now
	if now.IsZero() {
		now = time.Now()
	}
	database := strings.TrimSpace(opts.Database)
	if database == "" {
		database = "controller"
	}

	archiveDoc := &archive.Archive{
		Metadata: archive.Metadata{
			Format:    archive.Format,
			CreatedAt: now.UTC().Truncate(time.Second),
			Source: archive.Source{
				AppVersion: opts.AppVersion,
				Database:   database,
				NodeKey:    nodeKey,
			},
			Options: archive.Options{
				WithSecrets:  opts.WithSecrets,
				IncludeLocal: includeLocal,
			},
		},
		NamespaceUIDs:   []archive.NamespaceMapping{},
		Sites:           []archive.SiteRecord{},
		Streams:         []archive.StreamRecord{},
		AccessLists:     []archive.AccessListRecord{},
		UpstreamConfigs: []archive.UpstreamConfigRecord{},
		Certificates:    []archive.CertificateRecord{},
	}

	namespaces := map[uint64]struct{}{}
	selected := func(syncNodeIDs []uint64) bool {
		if nodeID == 0 {
			return true
		}
		if slices.Contains(syncNodeIDs, nodeID) {
			return true
		}
		return includeLocal && len(syncNodeIDs) == 0
	}

	var sites []model.Site
	if err := db.WithContext(ctx).Order("id ASC").Find(&sites).Error; err != nil {
		return nil, fmt.Errorf("legacy export: read sites: %w", err)
	}
	for index := range sites {
		site := &sites[index]
		if !selected(site.SyncNodeIDs) {
			continue
		}
		namespaceUID := namespaceUIDFor(site.NamespaceID)
		if namespaceUID != "" {
			namespaces[site.NamespaceID] = struct{}{}
		}
		archiveDoc.Sites = append(archiveDoc.Sites, archive.SiteRecord{
			UID:           archive.DeriveUID(archive.UIDKindSite, site.ID),
			LegacyID:      site.ID,
			Path:          site.Path,
			NamespaceUID:  namespaceUID,
			Description:   site.Description,
			Advanced:      site.Advanced,
			RemoteEnabled: site.RemoteEnabled,
			ManagedBy:     site.ManagedBy,
			SyncNodeIDs:   cloneUint64s(site.SyncNodeIDs),
			CreatedAt:     site.CreatedAt,
			UpdatedAt:     site.UpdatedAt,
		})
	}

	var streams []model.Stream
	if err := db.WithContext(ctx).Order("id ASC").Find(&streams).Error; err != nil {
		return nil, fmt.Errorf("legacy export: read streams: %w", err)
	}
	for index := range streams {
		stream := &streams[index]
		if !selected(stream.SyncNodeIDs) {
			continue
		}
		namespaceUID := namespaceUIDFor(stream.NamespaceID)
		if namespaceUID != "" {
			namespaces[stream.NamespaceID] = struct{}{}
		}
		archiveDoc.Streams = append(archiveDoc.Streams, archive.StreamRecord{
			UID:           archive.DeriveUID(archive.UIDKindStream, stream.ID),
			LegacyID:      stream.ID,
			Path:          stream.Path,
			NamespaceUID:  namespaceUID,
			Advanced:      stream.Advanced,
			RemoteEnabled: stream.RemoteEnabled,
			SyncNodeIDs:   cloneUint64s(stream.SyncNodeIDs),
			CreatedAt:     stream.CreatedAt,
			UpdatedAt:     stream.UpdatedAt,
		})
	}

	if includeLocal {
		var accessLists []model.AccessList
		if err := db.WithContext(ctx).Order("id ASC").Find(&accessLists).Error; err != nil {
			return nil, fmt.Errorf("legacy export: read access lists: %w", err)
		}
		for index := range accessLists {
			record, err := accessListRecord(&accessLists[index])
			if err != nil {
				return nil, err
			}
			archiveDoc.AccessLists = append(archiveDoc.AccessLists, record)
		}

		var upstreamConfigs []model.UpstreamConfig
		if err := db.WithContext(ctx).Order("id ASC").Find(&upstreamConfigs).Error; err != nil {
			return nil, fmt.Errorf("legacy export: read upstream configs: %w", err)
		}
		for index := range upstreamConfigs {
			config := &upstreamConfigs[index]
			archiveDoc.UpstreamConfigs = append(archiveDoc.UpstreamConfigs, archive.UpstreamConfigRecord{
				UID:       archive.DeriveUID(archive.UIDKindUpstreamConfig, config.ID),
				LegacyID:  config.ID,
				Socket:    config.Socket,
				Enabled:   config.Enabled,
				CreatedAt: config.CreatedAt,
				UpdatedAt: config.UpdatedAt,
			})
		}
	}

	var certificates []model.Cert
	certQuery := db.WithContext(ctx).Order("id ASC")
	if !opts.WithSecrets {
		// Never select the encrypted certificate resource for a metadata-only
		// export: the material must not be read at all.
		certQuery = certQuery.Omit("Resource")
	}
	if err := certQuery.Find(&certificates).Error; err != nil {
		return nil, fmt.Errorf("legacy export: read certificates: %w", err)
	}
	for index := range certificates {
		cert := &certificates[index]
		if !selected(cert.SyncNodeIds) {
			continue
		}
		record, err := certificateRecord(cert, opts.WithSecrets)
		if err != nil {
			return nil, err
		}
		archiveDoc.Certificates = append(archiveDoc.Certificates, record)
	}

	namespaceIDs := make([]uint64, 0, len(namespaces))
	for id := range namespaces {
		namespaceIDs = append(namespaceIDs, id)
	}
	slices.Sort(namespaceIDs)
	for _, id := range namespaceIDs {
		archiveDoc.NamespaceUIDs = append(archiveDoc.NamespaceUIDs, archive.NamespaceMapping{
			LegacyID:     id,
			NamespaceUID: archive.DeriveNamespaceUID(id),
		})
	}

	if err := archiveDoc.Seal(); err != nil {
		return nil, err
	}
	return archiveDoc, nil
}

// accessListRecord converts one controller access list. A ref rule keeps the
// legacy reference id and the deterministic external reference uid; a rule with
// no reference is dropped rather than producing an archive the import would
// reject.
func accessListRecord(list *model.AccessList) (archive.AccessListRecord, error) {
	rules := make([]archive.AccessRule, len(list.Rules))
	for index, rule := range list.Rules {
		converted := archive.AccessRule{Type: rule.Type, Value: rule.Value, Note: rule.Note}
		switch strings.TrimSpace(rule.Type) {
		case archiveRuleRef:
			if rule.RefID == 0 {
				return archive.AccessListRecord{}, fmt.Errorf(
					"legacy export: access list %d ref rule %d has no ref_id", list.ID, index)
			}
			converted.RefLegacyID = rule.RefID
			converted.RefUID = archive.DeriveUID(archive.UIDKindAccessList, rule.RefID)
		case archiveRuleAllow, archiveRuleDeny:
			converted.RefUID = ""
			converted.RefLegacyID = 0
		default:
			return archive.AccessListRecord{}, fmt.Errorf(
				"legacy export: access list %d rule %d has unknown type %q", list.ID, index, rule.Type)
		}
		rules[index] = converted
	}
	return archive.AccessListRecord{
		UID:       archive.DeriveUID(archive.UIDKindAccessList, list.ID),
		LegacyID:  list.ID,
		Name:      list.Name,
		Slug:      list.Slug,
		Fallback:  list.Fallback,
		Rules:     rules,
		CreatedAt: list.CreatedAt,
		UpdatedAt: list.UpdatedAt,
	}, nil
}

// Controller rule types mirrored from the model package so the exporter does not
// import the constants just for a switch.
const (
	archiveRuleAllow = "allow"
	archiveRuleDeny  = "deny"
	archiveRuleRef   = "ref"
)

// certificateRecord converts one controller certificate. Material is copied only
// when withSecrets is set; it is never logged.
func certificateRecord(cert *model.Cert, withSecrets bool) (archive.CertificateRecord, error) {
	record := archive.CertificateRecord{
		UID:                   archive.DeriveUID(archive.UIDKindCertificate, cert.ID),
		LegacyID:              cert.ID,
		Name:                  cert.Name,
		Filename:              cert.Filename,
		SSLCertificatePath:    cert.SSLCertificatePath,
		SSLCertificateKeyPath: cert.SSLCertificateKeyPath,
		Fingerprint:           cert.Fingerprint,
		Domains:               cloneStrings(cert.Domains),
		AutoCert:              cert.AutoCert,
		ChallengeMethod:       cert.ChallengeMethod,
		Profile:               cert.Profile,
		KeyType:               string(cert.KeyType),
		IssueNodeID:           cert.IssueNodeID,
		SyncNodeIDs:           cloneUint64s(cert.SyncNodeIds),
		Status:                cert.Status,
		LastError:             cert.LastError,
		LastAttemptAt:         cloneTime(cert.LastAttemptAt),
		CreatedAt:             cert.CreatedAt,
		UpdatedAt:             cert.UpdatedAt,
		Extra: archive.CertExtra{
			MustStaple:                        cert.MustStaple,
			LegoDisableCNAMESupport:           cert.LegoDisableCNAMESupport,
			DisableAuthoritativeNSPropagation: cert.DisableAuthoritativeNSPropagation,
			EnableCommonName:                  cert.EnableCommonName,
			RevokeOld:                         cert.RevokeOld,
			Log:                               cert.Log,
		},
	}
	if cert.SelfSignedConfig != nil {
		record.Extra.SelfSignedConfig = &archive.SelfSignedConfig{
			IPAddresses:  cloneStrings(cert.SelfSignedConfig.IPAddresses),
			ValidityDays: cert.SelfSignedConfig.ValidityDays,
		}
	}
	if withSecrets && cert.Resource != nil {
		material := &archive.Material{
			Domain:            cert.Resource.Domain,
			PrivateKey:        cloneBytes(cert.Resource.PrivateKey),
			Certificate:       cloneBytes(cert.Resource.Certificate),
			IssuerCertificate: cloneBytes(cert.Resource.IssuerCertificate),
			CSR:               cloneBytes(cert.Resource.CSR),
		}
		if !material.Empty() {
			record.Material = material
		}
	}
	return record, nil
}

// namespaceUIDFor returns the deterministic namespace_uid of a controller
// namespace id. Zero means "no namespace" and yields an empty uid.
func namespaceUIDFor(namespaceID uint64) string {
	if namespaceID == 0 {
		return ""
	}
	return archive.DeriveNamespaceUID(namespaceID)
}

// cloneUint64s copies a slice, preserving nil.
func cloneUint64s(values []uint64) []uint64 {
	if values == nil {
		return nil
	}
	return append([]uint64(nil), values...)
}

// cloneStrings copies a slice, preserving nil.
func cloneStrings(values []string) []string {
	if values == nil {
		return nil
	}
	return append([]string(nil), values...)
}

// cloneBytes copies a byte slice, preserving nil.
func cloneBytes(values []byte) []byte {
	if values == nil {
		return nil
	}
	return append([]byte(nil), values...)
}

// cloneTime copies an optional timestamp.
func cloneTime(value *time.Time) *time.Time {
	if value == nil {
		return nil
	}
	copy := *value
	return &copy
}
