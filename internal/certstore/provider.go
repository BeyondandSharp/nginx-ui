// Package certstore exposes certificate records through the storage contract.
// This pilot covers reads; issuance, renewal and file writes stay in the
// existing services.
package certstore

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strconv"
	"sync"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/storage"
	"github.com/0xJacky/Nginx-UI/internal/storageapi"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/go-acme/lego/v5/certcrypto"
	"gorm.io/gorm"
)

// Collection is the certificate record collection.
const Collection = storageapi.Collection("cert-store/certificates")

const consumerName = "cert-store-module"

// ErrUnavailable reports that the provider was never enabled.
var ErrUnavailable = errors.New("certificate storage is unavailable")

// ErrDisabled reports that the certificate module is disabled.
var ErrDisabled = errors.New("certificate storage is disabled")

// Provider is a read-only provider over the certs table.
type Provider struct {
	db *gorm.DB
}

// NewProvider returns a provider over certificate records and makes sure the
// table matches the model.
func NewProvider(db *gorm.DB) (*Provider, error) {
	provider, err := newProvider(db)
	if err != nil {
		return nil, err
	}
	if err := db.AutoMigrate(&model.Cert{}); err != nil {
		return nil, err
	}
	return provider, nil
}

// NewProviderWithoutMigration returns a provider over a database the caller has
// already migrated. An artifact that shares the core database must not apply a
// schema change from its own process, so it uses this constructor.
func NewProviderWithoutMigration(db *gorm.DB) (*Provider, error) {
	return newProvider(db)
}

func newProvider(db *gorm.DB) (*Provider, error) {
	if db == nil {
		return nil, errors.New("database is required")
	}
	return &Provider{db: db}, nil
}

// Collections implements storageapi.Provider.
func (p *Provider) Collections() []storageapi.Collection {
	return []storageapi.Collection{Collection}
}

// Operations implements storageapi.Provider.
func (p *Provider) Operations() []string {
	return []string{storageapi.OpGet, storageapi.OpList, storageapi.OpCount, storageapi.OpPut}
}

type entry struct {
	Name                              string                      `json:"name"`
	Domains                           []string                    `json:"domains"`
	Filename                          string                      `json:"filename"`
	SSLCertificatePath                string                      `json:"ssl_certificate_path"`
	SSLCertificateKeyPath             string                      `json:"ssl_certificate_key_path"`
	Fingerprint                       string                      `json:"fingerprint"`
	AutoCert                          int                         `json:"auto_cert"`
	ChallengeMethod                   string                      `json:"challenge_method"`
	Profile                           string                      `json:"profile"`
	DnsCredentialID                   uint64                      `json:"dns_credential_id"`
	ACMEUserID                        uint64                      `json:"acme_user_id"`
	KeyType                           certcrypto.KeyType          `json:"key_type"`
	Log                               string                      `json:"log"`
	SyncNodeIds                       []uint64                    `json:"sync_node_ids"`
	IssueNodeID                       uint64                      `json:"issue_node_id"`
	MustStaple                        bool                        `json:"must_staple"`
	LegoDisableCNAMESupport           bool                        `json:"lego_disable_cname_support"`
	DisableAuthoritativeNSPropagation bool                        `json:"disable_authoritative_ns_propagation"`
	EnableCommonName                  bool                        `json:"enable_common_name"`
	RevokeOld                         bool                        `json:"revoke_old"`
	SelfSignedConfig                  *model.SelfSignedCertConfig `json:"self_signed_config,omitempty"`
	LastAutoRenewAt                   *int64                      `json:"last_auto_renew_at,omitempty"`
	LastAutoRenewError                string                      `json:"last_auto_renew_error,omitempty"`
	NextAutoRenewAt                   *int64                      `json:"next_auto_renew_at,omitempty"`
	LastRenewalInfoCheckAt            *int64                      `json:"last_renewal_info_check_at,omitempty"`
	AutoRenewScheduleFingerprint      string                      `json:"auto_renew_schedule_fingerprint,omitempty"`
	LastExpiryNotifyAt                *int64                      `json:"last_expiry_notify_at,omitempty"`
	LastExpiryNotifyNotAfter          *int64                      `json:"last_expiry_notify_not_after,omitempty"`
	LastExpiryNotifyStage             string                      `json:"last_expiry_notify_stage,omitempty"`
	LastDeploymentIssueHash           string                      `json:"last_deployment_issue_hash,omitempty"`
	LastDeploymentIssueNotifyAt       *int64                      `json:"last_deployment_issue_notify_at,omitempty"`
	Status                            string                      `json:"status"`
	LastError                         string                      `json:"last_error"`
	LastAttemptAt                     *int64                      `json:"last_attempt_at,omitempty"`
}

