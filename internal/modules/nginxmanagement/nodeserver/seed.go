package nodeserver

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"time"

	"github.com/0xJacky/Nginx-UI/model"
	"github.com/go-acme/lego/v5/certcrypto"
	"gorm.io/gorm"
)

// SeedPayload is the node slice the controller sends with db.seed. The records
// are the controller model JSON; unknown fields are ignored by encoding/json.
// Certificates carry metadata only: the seed type has no Resource or private
// key field, so certificate material can never reach the node database through
// this action.
type SeedPayload struct {
	Namespaces      []model.Namespace      `json:"namespaces"`
	Sites           []model.Site           `json:"sites"`
	Streams         []model.Stream         `json:"streams"`
	AccessLists     []model.AccessList     `json:"access_lists"`
	UpstreamConfigs []model.UpstreamConfig `json:"upstream_configs"`
	// SiteConfigs are the site-check/navigation records. They keep their
	// controller ids because the navigation, health-check and order routes
	// address them by id.
	SiteConfigs           []model.SiteConfig           `json:"site_configs"`
	SiteHealthAlertStates []model.SiteHealthAlertState `json:"site_health_alert_states"`
	Certificates          []CertificateSeed            `json:"certificates"`
}

// CertificateSeed is the certificate metadata the node stores. It mirrors the
// non-secret columns the handlers read. Resource, the private key, the
// certificate and the issuer certificate are deliberately absent.
type CertificateSeed struct {
	Name                  string             `json:"name"`
	Filename              string             `json:"filename"`
	Domains               []string           `json:"domains"`
	SSLCertificatePath    string             `json:"ssl_certificate_path"`
	SSLCertificateKeyPath string             `json:"ssl_certificate_key_path"`
	Fingerprint           string             `json:"fingerprint"`
	AutoCert              int                `json:"auto_cert"`
	ChallengeMethod       string             `json:"challenge_method"`
	Profile               string             `json:"profile"`
	KeyType               certcrypto.KeyType `json:"key_type"`
	Status                string             `json:"status"`
	SyncNodeIDs           []uint64           `json:"sync_node_ids"`
	IssueNodeID           uint64             `json:"issue_node_id"`
}

// SeedCounts is the per-record-set outcome of db.seed.
type SeedCounts struct {
	Created int `json:"created"`
	Updated int `json:"updated"`
	Skipped int `json:"skipped"`
}

// SeedResult is the db.seed response.
type SeedResult struct {
	OK      bool                  `json:"ok"`
	Path    string                `json:"path"`
	NodeKey string                `json:"node_key"`
	Created int                   `json:"created"`
	Updated int                   `json:"updated"`
	Skipped int                   `json:"skipped"`
	Counts  map[string]SeedCounts `json:"counts"`
}

// seedOutcome is what happened to one record.
type seedOutcome int

const (
	outcomeSkipped seedOutcome = iota
	outcomeCreated
	outcomeUpdated
)

// Seed upserts the node slice. It is idempotent: namespaces are matched by id
// or name, sites and streams by path, access lists by slug, upstream configs by
// socket and certificates by filename. Re-seeding unchanged records changes
// nothing and reports them as skipped.
func (s *Store) Seed(ctx context.Context, payload SeedPayload) (SeedResult, error) {
	result := SeedResult{
		OK:      true,
		Path:    s.path,
		NodeKey: s.nodeKey,
		Counts: map[string]SeedCounts{
			"namespaces":               {},
			"sites":                    {},
			"streams":                  {},
			"access_lists":             {},
			"upstream_configs":         {},
			"site_configs":             {},
			"site_health_alert_states": {},
			"certificates":             {},
		},
	}
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		for _, namespace := range payload.Namespaces {
			outcome, err := upsertNamespace(tx, namespace)
			if err := recordOutcome(&result, "namespaces", outcome, err); err != nil {
				return err
			}
		}
		for _, site := range payload.Sites {
			outcome, err := upsertSite(tx, site)
			if err := recordOutcome(&result, "sites", outcome, err); err != nil {
				return err
			}
		}
		for _, stream := range payload.Streams {
			outcome, err := upsertStream(tx, stream)
			if err := recordOutcome(&result, "streams", outcome, err); err != nil {
				return err
			}
		}
		for _, list := range payload.AccessLists {
			outcome, err := upsertAccessList(tx, list)
			if err := recordOutcome(&result, "access_lists", outcome, err); err != nil {
				return err
			}
		}
		for _, upstream := range payload.UpstreamConfigs {
			outcome, err := upsertUpstreamConfig(tx, upstream)
			if err := recordOutcome(&result, "upstream_configs", outcome, err); err != nil {
				return err
			}
		}
		for _, siteConfig := range payload.SiteConfigs {
			outcome, err := upsertSiteConfig(tx, siteConfig)
			if err := recordOutcome(&result, "site_configs", outcome, err); err != nil {
				return err
			}
		}
		for _, state := range payload.SiteHealthAlertStates {
			outcome, err := upsertSiteHealthAlertState(tx, state)
			if err := recordOutcome(&result, "site_health_alert_states", outcome, err); err != nil {
				return err
			}
		}
		for _, certificate := range payload.Certificates {
			outcome, err := upsertCertificate(tx, certificate)
			if err := recordOutcome(&result, "certificates", outcome, err); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return SeedResult{}, err
	}
	for _, counts := range result.Counts {
		result.Created += counts.Created
		result.Updated += counts.Updated
		result.Skipped += counts.Skipped
	}
	return result, nil
}

