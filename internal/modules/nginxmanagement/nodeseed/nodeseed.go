// Package nodeseed builds the controller-side snapshot of the nginx-management
// records that belong on one runtime node and seeds the node database through
// the nginx-management-node module before the controller dispatches a request
// to it.
//
// The controller never opens the node database. It reads its own rows, sends
// them as the db.seed action and uses the node module's db.status counts as the
// idempotency marker, so seeding a node twice is safe and the controller never
// writes a row to record progress.
//
// Namespaces are a read-only snapshot: the node receives the current
// namespaces so site and stream records keep a valid namespace id, but the
// namespace policy itself stays on the controller. Sites and streams are copied
// when their SyncNodeIDs contain the node id or when their namespace is synced
// to the node. Access lists and managed upstream configurations are node-local
// files, so every row is copied. Certificates travel as metadata only: the
// node must never receive private keys or certificate material through the
// seed action.
package nodeseed

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"github.com/0xJacky/Nginx-UI/model"
)

const (
	// ModuleName is the module that owns the node-side nginx-management record
	// set.
	ModuleName = "nginx-management-node"
	// ActionHTTP routes one HTTP request through the module's Gin engine.
	ActionHTTP = "http"
	// ActionSeed imports the controller snapshot into the node database.
	ActionSeed = "db.seed"
	// ActionStatus reports the node database path, counts and schema versions.
	ActionStatus = "db.status"
)

// NodeKey returns the decimal controller node id. The node module resolves its
// database as <NGINX_UI_NODE_DB_ROOT>/<node_key>/nginx-management.db, so the id
// travels as the path element rather than as a query.
func NodeKey(nodeID uint64) string {
	return strconv.FormatUint(nodeID, 10)
}

// CertificateMetadata is the node-safe view of a controller certificate. It
// deliberately has no Resource field: the controller's private key and
// certificate material are not part of the payload, and the node database
// stores the same metadata-only record.
type CertificateMetadata struct {
	ID                    uint64   `json:"id"`
	Name                  string   `json:"name"`
	Domains               []string `json:"domains"`
	Filename              string   `json:"filename"`
	SSLCertificatePath    string   `json:"ssl_certificate_path"`
	SSLCertificateKeyPath string   `json:"ssl_certificate_key_path"`
	Fingerprint           string   `json:"fingerprint"`
	AutoCert              int      `json:"auto_cert"`
	ChallengeMethod       string   `json:"challenge_method"`
	Profile               string   `json:"profile"`
	KeyType               string   `json:"key_type"`
	SyncNodeIds           []uint64 `json:"sync_node_ids"`
	IssueNodeID           uint64   `json:"issue_node_id"`
	MustStaple            bool     `json:"must_staple"`
	Status                string   `json:"status"`
	LastError             string   `json:"last_error"`
}

// Seed is one node snapshot. Every slice is non-nil after Build so the action
// payload always carries JSON arrays.
type Seed struct {
	Namespaces      []*model.Namespace
	Sites           []*model.Site
	Streams         []*model.Stream
	AccessLists     []*model.AccessList
	UpstreamConfigs []*model.UpstreamConfig
	// SiteConfigs are the site-check/navigation records; the node keeps their
	// controller ids because the routes address them by id.
	SiteConfigs           []*model.SiteConfig
	SiteHealthAlertStates []*model.SiteHealthAlertState
	Certificates          []CertificateMetadata
}

// Counts returns the number of records of each collection.
func (s *Seed) Counts() map[string]int {
	if s == nil {
		return map[string]int{}
	}
	return map[string]int{
		"namespaces":               len(s.Namespaces),
		"sites":                    len(s.Sites),
		"streams":                  len(s.Streams),
		"access_lists":             len(s.AccessLists),
		"upstream_configs":         len(s.UpstreamConfigs),
		"site_configs":             len(s.SiteConfigs),
		"site_health_alert_states": len(s.SiteHealthAlertStates),
		"certificates":             len(s.Certificates),
	}
}

// Params renders the db.seed action parameters for one node key.
func (s *Seed) Params(nodeKey string) map[string]any {
	if s == nil {
		s = &Seed{}
	}
	return map[string]any{
		"node_key":                 nodeKey,
		"namespaces":               nonNilSlice(s.Namespaces),
		"sites":                    nonNilSlice(s.Sites),
		"streams":                  nonNilSlice(s.Streams),
		"access_lists":             nonNilSlice(s.AccessLists),
		"upstream_configs":         nonNilSlice(s.UpstreamConfigs),
		"site_configs":             nonNilSlice(s.SiteConfigs),
		"site_health_alert_states": nonNilSlice(s.SiteHealthAlertStates),
		"certificates":             nonNilCertificates(s.Certificates),
	}
}

func nonNilSlice[T any](items []T) []T {
	if items == nil {
		return []T{}
	}
	return items
}

func nonNilCertificates(items []CertificateMetadata) []CertificateMetadata {
	if items == nil {
		return []CertificateMetadata{}
	}
	return items
}

// Build loads the controller records that belong on the node. It only reads
// the controller database.
//
// A site or stream is included when its SyncNodeIDs contain nodeID or when its
// namespace has nodeID in SyncNodeIds. Ingress-generated sites are included:
// they are delivered sites like any other record, and the node must be able to
// render and test them. Certificate rows are selected without their Resource
// column and copied as metadata only; a row is included when it is synced to
// the node or was issued on it.
func Build(ctx context.Context, nodeID uint64) (*Seed, error) {
	return build(ctx, nodeID, false)
}