func unixPointer(value *time.Time) *int64 {
	if value == nil {
		return nil
	}
	unix := value.Unix()
	return &unix
}

func timePointer(value *int64) *time.Time {
	if value == nil {
		return nil
	}
	at := time.Unix(*value, 0)
	return &at
}

func encode(certModel *model.Cert, withSecrets bool) (json.RawMessage, json.RawMessage, error) {
	item := entry{
		Name: certModel.Name, Domains: certModel.Domains, Filename: certModel.Filename,
		SSLCertificatePath: certModel.SSLCertificatePath, SSLCertificateKeyPath: certModel.SSLCertificateKeyPath,
		Fingerprint: certModel.Fingerprint, AutoCert: certModel.AutoCert,
		ChallengeMethod: certModel.ChallengeMethod, Profile: certModel.Profile,
		DnsCredentialID: certModel.DnsCredentialID, ACMEUserID: certModel.ACMEUserID,
		KeyType: certModel.KeyType, Log: certModel.Log,
		SyncNodeIds: certModel.SyncNodeIds, IssueNodeID: certModel.IssueNodeID,
		MustStaple: certModel.MustStaple, LegoDisableCNAMESupport: certModel.LegoDisableCNAMESupport,
		DisableAuthoritativeNSPropagation: certModel.DisableAuthoritativeNSPropagation,
		EnableCommonName:                  certModel.EnableCommonName, RevokeOld: certModel.RevokeOld,
		SelfSignedConfig:             certModel.SelfSignedConfig,
		LastAutoRenewAt:              unixPointer(certModel.LastAutoRenewAt),
		LastAutoRenewError:           certModel.LastAutoRenewError,
		NextAutoRenewAt:              unixPointer(certModel.NextAutoRenewAt),
		LastRenewalInfoCheckAt:       unixPointer(certModel.LastRenewalInfoCheckAt),
		AutoRenewScheduleFingerprint: certModel.AutoRenewScheduleFingerprint,
		LastExpiryNotifyAt:           unixPointer(certModel.LastExpiryNotifyAt),
		LastExpiryNotifyNotAfter:     unixPointer(certModel.LastExpiryNotifyNotAfter),
		LastExpiryNotifyStage:        certModel.LastExpiryNotifyStage,
		LastDeploymentIssueHash:      certModel.LastDeploymentIssueHash,
		LastDeploymentIssueNotifyAt:  unixPointer(certModel.LastDeploymentIssueNotifyAt),
		Status:                       certModel.Status, LastError: certModel.LastError,
		LastAttemptAt: unixPointer(certModel.LastAttemptAt),
	}
	data, err := json.Marshal(item)
	if err != nil {
		return nil, nil, err
	}
	if !withSecrets || certModel.Resource == nil {
		return data, nil, nil
	}
	secretData, err := json.Marshal(certModel.Resource)
	if err != nil {
		return nil, nil, err
	}
	return data, secretData, nil
}