// recordOutcome folds one upsert result into the response counters.
func recordOutcome(result *SeedResult, kind string, outcome seedOutcome, err error) error {
	if err != nil {
		return err
	}
	counts := result.Counts[kind]
	switch outcome {
	case outcomeCreated:
		counts.Created++
	case outcomeUpdated:
		counts.Updated++
	default:
		counts.Skipped++
	}
	result.Counts[kind] = counts
	return nil
}

// upsertNamespace matches a namespace by id or name. Namespace rows are a
// read-only snapshot of the controller policy: the node stores them so the
// handlers can resolve namespaces, but the node has no namespace mutation
// route.
func upsertNamespace(tx *gorm.DB, in model.Namespace) (seedOutcome, error) {
	var existing model.Namespace
	var err error
	switch {
	case in.ID != 0:
		err = tx.Where("id = ? OR name = ?", in.ID, in.Name).First(&existing).Error
	case strings.TrimSpace(in.Name) != "":
		err = tx.Where("name = ?", in.Name).First(&existing).Error
	default:
		return outcomeSkipped, nil
	}
	// The controller schema fills several namespace columns with defaults
	// when a zero value is inserted. Apply the same defaults here so a second
	// seed of the same record compares equal and is reported as skipped.
	desired := namespaceRecord(in)
	desired.ID = in.ID
	if errors.Is(err, gorm.ErrRecordNotFound) {
		if err := tx.Create(&desired).Error; err != nil {
			return outcomeSkipped, fmt.Errorf("create namespace %q: %w", in.Name, err)
		}
		return outcomeCreated, nil
	}
	if err != nil {
		return outcomeSkipped, fmt.Errorf("find namespace %q: %w", in.Name, err)
	}
	if sameNamespace(existing, desired) {
		return outcomeSkipped, nil
	}
	existing.Name = desired.Name
	existing.SyncNodeIds = desired.SyncNodeIds
	existing.OrderID = desired.OrderID
	existing.PostSyncAction = desired.PostSyncAction
	existing.UpstreamTestType = desired.UpstreamTestType
	existing.DeployMode = desired.DeployMode
	existing.SyncStrategy = desired.SyncStrategy
	existing.SyncIntervalMinutes = desired.SyncIntervalMinutes
	if err := tx.Save(&existing).Error; err != nil {
		return outcomeSkipped, fmt.Errorf("update namespace %q: %w", in.Name, err)
	}
	return outcomeUpdated, nil
}

