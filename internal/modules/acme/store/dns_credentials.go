package acmestore

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strconv"
	"sync"

	certdns "github.com/0xJacky/Nginx-UI/internal/cert/dns"
	"github.com/0xJacky/Nginx-UI/internal/storage"
	"github.com/0xJacky/Nginx-UI/internal/storageapi"
	"github.com/0xJacky/Nginx-UI/model"
	"gorm.io/gorm"
)

// DnsCredentialCollection is the DNS provider credential collection.
const DnsCredentialCollection = storageapi.Collection("acme/dns_credentials")

const dnsConsumerName = "acme-dns-credentials"

// DnsCredentialProvider is a read-only provider over dns_credentials.
type DnsCredentialProvider struct {
	db *gorm.DB
}

// NewDnsCredentialProvider returns a provider over DNS credentials.
func NewDnsCredentialProvider(db *gorm.DB) (*DnsCredentialProvider, error) {
	provider, err := NewDnsCredentialProviderWithoutMigration(db)
	if err != nil {
		return nil, err
	}
	if err := db.AutoMigrate(&model.DnsCredential{}); err != nil {
		return nil, err
	}
	return provider, nil
}

// NewDnsCredentialProviderWithoutMigration returns a provider over a database
// the caller has already migrated. An artifact that shares the core database
// must not apply a schema change from its own process, so it uses this
// constructor.
func NewDnsCredentialProviderWithoutMigration(db *gorm.DB) (*DnsCredentialProvider, error) {
	if db == nil {
		return nil, errors.New("database is required")
	}
	return &DnsCredentialProvider{db: db}, nil
}

// Collections implements storageapi.Provider.
func (p *DnsCredentialProvider) Collections() []storageapi.Collection {
	return []storageapi.Collection{DnsCredentialCollection}
}

// Operations implements storageapi.Provider.
func (p *DnsCredentialProvider) Operations() []string {
	return []string{storageapi.OpGet, storageapi.OpList, storageapi.OpCount}
}

type dnsCredentialEntry struct {
	Name         string `json:"name"`
	Provider     string `json:"provider"`
	ProviderCode string `json:"provider_code"`
}

func encodeDnsCredential(credential *model.DnsCredential, withSecrets bool) (json.RawMessage, json.RawMessage, error) {
	data, err := json.Marshal(dnsCredentialEntry{
		Name: credential.Name, Provider: credential.Provider, ProviderCode: credential.ProviderCode,
	})
	if err != nil {
		return nil, nil, err
	}
	if !withSecrets || credential.Config == nil {
		return data, nil, nil
	}
	secretData, err := json.Marshal(credential.Config)
	if err != nil {
		return nil, nil, err
	}
	return data, secretData, nil
}

func decodeDnsCredential(record storageapi.Record, caller storageapi.Caller) (*model.DnsCredential, error) {
	var item dnsCredentialEntry
	if err := json.Unmarshal(record.Data, &item); err != nil {
		return nil, err
	}
	id, err := strconv.ParseUint(record.ID, 10, 64)
	if err != nil {
		return nil, err
	}
	credential := &model.DnsCredential{
		Name: item.Name, Provider: item.Provider, ProviderCode: item.ProviderCode,
	}
	credential.ID = id
	if caller.Secrets && len(record.Secrets) > 0 {
		var config certdns.Config
		if err := json.Unmarshal(record.Secrets, &config); err != nil {
			return nil, err
		}
		credential.Config = &config
	}
	return credential, nil
}

// Serve implements storageapi.Provider.
func (p *DnsCredentialProvider) Serve(_ context.Context, caller storageapi.Caller, req storageapi.Request) (storageapi.Response, error) {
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

func (p *DnsCredentialProvider) get(caller storageapi.Caller, req storageapi.Request) (storageapi.Response, error) {
	id, err := strconv.ParseUint(req.ID, 10, 64)
	if err != nil {
		return fail(storageapi.CodeNotFound, "record not found"), nil
	}
	var credential model.DnsCredential
	if err := p.db.First(&credential, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return fail(storageapi.CodeNotFound, "record not found"), nil
		}
		return fail(storageapi.CodeUnavailable, err.Error()), nil
	}
	data, secretData, err := encodeDnsCredential(&credential, caller.Secrets)
	if err != nil {
		return fail(storageapi.CodeUnavailable, err.Error()), nil
	}
	return storageapi.Response{Record: &storageapi.Record{
		ID: strconv.FormatUint(credential.ID, 10), Collection: DnsCredentialCollection, Version: 1,
		Data: data, Secrets: secretData,
	}}, nil
}

func (p *DnsCredentialProvider) list(caller storageapi.Caller, req storageapi.Request) (storageapi.Response, error) {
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
	var rows []model.DnsCredential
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
		data, secretData, err := encodeDnsCredential(&row, caller.Secrets)
		if err != nil {
			return fail(storageapi.CodeUnavailable, err.Error()), nil
		}
		records = append(records, storageapi.Record{
			ID: strconv.FormatUint(row.ID, 10), Collection: DnsCredentialCollection, Version: 1,
			Data: data, Secrets: secretData,
		})
	}
	return storageapi.Response{Records: records, Next: next}, nil
}

