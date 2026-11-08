// Package dnsstore exposes DNS domain records through the storage contract.
// Record and DDNS mutations stay in the dns module; this pilot covers reads.
package dnsstore

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"sync"

	certdns "github.com/0xJacky/Nginx-UI/internal/cert/dns"
	"github.com/0xJacky/Nginx-UI/internal/storage"
	"github.com/0xJacky/Nginx-UI/internal/storageapi"
	"github.com/0xJacky/Nginx-UI/model"
	"gorm.io/gorm"
)

// Collection is the DNS domain collection.
const Collection = storageapi.Collection("dns/domains")

const consumerName = "dns-module"

// ErrUnavailable reports that the provider was never enabled.
var ErrUnavailable = errors.New("DNS domain storage is unavailable")

// ErrDisabled reports that the dns module is disabled.
var ErrDisabled = errors.New("DNS domain storage is disabled")

// Provider is a read-only provider over dns_domains.
type Provider struct {
	db *gorm.DB
}

// NewProvider returns a provider over DNS domains and applies the domain
// migration.
func NewProvider(db *gorm.DB) (*Provider, error) {
	if db == nil {
		return nil, errors.New("database is required")
	}
	if err := db.AutoMigrate(&model.DnsDomain{}); err != nil {
		return nil, err
	}
	return &Provider{db: db}, nil
}

// NewProviderWithoutMigration returns a provider over a database the core has
// already migrated. The dns controller artifact opens the core database from
// its own process and must not run a migration, so it uses this entry point.
func NewProviderWithoutMigration(db *gorm.DB) (*Provider, error) {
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
	return []string{storageapi.OpGet, storageapi.OpList, storageapi.OpCount, storageapi.OpPut, storageapi.OpDelete}
}

type credentialEntry struct {
	Name         string `json:"name"`
	Provider     string `json:"provider"`
	ProviderCode string `json:"provider_code"`
}

type entry struct {
	Domain          string            `json:"domain"`
	Description     string            `json:"description"`
	DnsCredentialID uint64            `json:"dns_credential_id"`
	DDNSConfig      *model.DDNSConfig `json:"ddns_config,omitempty"`
	Credential      *credentialEntry  `json:"credential,omitempty"`
}

type secrets struct {
	Config *certdns.Config `json:"config,omitempty"`
}

func encode(domain *model.DnsDomain, withSecrets bool) (json.RawMessage, json.RawMessage, error) {
	item := entry{
		Domain: domain.Domain, Description: domain.Description,
		DnsCredentialID: domain.DnsCredentialID, DDNSConfig: domain.DDNSConfig,
	}
	if domain.DnsCredential != nil {
		item.Credential = &credentialEntry{
			Name: domain.DnsCredential.Name, Provider: domain.DnsCredential.Provider,
			ProviderCode: domain.DnsCredential.ProviderCode,
		}
	}
	data, err := json.Marshal(item)
	if err != nil {
		return nil, nil, err
	}
	if !withSecrets || domain.DnsCredential == nil || domain.DnsCredential.Config == nil {
		return data, nil, nil
	}
	secretData, err := json.Marshal(secrets{Config: domain.DnsCredential.Config})
	if err != nil {
		return nil, nil, err
	}
	return data, secretData, nil
}

func decode(record storageapi.Record, caller storageapi.Caller) (*model.DnsDomain, error) {
	var item entry
	if err := json.Unmarshal(record.Data, &item); err != nil {
		return nil, err
	}
	id, err := strconv.ParseUint(record.ID, 10, 64)
	if err != nil {
		return nil, err
	}
	domain := &model.DnsDomain{
		Domain: item.Domain, Description: item.Description,
		DnsCredentialID: item.DnsCredentialID, DDNSConfig: item.DDNSConfig,
	}
	domain.ID = id
	domain.Version = record.Version
	if item.Credential != nil {
		domain.DnsCredential = &model.DnsCredential{
			Name: item.Credential.Name, Provider: item.Credential.Provider,
			ProviderCode: item.Credential.ProviderCode,
		}
		domain.DnsCredential.ID = item.DnsCredentialID
	}
	if caller.Secrets && len(record.Secrets) > 0 {
		var secret secrets
		if err := json.Unmarshal(record.Secrets, &secret); err != nil {
			return nil, err
		}
		if domain.DnsCredential != nil {
			domain.DnsCredential.Config = secret.Config
		}
	}
	return domain, nil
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
	case storageapi.OpDelete:
		return p.delete(req)
	default:
		return fail(storageapi.CodeUnsupported, "operation "+req.Op+" is not supported"), nil
	}
}