// upsertSite matches a site by path.
func upsertSite(tx *gorm.DB, in model.Site) (seedOutcome, error) {
	path := strings.TrimSpace(in.Path)
	if path == "" {
		return outcomeSkipped, nil
	}
	var existing model.Site
	err := tx.Where("path = ?", path).First(&existing).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		record := model.Site{
			Path:          path,
			Description:   in.Description,
			Advanced:      in.Advanced,
			NamespaceID:   in.NamespaceID,
			SyncNodeIDs:   cloneUint64s(in.SyncNodeIDs),
			RemoteEnabled: in.RemoteEnabled,
			ManagedBy:     in.ManagedBy,
		}
		if err := tx.Create(&record).Error; err != nil {
			return outcomeSkipped, fmt.Errorf("create site %q: %w", path, err)
		}
		return outcomeCreated, nil
	}
	if err != nil {
		return outcomeSkipped, fmt.Errorf("find site %q: %w", path, err)
	}
	if sameSite(existing, in) {
		return outcomeSkipped, nil
	}
	existing.Description = in.Description
	existing.Advanced = in.Advanced
	existing.NamespaceID = in.NamespaceID
	existing.SyncNodeIDs = cloneUint64s(in.SyncNodeIDs)
	existing.RemoteEnabled = in.RemoteEnabled
	existing.ManagedBy = in.ManagedBy
	if err := tx.Save(&existing).Error; err != nil {
		return outcomeSkipped, fmt.Errorf("update site %q: %w", path, err)
	}
	return outcomeUpdated, nil
}

// upsertStream matches a stream by path.
func upsertStream(tx *gorm.DB, in model.Stream) (seedOutcome, error) {
	path := strings.TrimSpace(in.Path)
	if path == "" {
		return outcomeSkipped, nil
	}
	var existing model.Stream
	err := tx.Where("path = ?", path).First(&existing).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		record := model.Stream{
			Path:          path,
			Advanced:      in.Advanced,
			NamespaceID:   in.NamespaceID,
			SyncNodeIDs:   cloneUint64s(in.SyncNodeIDs),
			RemoteEnabled: in.RemoteEnabled,
		}
		if err := tx.Create(&record).Error; err != nil {
			return outcomeSkipped, fmt.Errorf("create stream %q: %w", path, err)
		}
		return outcomeCreated, nil
	}
	if err != nil {
		return outcomeSkipped, fmt.Errorf("find stream %q: %w", path, err)
	}
	if sameStream(existing, in) {
		return outcomeSkipped, nil
	}
	existing.Advanced = in.Advanced
	existing.NamespaceID = in.NamespaceID
	existing.SyncNodeIDs = cloneUint64s(in.SyncNodeIDs)
	existing.RemoteEnabled = in.RemoteEnabled
	if err := tx.Save(&existing).Error; err != nil {
		return outcomeSkipped, fmt.Errorf("update stream %q: %w", path, err)
	}
	return outcomeUpdated, nil
}

// upsertAccessList matches an access list by slug.
func upsertAccessList(tx *gorm.DB, in model.AccessList) (seedOutcome, error) {
	slug := strings.TrimSpace(in.Slug)
	if slug == "" {
		return outcomeSkipped, nil
	}
	// The controller schema defaults the fallback to deny.
	fallback := in.Fallback
	if fallback == "" {
		fallback = model.AccessFallbackDeny
	}
	desired := model.AccessList{
		Name:     in.Name,
		Slug:     slug,
		Rules:    cloneRules(in.Rules),
		Fallback: fallback,
	}
	var existing model.AccessList
	err := tx.Where("slug = ?", slug).First(&existing).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		if err := tx.Create(&desired).Error; err != nil {
			return outcomeSkipped, fmt.Errorf("create access list %q: %w", slug, err)
		}
		return outcomeCreated, nil
	}
	if err != nil {
		return outcomeSkipped, fmt.Errorf("find access list %q: %w", slug, err)
	}
	if existing.Name == desired.Name && existing.Fallback == desired.Fallback && sameRules(existing.Rules, desired.Rules) {
		return outcomeSkipped, nil
	}
	existing.Name = desired.Name
	existing.Rules = desired.Rules
	existing.Fallback = desired.Fallback
	if err := tx.Save(&existing).Error; err != nil {
		return outcomeSkipped, fmt.Errorf("update access list %q: %w", slug, err)
	}
	return outcomeUpdated, nil
}

// upsertUpstreamConfig matches an upstream config by socket.
func upsertUpstreamConfig(tx *gorm.DB, in model.UpstreamConfig) (seedOutcome, error) {
	socket := strings.TrimSpace(in.Socket)
	if socket == "" {
		return outcomeSkipped, nil
	}
	var existing model.UpstreamConfig
	err := tx.Where("socket = ?", socket).First(&existing).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		record := model.UpstreamConfig{Socket: socket, Enabled: in.Enabled}
		if err := tx.Create(&record).Error; err != nil {
			return outcomeSkipped, fmt.Errorf("create upstream config %q: %w", socket, err)
		}
		return outcomeCreated, nil
	}
	if err != nil {
		return outcomeSkipped, fmt.Errorf("find upstream config %q: %w", socket, err)
	}
	if existing.Enabled == in.Enabled {
		return outcomeSkipped, nil
	}
	existing.Enabled = in.Enabled
	if err := tx.Save(&existing).Error; err != nil {
		return outcomeSkipped, fmt.Errorf("update upstream config %q: %w", socket, err)
	}
	return outcomeUpdated, nil
}