func decode(record storageapi.Record, caller storageapi.Caller) (*model.Cert, error) {
	var item entry
	if err := json.Unmarshal(record.Data, &item); err != nil {
		return nil, err
	}
	id, err := strconv.ParseUint(record.ID, 10, 64)
	if err != nil {
		return nil, err
	}
	certModel := &model.Cert{
		Name: item.Name, Domains: item.Domains, Filename: item.Filename,
		SSLCertificatePath: item.SSLCertificatePath, SSLCertificateKeyPath: item.SSLCertificateKeyPath,
		Fingerprint: item.Fingerprint, AutoCert: item.AutoCert,
		ChallengeMethod: item.ChallengeMethod, Profile: item.Profile,
		DnsCredentialID: item.DnsCredentialID, ACMEUserID: item.ACMEUserID,
		KeyType: item.KeyType, Log: item.Log,
		SyncNodeIds: item.SyncNodeIds, IssueNodeID: item.IssueNodeID,
		MustStaple: item.MustStaple, LegoDisableCNAMESupport: item.LegoDisableCNAMESupport,
		DisableAuthoritativeNSPropagation: item.DisableAuthoritativeNSPropagation,
		EnableCommonName:                  item.EnableCommonName, RevokeOld: item.RevokeOld,
		SelfSignedConfig:             item.SelfSignedConfig,
		LastAutoRenewAt:              timePointer(item.LastAutoRenewAt),
		LastAutoRenewError:           item.LastAutoRenewError,
		NextAutoRenewAt:              timePointer(item.NextAutoRenewAt),
		LastRenewalInfoCheckAt:       timePointer(item.LastRenewalInfoCheckAt),
		AutoRenewScheduleFingerprint: item.AutoRenewScheduleFingerprint,
		LastExpiryNotifyAt:           timePointer(item.LastExpiryNotifyAt),
		LastExpiryNotifyNotAfter:     timePointer(item.LastExpiryNotifyNotAfter),
		LastExpiryNotifyStage:        item.LastExpiryNotifyStage,
		LastDeploymentIssueHash:      item.LastDeploymentIssueHash,
		LastDeploymentIssueNotifyAt:  timePointer(item.LastDeploymentIssueNotifyAt),
		Status:                       item.Status, LastError: item.LastError,
		LastAttemptAt: timePointer(item.LastAttemptAt),
	}
	certModel.ID = id
	certModel.Version = record.Version
	if caller.Secrets && len(record.Secrets) > 0 {
		var resource model.CertificateResource
		if err := json.Unmarshal(record.Secrets, &resource); err != nil {
			return nil, err
		}
		certModel.Resource = &resource
	}
	return certModel, nil
}

// Serve implements storageapi.Provider.
func (p *Provider) Serve(_ context.Context, caller storageapi.Caller, req storageapi.Request) (storageapi.Response, error) {
	switch req.Op {
	case storageapi.OpGet:
		return p.get(caller, req)
	case storageapi.OpList:
		return p.list(caller, req)
	case storageapi.OpCount:
		return p.count(req)
	case storageapi.OpPut:
		return p.put(caller, req)
	default:
		return fail(storageapi.CodeUnsupported, "operation "+req.Op+" is not supported"), nil
	}
}

func (p *Provider) get(caller storageapi.Caller, req storageapi.Request) (storageapi.Response, error) {
	id, err := strconv.ParseUint(req.ID, 10, 64)
	if err != nil {
		return fail(storageapi.CodeNotFound, "record not found"), nil
	}
	var certModel model.Cert
	if err := p.db.First(&certModel, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return fail(storageapi.CodeNotFound, "record not found"), nil
		}
		return fail(storageapi.CodeUnavailable, err.Error()), nil
	}
	data, secretData, err := encode(&certModel, caller.Secrets)
	if err != nil {
		return fail(storageapi.CodeUnavailable, err.Error()), nil
	}
	return storageapi.Response{Record: &storageapi.Record{
		ID: strconv.FormatUint(certModel.ID, 10), Collection: Collection, Version: certModel.Version,
		Data: data, Secrets: secretData,
	}}, nil
}

