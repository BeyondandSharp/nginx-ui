// Package acmestore exposes ACME account records through the storage contract.
// Registration and rotation stay in the acme module; this pilot covers reads.
package acmestore

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/big"
	"strconv"
	"sync"

	"github.com/0xJacky/Nginx-UI/internal/storage"
	"github.com/0xJacky/Nginx-UI/internal/storageapi"
	"github.com/0xJacky/Nginx-UI/model"
	"gorm.io/gorm"
)

// Collection is the ACME account collection.
const Collection = storageapi.Collection("acme/accounts")

const consumerName = "acme-module"

// ErrUnavailable reports that the provider was never enabled.
var ErrUnavailable = errors.New("ACME account storage is unavailable")

// ErrDisabled reports that the acme module is disabled.
var ErrDisabled = errors.New("ACME account storage is disabled")

// Provider is a read-only provider over acme_users.
type Provider struct {
	db *gorm.DB
}

// NewProvider returns a provider over ACME accounts.
func NewProvider(db *gorm.DB) (*Provider, error) {
	provider, err := NewProviderWithoutMigration(db)
	if err != nil {
		return nil, err
	}
	if err := db.AutoMigrate(&model.AcmeUser{}); err != nil {
		return nil, err
	}
	return provider, nil
}

// NewProviderWithoutMigration returns a provider over a database the caller has
// already migrated. An artifact that shares the core database must not apply a
// schema change from its own process, so it uses this constructor.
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
	return []string{storageapi.OpGet, storageapi.OpList, storageapi.OpCount}
}

type entry struct {
	Name              string                 `json:"name"`
	Email             string                 `json:"email"`
	CADir             string                 `json:"ca_dir"`
	Registration      model.AcmeRegistration `json:"registration"`
	Proxy             string                 `json:"proxy"`
	RegisterOnStartup bool                   `json:"register_on_startup"`
	EABKeyID          string                 `json:"eab_key_id,omitempty"`
}

type secrets struct {
	X          string `json:"x,omitempty"`
	Y          string `json:"y,omitempty"`
	D          string `json:"d,omitempty"`
	EABHMACKey string `json:"eab_hmac_key,omitempty"`
}

func encode(user *model.AcmeUser, withSecrets bool) (json.RawMessage, json.RawMessage, error) {
	data, err := json.Marshal(entry{
		Name: user.Name, Email: user.Email, CADir: user.CADir, Registration: user.Registration,
		Proxy: user.Proxy, RegisterOnStartup: user.RegisterOnStartup, EABKeyID: user.EABKeyID,
	})
	if err != nil {
		return nil, nil, err
	}
	if !withSecrets || (user.Key.D == nil && user.EABHMACKey == "") {
		return data, nil, nil
	}
	secretData := secrets{EABHMACKey: user.EABHMACKey}
	if user.Key.X != nil {
		secretData.X = user.Key.X.String()
	}
	if user.Key.Y != nil {
		secretData.Y = user.Key.Y.String()
	}
	if user.Key.D != nil {
		secretData.D = user.Key.D.String()
	}
	encoded, err := json.Marshal(secretData)
	if err != nil {
		return nil, nil, err
	}
	return data, encoded, nil
}

func decode(record storageapi.Record, caller storageapi.Caller) (*model.AcmeUser, error) {
	var item entry
	if err := json.Unmarshal(record.Data, &item); err != nil {
		return nil, err
	}
	id, err := strconv.ParseUint(record.ID, 10, 64)
	if err != nil {
		return nil, err
	}
	user := &model.AcmeUser{
		Name: item.Name, Email: item.Email, CADir: item.CADir, Registration: item.Registration,
		Proxy: item.Proxy, RegisterOnStartup: item.RegisterOnStartup, EABKeyID: item.EABKeyID,
	}
	user.ID = id
	if caller.Secrets && len(record.Secrets) > 0 {
		var secret secrets
		if err := json.Unmarshal(record.Secrets, &secret); err != nil {
			return nil, err
		}
		user.EABHMACKey = secret.EABHMACKey
		if secret.X != "" {
			user.Key = model.PrivateKey{X: parseBigInt(secret.X), Y: parseBigInt(secret.Y), D: parseBigInt(secret.D)}
		}
	}
	return user, nil
}

func parseBigInt(value string) *big.Int {
	if value == "" {
		return nil
	}
	parsed, ok := new(big.Int).SetString(value, 10)
	if !ok {
		return nil
	}
	return parsed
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
	var user model.AcmeUser
	if err := p.db.First(&user, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return fail(storageapi.CodeNotFound, "record not found"), nil
		}
		return fail(storageapi.CodeUnavailable, err.Error()), nil
	}
	data, secretData, err := encode(&user, caller.Secrets)
	if err != nil {
		return fail(storageapi.CodeUnavailable, err.Error()), nil
	}
	return storageapi.Response{Record: &storageapi.Record{
		ID: strconv.FormatUint(user.ID, 10), Collection: Collection, Version: 1,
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
	var rows []model.AcmeUser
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
	query := p.db.Model(&model.AcmeUser{})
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
	if filter.EmailLike != "" {
		query = query.Where("email LIKE ?", "%"+filter.EmailLike+"%")
	}
	return query, nil
}

// Filters mirrors the account list query parameters.
type Filters struct {
	NameLike  string `json:"name_like,omitempty"`
	EmailLike string `json:"email_like,omitempty"`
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
// already migrated. The acme controller artifact opens the core database from
// its own process and must not run a migration, so it uses this entry point.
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

// List returns one offset page of ACME accounts and the total count.
func List(ctx context.Context, page, pageSize int, filters Filters) ([]model.AcmeUser, int64, error) {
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
	if filters.NameLike != "" || filters.EmailLike != "" {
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
	users := make([]model.AcmeUser, 0, pageSize)
	for len(users) < pageSize {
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
			if fetched >= skip && len(users) < pageSize {
				user, decodeErr := decode(record, storageapi.Caller{Secrets: true})
				if decodeErr != nil {
					return nil, 0, decodeErr
				}
				users = append(users, *user)
			}
			fetched++
		}
		if result.Next == "" {
			break
		}
		cursor = result.Next
	}
	return users, total, nil
}

// Get returns one ACME account.
func Get(ctx context.Context, id uint64) (*model.AcmeUser, error) {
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