// certMetadataFields lists the certificate columns db.seed may write. The
// resource column is deliberately absent, so seeding metadata can never
// overwrite material an issuance wrote on the node.
var certMetadataFields = []string{
	"Name", "Filename", "Domains",
	"SSLCertificatePath", "SSLCertificateKeyPath", "Fingerprint",
	"AutoCert", "ChallengeMethod", "Profile", "KeyType", "Status",
	"SyncNodeIds", "IssueNodeID",
}

// upsertCertificate matches certificate metadata by filename.
func upsertCertificate(tx *gorm.DB, in CertificateSeed) (seedOutcome, error) {
	filename := strings.TrimSpace(in.Filename)
	if filename == "" {
		return outcomeSkipped, nil
	}
	var existing model.Cert
	err := tx.Where("filename = ?", filename).First(&existing).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		record := model.Cert{
			Name:                  in.Name,
			Filename:              filename,
			Domains:               cloneStrings(in.Domains),
			SSLCertificatePath:    in.SSLCertificatePath,
			SSLCertificateKeyPath: in.SSLCertificateKeyPath,
			Fingerprint:           in.Fingerprint,
			AutoCert:              in.AutoCert,
			ChallengeMethod:       in.ChallengeMethod,
			Profile:               in.Profile,
			KeyType:               in.KeyType,
			Status:                in.Status,
			SyncNodeIds:           cloneUint64s(in.SyncNodeIDs),
			IssueNodeID:           in.IssueNodeID,
		}
		// Resource stays nil: db.seed never writes certificate material.
		if err := tx.Create(&record).Error; err != nil {
			return outcomeSkipped, fmt.Errorf("create certificate %q: %w", filename, err)
		}
		return outcomeCreated, nil
	}
	if err != nil {
		return outcomeSkipped, fmt.Errorf("find certificate %q: %w", filename, err)
	}
	if sameCertificate(existing, in) {
		return outcomeSkipped, nil
	}
	update := model.Cert{
		Name:                  in.Name,
		Filename:              filename,
		Domains:               cloneStrings(in.Domains),
		SSLCertificatePath:    in.SSLCertificatePath,
		SSLCertificateKeyPath: in.SSLCertificateKeyPath,
		Fingerprint:           in.Fingerprint,
		AutoCert:              in.AutoCert,
		ChallengeMethod:       in.ChallengeMethod,
		Profile:               in.Profile,
		KeyType:               in.KeyType,
		Status:                in.Status,
		SyncNodeIds:           cloneUint64s(in.SyncNodeIDs),
		IssueNodeID:           in.IssueNodeID,
	}
	if err := tx.Model(&existing).Select(certMetadataFields).Updates(&update).Error; err != nil {
		return outcomeSkipped, fmt.Errorf("update certificate %q: %w", filename, err)
	}
	return outcomeUpdated, nil
}

// namespaceRecord projects the seeded fields of a namespace and applies the
// controller schema defaults, so a record with unset optional fields creates
// and compares to the same values.
func namespaceRecord(in model.Namespace) model.Namespace {
	record := model.Namespace{
		Name:                in.Name,
		SyncNodeIds:         cloneUint64s(in.SyncNodeIds),
		OrderID:             in.OrderID,
		PostSyncAction:      in.PostSyncAction,
		UpstreamTestType:    in.UpstreamTestType,
		DeployMode:          in.DeployMode,
		SyncStrategy:        in.SyncStrategy,
		SyncIntervalMinutes: in.SyncIntervalMinutes,
	}
	if record.PostSyncAction == "" {
		record.PostSyncAction = model.PostSyncActionReloadNginx
	}
	if record.UpstreamTestType == "" {
		record.UpstreamTestType = model.UpstreamTestLocal
	}
	if record.DeployMode == "" {
		record.DeployMode = model.DeployModeLocal
	}
	if record.SyncStrategy == "" {
		record.SyncStrategy = model.SyncStrategyManual
	}
	if record.SyncIntervalMinutes <= 0 {
		record.SyncIntervalMinutes = model.DefaultSyncIntervalMinutes
	}
	return record
}