func (p *Provider) list(caller storageapi.Caller, req storageapi.Request) (storageapi.Response, error) {
	if req.Query == nil {
		return fail(storageapi.CodeUnsupported, "list requires a query"), nil
	}
	query, err := p.filteredQuery(req.Query.Where)
	if err != nil {
		return fail(storageapi.CodeUnsupported, err.Error()), nil
	}
	if req.Query.Cursor != "" {
		cursor, err := base64.RawURLEncoding.DecodeString(req.Query.Cursor)
		if err != nil {
			return fail(storageapi.CodeUnsupported, "invalid cursor"), nil
		}
		id, err := strconv.ParseUint(string(cursor), 10, 64)
		if err != nil {
			return fail(storageapi.CodeUnsupported, "invalid cursor"), nil
		}
		query = query.Where("id > ?", id)
	}
	limit := storageapi.NormalizeLimit(req.Query.Limit)
	var rows []model.Cert
	if err := query.Order("id ASC").Limit(limit + 1).Find(&rows).Error; err != nil {
		return fail(storageapi.CodeUnavailable, err.Error()), nil
	}
	next := ""
	if len(rows) > limit {
		next = base64.RawURLEncoding.EncodeToString([]byte(strconv.FormatUint(rows[limit-1].ID, 10)))
		rows = rows[:limit]
	}
	records := make([]storageapi.Record, 0, len(rows))
	for _, row := range rows {
		data, secretData, err := encode(&row, caller.Secrets)
		if err != nil {
			return fail(storageapi.CodeUnavailable, err.Error()), nil
		}
		records = append(records, storageapi.Record{
			ID: strconv.FormatUint(row.ID, 10), Collection: Collection, Version: row.Version,
			Data: data, Secrets: secretData,
		})
	}
	return storageapi.Response{Records: records, Next: next}, nil
}

func (p *Provider) count(req storageapi.Request) (storageapi.Response, error) {
	if req.Query == nil {
		return fail(storageapi.CodeUnsupported, "count requires a query"), nil
	}
	query, err := p.filteredQuery(req.Query.Where)
	if err != nil {
		return fail(storageapi.CodeUnsupported, err.Error()), nil
	}
	var count int64
	if err := query.Count(&count).Error; err != nil {
		return fail(storageapi.CodeUnavailable, err.Error()), nil
	}
	return storageapi.Response{Count: count}, nil
}

func (p *Provider) filteredQuery(where json.RawMessage) (*gorm.DB, error) {
	query := p.db.Model(&model.Cert{})
	if len(where) == 0 {
		return query, nil
	}
	var filter Filters
	if err := json.Unmarshal(where, &filter); err != nil {
		return nil, err
	}
	if filter.NameLike != "" {
		query = query.Where("name LIKE ?", "%"+filter.NameLike+"%")
	}
	if filter.DomainLike != "" {
		query = query.Where("domains LIKE ?", "%"+filter.DomainLike+"%")
	}
	if filter.IDs != nil {
		if len(filter.IDs) == 0 {
			query = query.Where("1 = 0")
		} else {
			query = query.Where("id IN ?", filter.IDs)
		}
	}
	if filter.Filename != "" {
		query = query.Where("filename = ?", filter.Filename)
	}
	if len(filter.KeyTypes) > 0 {
		query = query.Where("key_type IN ?", filter.KeyTypes)
	}
	return query, nil
}

var certificateColumns = []string{
	"name", "domains", "filename", "ssl_certificate_path", "ssl_certificate_key_path",
	"fingerprint", "auto_cert", "challenge_method", "profile", "dns_credential_id",
	"acme_user_id", "key_type", "log", "sync_node_ids", "issue_node_id", "must_staple",
	"lego_disable_cname_support", "disable_authoritative_ns_propagation", "enable_common_name",
	"revoke_old", "self_signed_config", "last_auto_renew_at", "last_auto_renew_error",
	"next_auto_renew_at", "last_renewal_info_check_at", "auto_renew_schedule_fingerprint",
	"last_expiry_notify_at", "last_expiry_notify_not_after", "last_expiry_notify_stage",
	"last_deployment_issue_hash", "last_deployment_issue_notify_at", "status", "last_error",
	"last_attempt_at", "resource", "version",
}