func (p *DnsCredentialProvider) count(req storageapi.Request) (storageapi.Response, error) {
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

func (p *DnsCredentialProvider) filteredQuery(where json.RawMessage) (*gorm.DB, error) {
	query := p.db.Model(&model.DnsCredential{})
	if len(where) == 0 {
		return query, nil
	}
	var filter DnsCredentialFilters
	if err := json.Unmarshal(where, &filter); err != nil {
		return nil, err
	}
	if filter.NameLike != "" {
		query = query.Where("name LIKE ?", "%"+filter.NameLike+"%")
	}
	if filter.Provider != "" {
		query = query.Where("provider = ?", filter.Provider)
	}
	if filter.ProviderCode != "" {
		query = query.Where("provider_code = ?", filter.ProviderCode)
	}
	return query, nil
}

// DnsCredentialFilters mirrors the credential list query parameters.
type DnsCredentialFilters struct {
	NameLike     string `json:"name_like,omitempty"`
	Provider     string `json:"provider,omitempty"`
	ProviderCode string `json:"provider_code,omitempty"`
}

var (
	dnsStateMu  sync.Mutex
	dnsClient   storageapi.Store
	dnsProvider *DnsCredentialProvider
	dnsBroker   *storage.Broker
	dnsDisabled bool
)

// InitializeDnsCredentials registers the provider and installs the read client.
func InitializeDnsCredentials(db *gorm.DB, target *storage.Broker) error {
	return initializeDnsCredentials(db, target, true)
}

// InitializeDnsCredentialsWithoutMigration registers the provider on a database
// the core has already migrated. The acme controller artifact opens the core
// database from its own process and must not run a migration, so it uses this
// entry point.
func InitializeDnsCredentialsWithoutMigration(db *gorm.DB, target *storage.Broker) error {
	return initializeDnsCredentials(db, target, false)
}

func initializeDnsCredentials(db *gorm.DB, target *storage.Broker, migrate bool) error {
	dnsStateMu.Lock()
	defer dnsStateMu.Unlock()
	if dnsProvider != nil && dnsBroker == target && dnsClient != nil {
		return nil
	}
	if dnsProvider != nil && dnsBroker != nil {
		dnsBroker.Unregister(dnsProvider)
	}
	var instance *DnsCredentialProvider
	var err error
	if migrate {
		instance, err = NewDnsCredentialProvider(db)
	} else {
		instance, err = NewDnsCredentialProviderWithoutMigration(db)
	}
	if err != nil {
		return err
	}
	if err := target.Register(instance); err != nil {
		return err
	}
	target.Grant(dnsConsumerName, DnsCredentialCollection)
	target.GrantSecrets(dnsConsumerName)
	readClient, err := target.Client(dnsConsumerName, nil)
	if err != nil {
		return err
	}
	dnsProvider = instance
	dnsBroker = target
	dnsClient = readClient
	dnsDisabled = false
	return nil
}

// DisableDnsCredentials unregisters the provider.
func DisableDnsCredentials() {
	dnsStateMu.Lock()
	defer dnsStateMu.Unlock()
	if dnsProvider != nil && dnsBroker != nil {
		dnsBroker.Unregister(dnsProvider)
	}
	dnsProvider = nil
	dnsClient = nil
	dnsDisabled = true
}

func dnsReadClient() (storageapi.Store, error) {
	dnsStateMu.Lock()
	defer dnsStateMu.Unlock()
	if dnsClient != nil {
		return dnsClient, nil
	}
	if dnsDisabled {
		return nil, ErrDisabled
	}
	return nil, ErrUnavailable
}

// ListDnsCredentials returns one offset page of credentials and the total.
func ListDnsCredentials(ctx context.Context, page, pageSize int, filters DnsCredentialFilters) ([]model.DnsCredential, int64, error) {
	if page < 1 {
		page = 1
	}
	if pageSize <= 0 {
		pageSize = 20
	}
	read, err := dnsReadClient()
	if err != nil {
		return nil, 0, err
	}
	query := storageapi.Query{Collection: DnsCredentialCollection}
	if filters.NameLike != "" || filters.Provider != "" || filters.ProviderCode != "" {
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
	items := make([]model.DnsCredential, 0, pageSize)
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
				credential, decodeErr := decodeDnsCredential(record, storageapi.Caller{Secrets: true})
				if decodeErr != nil {
					return nil, 0, decodeErr
				}
				items = append(items, *credential)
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

// GetDnsCredential returns one credential.
func GetDnsCredential(ctx context.Context, id uint64) (*model.DnsCredential, error) {
	read, err := dnsReadClient()
	if err != nil {
		return nil, err
	}
	record, err := read.Get(ctx, DnsCredentialCollection, strconv.FormatUint(id, 10))
	if err != nil {
		return nil, err
	}
	return decodeDnsCredential(record, storageapi.Caller{Secrets: true})
}