func (p *Provider) get(caller storageapi.Caller, req storageapi.Request) (storageapi.Response, error) {
	id, err := strconv.ParseUint(req.ID, 10, 64)
	if err != nil {
		return fail(storageapi.CodeNotFound, "record not found"), nil
	}
	var domain model.DnsDomain
	if err := p.db.Preload("DnsCredential").First(&domain, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return fail(storageapi.CodeNotFound, "record not found"), nil
		}
		return fail(storageapi.CodeUnavailable, err.Error()), nil
	}
	data, secretData, err := encode(&domain, caller.Secrets)
	if err != nil {
		return fail(storageapi.CodeUnavailable, err.Error()), nil
	}
	return storageapi.Response{Record: &storageapi.Record{
		ID: strconv.FormatUint(domain.ID, 10), Collection: Collection, Version: domain.Version,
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
	var rows []model.DnsDomain
	if err := query.Preload("DnsCredential").Order("id ASC").Limit(limit + 1).Find(&rows).Error; err != nil {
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
	query := p.db.Model(&model.DnsDomain{})
	if len(where) == 0 {
		return query, nil
	}
	var filter Filters
	if err := json.Unmarshal(where, &filter); err != nil {
		return nil, err
	}
	if filter.DescriptionLike != "" {
		query = query.Where("description LIKE ?", "%"+filter.DescriptionLike+"%")
	}
	if len(filter.DomainTerms) > 0 {
		var group strings.Builder
		args := make([]any, 0, len(filter.DomainTerms))
		for index, term := range filter.DomainTerms {
			if index > 0 {
				group.WriteString(" OR ")
			}
			group.WriteString("domain LIKE ?")
			args = append(args, "%"+term+"%")
		}
		query = query.Where("("+group.String()+")", args...)
	}
	return query, nil
}

var domainColumns = []string{"domain", "description", "dns_credential_id", "ddns_config", "version"}

func (p *Provider) put(caller storageapi.Caller, req storageapi.Request) (storageapi.Response, error) {
	if len(req.Mutations) != 1 || req.Mutations[0].Record == nil {
		return fail(storageapi.CodeUnsupported, "put requires exactly one record"), nil
	}
	mutation := req.Mutations[0]
	var item entry
	if err := json.Unmarshal(mutation.Record.Data, &item); err != nil {
		return fail(storageapi.CodeUnsupported, "invalid domain payload"), nil
	}
	apply := func(domain *model.DnsDomain, version uint64) *model.DnsDomain {
		domain.Domain = item.Domain
		domain.Description = item.Description
		domain.DnsCredentialID = item.DnsCredentialID
		domain.DDNSConfig = item.DDNSConfig
		domain.Version = version
		return domain
	}

	if mutation.Record.ID == "" {
		if mutation.IfVersion != nil {
			return fail(storageapi.CodeUnsupported, "create does not take a version"), nil
		}
		domain := apply(&model.DnsDomain{}, 1)
		if err := p.db.Select("*").Create(domain).Error; err != nil {
			return fail(storageapi.CodeUnavailable, err.Error()), nil
		}
		data, secretData, err := encode(domain, false)
		if err != nil {
			return fail(storageapi.CodeUnavailable, err.Error()), nil
		}
		return storageapi.Response{Record: &storageapi.Record{
			ID: strconv.FormatUint(domain.ID, 10), Collection: Collection, Version: domain.Version,
			Data: data, Secrets: secretData,
		}}, nil
	}

	id, err := strconv.ParseUint(mutation.Record.ID, 10, 64)
	if err != nil {
		return fail(storageapi.CodeNotFound, "record not found"), nil
	}
	var current model.DnsDomain
	if err := p.db.First(&current, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return fail(storageapi.CodeNotFound, "record not found"), nil
		}
		return fail(storageapi.CodeUnavailable, err.Error()), nil
	}
	if mutation.IfVersion == nil || current.Version != *mutation.IfVersion {
		return fail(storageapi.CodeConflict, "stale version"), nil
	}
	update := apply(&model.DnsDomain{}, current.Version+1)
	if err := p.db.Model(&model.DnsDomain{}).Where("id = ?", current.ID).
		Select(domainColumns).Updates(update).Error; err != nil {
		return fail(storageapi.CodeUnavailable, err.Error()), nil
	}
	data, secretData, err := encode(update, false)
	if err != nil {
		return fail(storageapi.CodeUnavailable, err.Error()), nil
	}
	return storageapi.Response{Record: &storageapi.Record{
		ID: strconv.FormatUint(current.ID, 10), Collection: Collection, Version: update.Version,
		Data: data, Secrets: secretData,
	}}, nil
}

func (p *Provider) delete(req storageapi.Request) (storageapi.Response, error) {
	if len(req.Mutations) != 1 {
		return fail(storageapi.CodeUnsupported, "delete requires exactly one mutation"), nil
	}
	id, err := strconv.ParseUint(req.Mutations[0].ID, 10, 64)
	if err != nil {
		return fail(storageapi.CodeNotFound, "record not found"), nil
	}
	var domain model.DnsDomain
	if err := p.db.First(&domain, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return fail(storageapi.CodeNotFound, "record not found"), nil
		}
		return fail(storageapi.CodeUnavailable, err.Error()), nil
	}
	if guard := req.Mutations[0].IfVersion; guard != nil && domain.Version != *guard {
		return fail(storageapi.CodeConflict, "stale version"), nil
	}
	if err := p.db.Delete(&domain).Error; err != nil {
		return fail(storageapi.CodeUnavailable, err.Error()), nil
	}
	return storageapi.Response{}, nil
}