func (p *Provider) put(caller storageapi.Caller, req storageapi.Request) (storageapi.Response, error) {
	if len(req.Mutations) != 1 || req.Mutations[0].Record == nil {
		return fail(storageapi.CodeUnsupported, "put requires exactly one record"), nil
	}
	mutation := req.Mutations[0]
	var item entry
	if err := json.Unmarshal(mutation.Record.Data, &item); err != nil {
		return fail(storageapi.CodeUnsupported, "invalid certificate payload"), nil
	}
	var resource *model.CertificateResource
	if len(mutation.Record.Secrets) > 0 {
		if !caller.Secrets {
			return fail(storageapi.CodeDenied, "certificate material requires the secrets permission"), nil
		}
		resource = &model.CertificateResource{}
		if err := json.Unmarshal(mutation.Record.Secrets, resource); err != nil {
			return fail(storageapi.CodeUnsupported, "invalid certificate material"), nil
		}
	}

	apply := func(certModel *model.Cert, version uint64) *model.Cert {
		certModel.Name = item.Name
		certModel.Domains = item.Domains
		certModel.Filename = item.Filename
		certModel.SSLCertificatePath = item.SSLCertificatePath
		certModel.SSLCertificateKeyPath = item.SSLCertificateKeyPath
		certModel.Fingerprint = item.Fingerprint
		certModel.AutoCert = item.AutoCert
		certModel.ChallengeMethod = item.ChallengeMethod
		certModel.Profile = item.Profile
		certModel.DnsCredentialID = item.DnsCredentialID
		certModel.ACMEUserID = item.ACMEUserID
		certModel.KeyType = item.KeyType
		certModel.Log = item.Log
		certModel.SyncNodeIds = item.SyncNodeIds
		certModel.IssueNodeID = item.IssueNodeID
		certModel.MustStaple = item.MustStaple
		certModel.LegoDisableCNAMESupport = item.LegoDisableCNAMESupport
		certModel.DisableAuthoritativeNSPropagation = item.DisableAuthoritativeNSPropagation
		certModel.EnableCommonName = item.EnableCommonName
		certModel.RevokeOld = item.RevokeOld
		certModel.SelfSignedConfig = item.SelfSignedConfig
		certModel.LastAutoRenewAt = timePointer(item.LastAutoRenewAt)
		certModel.LastAutoRenewError = item.LastAutoRenewError
		certModel.NextAutoRenewAt = timePointer(item.NextAutoRenewAt)
		certModel.LastRenewalInfoCheckAt = timePointer(item.LastRenewalInfoCheckAt)
		certModel.AutoRenewScheduleFingerprint = item.AutoRenewScheduleFingerprint
		certModel.LastExpiryNotifyAt = timePointer(item.LastExpiryNotifyAt)
		certModel.LastExpiryNotifyNotAfter = timePointer(item.LastExpiryNotifyNotAfter)
		certModel.LastExpiryNotifyStage = item.LastExpiryNotifyStage
		certModel.LastDeploymentIssueHash = item.LastDeploymentIssueHash
		certModel.LastDeploymentIssueNotifyAt = timePointer(item.LastDeploymentIssueNotifyAt)
		certModel.Status = item.Status
		certModel.LastError = item.LastError
		certModel.LastAttemptAt = timePointer(item.LastAttemptAt)
		certModel.Version = version
		if resource != nil {
			certModel.Resource = resource
		}
		return certModel
	}

	if mutation.Record.ID == "" {
		if mutation.IfVersion != nil {
			return fail(storageapi.CodeUnsupported, "create does not take a version"), nil
		}
		certModel := apply(&model.Cert{}, 1)
		if err := p.db.Select("*").Create(certModel).Error; err != nil {
			return fail(storageapi.CodeUnavailable, err.Error()), nil
		}
		data, secretData, err := encode(certModel, caller.Secrets)
		if err != nil {
			return fail(storageapi.CodeUnavailable, err.Error()), nil
		}
		return storageapi.Response{Record: &storageapi.Record{
			ID: strconv.FormatUint(certModel.ID, 10), Collection: Collection, Version: certModel.Version,
			Data: data, Secrets: secretData,
		}}, nil
	}

	id, err := strconv.ParseUint(mutation.Record.ID, 10, 64)
	if err != nil {
		return fail(storageapi.CodeNotFound, "record not found"), nil
	}
	var current model.Cert
	if err := p.db.First(&current, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return fail(storageapi.CodeNotFound, "record not found"), nil
		}
		return fail(storageapi.CodeUnavailable, err.Error()), nil
	}
	if mutation.IfVersion == nil || current.Version != *mutation.IfVersion {
		return fail(storageapi.CodeConflict, "stale version"), nil
	}
	update := apply(&model.Cert{}, current.Version+1)
	if resource == nil {
		update.Resource = current.Resource
	}
	if err := p.db.Model(&model.Cert{}).Where("id = ?", current.ID).
		Select(certificateColumns).Updates(update).Error; err != nil {
		return fail(storageapi.CodeUnavailable, err.Error()), nil
	}
	data, secretData, err := encode(update, caller.Secrets)
	if err != nil {
		return fail(storageapi.CodeUnavailable, err.Error()), nil
	}
	return storageapi.Response{Record: &storageapi.Record{
		ID: strconv.FormatUint(current.ID, 10), Collection: Collection, Version: update.Version,
		Data: data, Secrets: secretData,
	}}, nil
}