// sameNamespace compares the seeded namespace fields.
func sameNamespace(existing model.Namespace, in model.Namespace) bool {
	return existing.Name == in.Name &&
		sameUint64s(existing.SyncNodeIds, in.SyncNodeIds) &&
		existing.OrderID == in.OrderID &&
		existing.PostSyncAction == in.PostSyncAction &&
		existing.UpstreamTestType == in.UpstreamTestType &&
		existing.DeployMode == in.DeployMode &&
		existing.SyncStrategy == in.SyncStrategy &&
		existing.SyncIntervalMinutes == in.SyncIntervalMinutes
}

// sameSite compares the seeded site fields.
func sameSite(existing model.Site, in model.Site) bool {
	return existing.Path == in.Path &&
		existing.Description == in.Description &&
		existing.Advanced == in.Advanced &&
		existing.NamespaceID == in.NamespaceID &&
		sameUint64s(existing.SyncNodeIDs, in.SyncNodeIDs) &&
		existing.RemoteEnabled == in.RemoteEnabled &&
		existing.ManagedBy == in.ManagedBy
}

// sameStream compares the seeded stream fields.
func sameStream(existing model.Stream, in model.Stream) bool {
	return existing.Path == in.Path &&
		existing.Advanced == in.Advanced &&
		existing.NamespaceID == in.NamespaceID &&
		sameUint64s(existing.SyncNodeIDs, in.SyncNodeIDs) &&
		existing.RemoteEnabled == in.RemoteEnabled
}

// sameCertificate compares the seeded certificate metadata fields.
func sameCertificate(existing model.Cert, in CertificateSeed) bool {
	return existing.Name == in.Name &&
		existing.Filename == in.Filename &&
		sameStrings(existing.Domains, in.Domains) &&
		existing.SSLCertificatePath == in.SSLCertificatePath &&
		existing.SSLCertificateKeyPath == in.SSLCertificateKeyPath &&
		existing.Fingerprint == in.Fingerprint &&
		existing.AutoCert == in.AutoCert &&
		existing.ChallengeMethod == in.ChallengeMethod &&
		existing.Profile == in.Profile &&
		existing.KeyType == in.KeyType &&
		existing.Status == in.Status &&
		sameUint64s(existing.SyncNodeIds, in.SyncNodeIDs) &&
		existing.IssueNodeID == in.IssueNodeID
}

// sameRules compares two rule lists treating nil and empty as equal.
func sameRules(a, b []model.AccessRule) bool {
	if len(a) != len(b) {
		return false
	}
	for index := range a {
		if a[index] != b[index] {
			return false
		}
	}
	return true
}

// sameUint64s compares two uint64 lists treating nil and empty as equal.
func sameUint64s(a, b []uint64) bool {
	if len(a) != len(b) {
		return false
	}
	for index := range a {
		if a[index] != b[index] {
			return false
		}
	}
	return true
}

// sameStrings compares two string lists treating nil and empty as equal.
func sameStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for index := range a {
		if a[index] != b[index] {
			return false
		}
	}
	return true
}

// cloneUint64s copies a list so the payload can be released.
func cloneUint64s(values []uint64) []uint64 {
	if len(values) == 0 {
		return nil
	}
	return append([]uint64(nil), values...)
}

// cloneStrings copies a list so the payload can be released.
func cloneStrings(values []string) []string {
	if len(values) == 0 {
		return nil
	}
	return append([]string(nil), values...)
}

// cloneRules copies a rule list so the payload can be released.
func cloneRules(values []model.AccessRule) []model.AccessRule {
	if len(values) == 0 {
		return nil
	}
	return append([]model.AccessRule(nil), values...)
}