// BuildLocal loads every controller record for the local full core. The local
// node is the controller itself, so all rows belong to it; there is no sync
// node filter to apply.
func BuildLocal(ctx context.Context) (*Seed, error) {
	return build(ctx, 0, true)
}

func build(ctx context.Context, nodeID uint64, includeAll bool) (*Seed, error) {
	db := model.UseDB()
	if db == nil {
		return nil, errors.New("controller database is unavailable")
	}
	seed := &Seed{
		Namespaces:            []*model.Namespace{},
		Sites:                 []*model.Site{},
		Streams:               []*model.Stream{},
		AccessLists:           []*model.AccessList{},
		UpstreamConfigs:       []*model.UpstreamConfig{},
		SiteConfigs:           []*model.SiteConfig{},
		SiteHealthAlertStates: []*model.SiteHealthAlertState{},
		Certificates:          []CertificateMetadata{},
	}

	var namespaces []*model.Namespace
	if err := db.WithContext(ctx).Order("id").Find(&namespaces).Error; err != nil {
		return nil, fmt.Errorf("list namespaces: %w", err)
	}
	seed.Namespaces = nonNilSlice(namespaces)
	targetNamespaces := make(map[uint64]struct{}, len(seed.Namespaces))
	for _, namespace := range seed.Namespaces {
		if namespace != nil && containsNodeID(namespace.SyncNodeIds, nodeID) {
			targetNamespaces[namespace.ID] = struct{}{}
		}
	}

	var sites []*model.Site
	if err := db.WithContext(ctx).Order("id").Find(&sites).Error; err != nil {
		return nil, fmt.Errorf("list sites: %w", err)
	}
	for _, site := range sites {
		if site == nil {
			continue
		}
		if !includeAll && !targetsNode(site.SyncNodeIDs, site.NamespaceID, nodeID, targetNamespaces) {
			continue
		}
		seed.Sites = append(seed.Sites, site)
	}

	var streams []*model.Stream
	if err := db.WithContext(ctx).Order("id").Find(&streams).Error; err != nil {
		return nil, fmt.Errorf("list streams: %w", err)
	}
	for _, stream := range streams {
		if stream == nil {
			continue
		}
		if !includeAll && !targetsNode(stream.SyncNodeIDs, stream.NamespaceID, nodeID, targetNamespaces) {
			continue
		}
		seed.Streams = append(seed.Streams, stream)
	}

	var accessLists []*model.AccessList
	if err := db.WithContext(ctx).Order("id").Find(&accessLists).Error; err != nil {
		return nil, fmt.Errorf("list access lists: %w", err)
	}
	seed.AccessLists = nonNilSlice(accessLists)

	var upstreams []*model.UpstreamConfig
	if err := db.WithContext(ctx).Order("id").Find(&upstreams).Error; err != nil {
		return nil, fmt.Errorf("list upstream configs: %w", err)
	}
	seed.UpstreamConfigs = nonNilSlice(upstreams)

	var siteConfigs []*model.SiteConfig
	if err := db.WithContext(ctx).Order("id").Find(&siteConfigs).Error; err != nil {
		return nil, fmt.Errorf("list site configs: %w", err)
	}
	seed.SiteConfigs = nonNilSlice(siteConfigs)

	var alertStates []*model.SiteHealthAlertState
	if err := db.WithContext(ctx).Order("id").Find(&alertStates).Error; err != nil {
		return nil, fmt.Errorf("list site health alert states: %w", err)
	}
	seed.SiteHealthAlertStates = nonNilSlice(alertStates)

	// Select the metadata columns only: reading Resource would decrypt the
	// private key for a record the node must never receive.
	var certs []model.Cert
	if err := db.WithContext(ctx).
		Model(&model.Cert{}).
		Select("id", "name", "domains", "filename", "ssl_certificate_path",
			"ssl_certificate_key_path", "fingerprint", "auto_cert",
			"challenge_method", "profile", "key_type", "sync_node_ids",
			"issue_node_id", "must_staple", "status", "last_error").
		Order("id").
		Find(&certs).Error; err != nil {
		return nil, fmt.Errorf("list certificate metadata: %w", err)
	}
	for index := range certs {
		cert := &certs[index]
		if !includeAll && !containsNodeID(cert.SyncNodeIds, nodeID) && cert.IssueNodeID != nodeID {
			continue
		}
		seed.Certificates = append(seed.Certificates, CertificateMetadata{
			ID:                    cert.ID,
			Name:                  cert.Name,
			Domains:               nonNilSlice(cert.Domains),
			Filename:              cert.Filename,
			SSLCertificatePath:    cert.SSLCertificatePath,
			SSLCertificateKeyPath: cert.SSLCertificateKeyPath,
			Fingerprint:           cert.Fingerprint,
			AutoCert:              cert.AutoCert,
			ChallengeMethod:       cert.ChallengeMethod,
			Profile:               cert.Profile,
			KeyType:               string(cert.KeyType),
			SyncNodeIds:           nonNilSlice(cert.SyncNodeIds),
			IssueNodeID:           cert.IssueNodeID,
			MustStaple:            cert.MustStaple,
			Status:                cert.Status,
			LastError:             cert.LastError,
		})
	}
	return seed, nil
}

func targetsNode(syncNodeIDs []uint64, namespaceID, nodeID uint64, targetNamespaces map[uint64]struct{}) bool {
	if containsNodeID(syncNodeIDs, nodeID) {
		return true
	}
	if namespaceID == 0 {
		return false
	}
	_, targeted := targetNamespaces[namespaceID]
	return targeted
}

func containsNodeID(ids []uint64, nodeID uint64) bool {
	for _, id := range ids {
		if id == nodeID {
			return true
		}
	}
	return false
}