// PutCertificate writes one certificate record through the contract.
func PutCertificate(ctx context.Context, certModel *model.Cert) (*model.Cert, error) {
	read, err := readClient()
	if err != nil {
		return nil, err
	}
	data, secretData, err := encode(certModel, true)
	if err != nil {
		return nil, err
	}
	record := storageapi.Record{
		Collection: Collection, Version: certModel.Version, Data: data, Secrets: secretData,
	}
	if certModel.ID != 0 {
		record.ID = strconv.FormatUint(certModel.ID, 10)
	}
	result, err := read.Put(ctx, record)
	if err != nil {
		return nil, err
	}
	return decode(result, storageapi.Caller{Secrets: true})
}

// UpdateCertificate reads the current record, applies mutate and writes it
// back; a version conflict is retried once with fresh data.
func UpdateCertificate(ctx context.Context, id uint64, mutate func(*model.Cert)) (*model.Cert, error) {
	for attempt := 0; attempt < 2; attempt++ {
		certModel, err := Get(ctx, id)
		if err != nil {
			return nil, err
		}
		mutate(certModel)
		updated, err := PutCertificate(ctx, certModel)
		if err == nil {
			return updated, nil
		}
		var storageErr *storageapi.Error
		if !errors.As(err, &storageErr) || storageErr.Code != storageapi.CodeConflict {
			return nil, err
		}
	}
	return nil, errors.New("certificate update kept conflicting")
}

// Filters mirrors the certificate list query parameters.
type Filters struct {
	NameLike   string   `json:"name_like,omitempty"`
	DomainLike string   `json:"domain_like,omitempty"`
	IDs        []uint64 `json:"ids,omitempty"`
	Filename   string   `json:"filename,omitempty"`
	KeyTypes   []string `json:"key_types,omitempty"`
}

var (
	stateMu  sync.Mutex
	client   storageapi.Store
	provider *Provider
	broker   *storage.Broker
	disabled bool
)

// Bootstrap registers the certificate provider on the process broker during
// core startup. The certificate record service is core-owned, so acme issuance
// keeps working when the cert-store management module is disabled or removed.
func Bootstrap() error {
	db := model.UseDB()
	if db == nil {
		return ErrUnavailable
	}
	return Initialize(db, storage.DefaultBroker())
}

// Initialize registers the provider and installs the read client.
func Initialize(db *gorm.DB, target *storage.Broker) error {
	return initialize(db, target, true)
}

// InitializeWithoutMigration registers the provider on a database the core has
// already migrated. The cert-store artifact opens the core database from its
// own process and must not run a migration, so it uses this entry point.
func InitializeWithoutMigration(db *gorm.DB, target *storage.Broker) error {
	return initialize(db, target, false)
}