// upsertSiteConfig matches a site-check record by id. The controller ids are
// preserved because the site navigation, health-check and order routes address
// the record by id.
func upsertSiteConfig(tx *gorm.DB, in model.SiteConfig) (seedOutcome, error) {
	if in.ID == 0 {
		return outcomeSkipped, nil
	}
	var existing model.SiteConfig
	err := tx.Where("id = ?", in.ID).First(&existing).Error
	desired := in
	if errors.Is(err, gorm.ErrRecordNotFound) {
		desired.Model = model.Model{ID: in.ID}
		if err := tx.Create(&desired).Error; err != nil {
			return outcomeSkipped, fmt.Errorf("create site config %d: %w", in.ID, err)
		}
		return outcomeCreated, nil
	}
	if err != nil {
		return outcomeSkipped, fmt.Errorf("find site config %d: %w", in.ID, err)
	}
	if sameSiteConfig(existing, desired) {
		return outcomeSkipped, nil
	}
	existing.SiteKey = desired.SiteKey
	existing.SiteName = desired.SiteName
	existing.SiteID = desired.SiteID
	existing.SiteIndex = desired.SiteIndex
	existing.Host = desired.Host
	existing.Port = desired.Port
	existing.Scheme = desired.Scheme
	existing.DisplayURL = desired.DisplayURL
	existing.CustomOrder = desired.CustomOrder
	existing.HealthCheckEnabled = desired.HealthCheckEnabled
	existing.CheckInterval = desired.CheckInterval
	existing.Timeout = desired.Timeout
	existing.UserAgent = desired.UserAgent
	existing.MaxRedirects = desired.MaxRedirects
	existing.FollowRedirects = desired.FollowRedirects
	existing.CheckFavicon = desired.CheckFavicon
	existing.HealthCheckConfig = desired.HealthCheckConfig
	existing.HealthCheckAlert = desired.HealthCheckAlert
	if err := tx.Save(&existing).Error; err != nil {
		return outcomeSkipped, fmt.Errorf("update site config %d: %w", in.ID, err)
	}
	return outcomeUpdated, nil
}

// sameSiteConfig compares the mutable site-check fields, including the nested
// JSON configuration.
func sameSiteConfig(a, b model.SiteConfig) bool {
	return a.SiteKey == b.SiteKey &&
		a.SiteName == b.SiteName &&
		a.SiteID == b.SiteID &&
		a.SiteIndex == b.SiteIndex &&
		a.Host == b.Host &&
		a.Port == b.Port &&
		a.Scheme == b.Scheme &&
		a.DisplayURL == b.DisplayURL &&
		a.CustomOrder == b.CustomOrder &&
		a.HealthCheckEnabled == b.HealthCheckEnabled &&
		a.CheckInterval == b.CheckInterval &&
		a.Timeout == b.Timeout &&
		a.UserAgent == b.UserAgent &&
		a.MaxRedirects == b.MaxRedirects &&
		a.FollowRedirects == b.FollowRedirects &&
		a.CheckFavicon == b.CheckFavicon &&
		reflect.DeepEqual(a.HealthCheckConfig, b.HealthCheckConfig) &&
		reflect.DeepEqual(a.HealthCheckAlert, b.HealthCheckAlert)
}

// upsertSiteHealthAlertState matches a health-alert transition record by site
// key. The controller keeps the notification state; the node stores its copy so
// a relocated reader sees the same transition.
func upsertSiteHealthAlertState(tx *gorm.DB, in model.SiteHealthAlertState) (seedOutcome, error) {
	key := strings.TrimSpace(in.SiteKey)
	if key == "" {
		return outcomeSkipped, nil
	}
	var existing model.SiteHealthAlertState
	err := tx.Where("site_key = ?", key).First(&existing).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		record := in
		record.Model = model.Model{ID: in.ID}
		if err := tx.Create(&record).Error; err != nil {
			return outcomeSkipped, fmt.Errorf("create site health alert state %q: %w", key, err)
		}
		return outcomeCreated, nil
	}
	if err != nil {
		return outcomeSkipped, fmt.Errorf("find site health alert state %q: %w", key, err)
	}
	if existing.LastStatus == in.LastStatus &&
		existing.ConsecutiveFailures == in.ConsecutiveFailures &&
		existing.FailureNotified == in.FailureNotified &&
		sameTimePtr(existing.LastNotifiedAt, in.LastNotifiedAt) {
		return outcomeSkipped, nil
	}
	updates := map[string]any{
		"last_status":          in.LastStatus,
		"consecutive_failures": in.ConsecutiveFailures,
		"failure_notified":     in.FailureNotified,
		"last_notified_at":     in.LastNotifiedAt,
	}
	if err := tx.Model(&existing).Updates(updates).Error; err != nil {
		return outcomeSkipped, fmt.Errorf("update site health alert state %q: %w", key, err)
	}
	return outcomeUpdated, nil
}

func sameTimePtr(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.Equal(*b)
}
