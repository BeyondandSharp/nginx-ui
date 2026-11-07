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

// NewProvider returns a provider over certificate records.
func NewProvider(db *gorm.DB) (*Provider, error) {
	if db == nil {
		return nil, errors.New("database is required")
	}
	if err := db.AutoMigrate(&model.Cert{}); err != nil {
		return nil, err
	}
	return &Provider{db: db}, nil
}

// Collections implements storageapi.Provider.
func (p *Provider) Collections() []storageapi.Collection {
	return []storageapi.Collection{Collection}
}

// Operations implements storageapi.Provider.
func (p *Provider) Operations() []string {
	return []string{storageapi.OpGet, storageapi.OpList, storageapi.OpCount}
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
	SyncNodeIds                       []uint64                    `json:"sync_node_ids"`
	IssueNodeID                       uint64                      `json:"issue_node_id"`
	MustStaple                        bool                        `json:"must_staple"`
	LegoDisableCNAMESupport           bool                        `json:"lego_disable_cname_support"`
	DisableAuthoritativeNSPropagation bool                        `json:"disable_authoritative_ns_propagation"`
	EnableCommonName                  bool                        `json:"enable_common_name"`
	RevokeOld                         bool                        `json:"revoke_old"`
	SelfSignedConfig                  *model.SelfSignedCertConfig `json:"self_signed_config,omitempty"`
	Status                            string                      `json:"status"`
	LastError                         string                      `json:"last_error"`
	LastAttemptAt                     *int64                      `json:"last_attempt_at,omitempty"`
}

func encode(certModel *model.Cert, withSecrets bool) (json.RawMessage, json.RawMessage, error) {
	item := entry{
		Name: certModel.Name, Domains: certModel.Domains, Filename: certModel.Filename,
		SSLCertificatePath: certModel.SSLCertificatePath, SSLCertificateKeyPath: certModel.SSLCertificateKeyPath,
		Fingerprint: certModel.Fingerprint, AutoCert: certModel.AutoCert,
		ChallengeMethod: certModel.ChallengeMethod, Profile: certModel.Profile,
		DnsCredentialID: certModel.DnsCredentialID, ACMEUserID: certModel.ACMEUserID,
		KeyType: certModel.KeyType, SyncNodeIds: certModel.SyncNodeIds, IssueNodeID: certModel.IssueNodeID,
		MustStaple: certModel.MustStaple, LegoDisableCNAMESupport: certModel.LegoDisableCNAMESupport,
		DisableAuthoritativeNSPropagation: certModel.DisableAuthoritativeNSPropagation,
		EnableCommonName:                  certModel.EnableCommonName, RevokeOld: certModel.RevokeOld,
		SelfSignedConfig: certModel.SelfSignedConfig, Status: certModel.Status, LastError: certModel.LastError,
	}
	if certModel.LastAttemptAt != nil {
		unix := certModel.LastAttemptAt.Unix()
		item.LastAttemptAt = &unix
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
		KeyType: item.KeyType, SyncNodeIds: item.SyncNodeIds, IssueNodeID: item.IssueNodeID,
		MustStaple: item.MustStaple, LegoDisableCNAMESupport: item.LegoDisableCNAMESupport,
		DisableAuthoritativeNSPropagation: item.DisableAuthoritativeNSPropagation,
		EnableCommonName:                  item.EnableCommonName, RevokeOld: item.RevokeOld,
		SelfSignedConfig: item.SelfSignedConfig, Status: item.Status, LastError: item.LastError,
	}
	certModel.ID = id
	if item.LastAttemptAt != nil {
		value := timeFromUnix(*item.LastAttemptAt)
		certModel.LastAttemptAt = &value
	}
	if caller.Secrets && len(record.Secrets) > 0 {
		var resource model.CertificateResource
		if err := json.Unmarshal(record.Secrets, &resource); err != nil {
			return nil, err
		}
		certModel.Resource = &resource
	}
	return certModel, nil
}

func timeFromUnix(value int64) (result time.Time) {
	return time.Unix(value, 0)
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
		ID: strconv.FormatUint(certModel.ID, 10), Collection: Collection, Version: 1,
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
			ID: strconv.FormatUint(row.ID, 10), Collection: Collection, Version: 1,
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
	return query, nil
}

// Filters mirrors the certificate list query parameters.
type Filters struct {
	NameLike   string   `json:"name_like,omitempty"`
	DomainLike string   `json:"domain_like,omitempty"`
	IDs        []uint64 `json:"ids,omitempty"`
}

var (
	stateMu  sync.Mutex
	client   storageapi.Store
	provider *Provider
	broker   *storage.Broker
	disabled bool
)

// Initialize registers the provider and installs the read client.
func Initialize(db *gorm.DB, target *storage.Broker) error {
	stateMu.Lock()
	defer stateMu.Unlock()
	if provider != nil && broker == target && client != nil {
		return nil
	}
	if provider != nil && broker != nil {
		broker.Unregister(provider)
	}
	instance, err := NewProvider(db)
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