func initialize(db *gorm.DB, target *storage.Broker, migrate bool) error {
	stateMu.Lock()
	defer stateMu.Unlock()
	if provider != nil && broker == target && client != nil {
		return nil
	}
	if provider != nil && broker != nil {
		broker.Unregister(provider)
	}
	var instance *Provider
	var err error
	if migrate {
		instance, err = NewProvider(db)
	} else {
		instance, err = NewProviderWithoutMigration(db)
	}
	if err != nil {
		return err
	}
	if err := target.Register(instance); err != nil {
		return err
	}
	target.Grant(consumerName, Collection)
	target.GrantSecrets(consumerName)
	readClient, err := target.Client(consumerName, nil)
	if err != nil {
		return err
	}
	provider = instance
	broker = target
	client = readClient
	disabled = false
	return nil
}

// Disable unregisters the provider.
func Disable() {
	stateMu.Lock()
	defer stateMu.Unlock()
	if provider != nil && broker != nil {
		broker.Unregister(provider)
	}
	provider = nil
	client = nil
	disabled = true
}

func readClient() (storageapi.Store, error) {
	stateMu.Lock()
	defer stateMu.Unlock()
	if client != nil {
		return client, nil
	}
	if disabled {
		return nil, ErrDisabled
	}
	return nil, ErrUnavailable
}

// List returns one offset page of certificate records and the total count.
func List(ctx context.Context, page, pageSize int, filters Filters) ([]model.Cert, int64, error) {
	if page < 1 {
		page = 1
	}
	if pageSize <= 0 {
		pageSize = 20
	}
	read, err := readClient()
	if err != nil {
		return nil, 0, err
	}
	query := storageapi.Query{Collection: Collection}
	if filters.NameLike != "" || filters.DomainLike != "" || filters.IDs != nil {
		where, err := json.Marshal(filters)
		if err != nil {
			return nil, 0, err
		}
		query.Where = where
	}
	total, err := read.Count(ctx, query)
	if err != nil {
		return nil, 0, err
	}
	skip := (page - 1) * pageSize
	fetched := 0
	cursor := ""
	items := make([]model.Cert, 0, pageSize)
	for len(items) < pageSize {
		pageQuery := query
		pageQuery.Cursor = cursor
		pageQuery.Limit = pageSize
		result, err := read.List(ctx, pageQuery)
		if err != nil {
			return nil, 0, err
		}
		if len(result.Records) == 0 {
			break
		}
		for _, record := range result.Records {
			if fetched >= skip && len(items) < pageSize {
				certModel, decodeErr := decode(record, storageapi.Caller{Secrets: true})
				if decodeErr != nil {
					return nil, 0, decodeErr
				}
				items = append(items, *certModel)
			}
			fetched++
		}
		if result.Next == "" {
			break
		}
		cursor = result.Next
	}
	return items, total, nil
}

// FindCertificate returns the first record matching a filename and key type
// aliases, or nil when none exists.
func FindCertificate(ctx context.Context, filename string, keyTypes []string) (*model.Cert, error) {
	read, err := readClient()
	if err != nil {
		return nil, err
	}
	where, err := json.Marshal(Filters{Filename: filename, KeyTypes: keyTypes})
	if err != nil {
		return nil, err
	}
	page, err := read.List(ctx, storageapi.Query{Collection: Collection, Where: where, Limit: 1})
	if err != nil {
		return nil, err
	}
	if len(page.Records) == 0 {
		return nil, nil
	}
	return decode(page.Records[0], storageapi.Caller{Secrets: true})
}

// Get returns one certificate record.
func Get(ctx context.Context, id uint64) (*model.Cert, error) {
	read, err := readClient()
	if err != nil {
		return nil, err
	}
	record, err := read.Get(ctx, Collection, strconv.FormatUint(id, 10))
	if err != nil {
		return nil, err
	}
	return decode(record, storageapi.Caller{Secrets: true})
}

func fail(code, message string) storageapi.Response {
	return storageapi.Response{Error: &storageapi.Error{Code: code, Message: message}}
}