// DeleteDnsDomain removes one domain record through the contract.
func DeleteDnsDomain(ctx context.Context, id uint64) error {
	read, err := readClient()
	if err != nil {
		return err
	}
	return read.Delete(ctx, Collection, strconv.FormatUint(id, 10), nil)
}

// PutDnsDomain writes one domain record through the contract.
func PutDnsDomain(ctx context.Context, domain *model.DnsDomain) (*model.DnsDomain, error) {
	read, err := readClient()
	if err != nil {
		return nil, err
	}
	data, secretData, err := encode(domain, true)
	if err != nil {
		return nil, err
	}
	record := storageapi.Record{
		Collection: Collection, Version: domain.Version, Data: data, Secrets: secretData,
	}
	if domain.ID != 0 {
		record.ID = strconv.FormatUint(domain.ID, 10)
	}
	result, err := read.Put(ctx, record)
	if err != nil {
		return nil, err
	}
	return decode(result, storageapi.Caller{Secrets: true})
}

// UpdateDnsDomain applies mutate and writes the domain back; a version
// conflict is retried once.
func UpdateDnsDomain(ctx context.Context, id uint64, mutate func(*model.DnsDomain)) (*model.DnsDomain, error) {
	for attempt := 0; attempt < 2; attempt++ {
		domain, err := Get(ctx, id)
		if err != nil {
			return nil, err
		}
		mutate(domain)
		updated, err := PutDnsDomain(ctx, domain)
		if err == nil {
			return updated, nil
		}
		var storageErr *storageapi.Error
		if !errors.As(err, &storageErr) || storageErr.Code != storageapi.CodeConflict {
			return nil, err
		}
	}
	return nil, errors.New("domain update kept conflicting")
}

// Filters mirrors the domain list query parameters. DomainTerms already
// contains the Unicode and punycode spellings.
type Filters struct {
	DescriptionLike string   `json:"description_like,omitempty"`
	DomainTerms     []string `json:"domain_terms,omitempty"`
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
	return initialize(db, target, true)
}

// InitializeWithoutMigration registers the provider on a database the core has
// already migrated. The dns controller artifact opens the core database from
// its own process and must not run a migration, so it uses this entry point.
func InitializeWithoutMigration(db *gorm.DB, target *storage.Broker) error {
	return initialize(db, target, false)
}

// Bootstrap registers the DNS domain provider on the process broker during
// core startup. The DNS-01 challenge actions, the runtime-node fallback and
// the DDNS cron runner read the domain table even when the dns controller
// artifact is disabled or removed, so the core owns this bootstrap.
func Bootstrap() error {
	db := model.UseDB()
	if db == nil {
		return ErrUnavailable
	}
	return Initialize(db, storage.DefaultBroker())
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

// List returns one offset page of domains and the total count.
func List(ctx context.Context, page, pageSize int, filters Filters) ([]model.DnsDomain, int64, error) {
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
	if filters.DescriptionLike != "" || len(filters.DomainTerms) > 0 {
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
	items := make([]model.DnsDomain, 0, pageSize)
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
				domain, decodeErr := decode(record, storageapi.Caller{Secrets: true})
				if decodeErr != nil {
					return nil, 0, decodeErr
				}
				items = append(items, *domain)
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

// Get returns one domain with its credential.
func Get(ctx context.Context, id uint64) (*model.DnsDomain, error) {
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
