// Package usersbasestore exposes local user records through the storage
// contract. Authentication keeps reading the table through the user service;
// this pilot covers the management read paths.
package usersbasestore

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strconv"
	"sync"

	"github.com/0xJacky/Nginx-UI/internal/storage"
	"github.com/0xJacky/Nginx-UI/internal/storageapi"
	"github.com/0xJacky/Nginx-UI/model"
	"gorm.io/gorm"
)

// Collection is the local user collection.
const Collection = storageapi.Collection("users-base/users")

const consumerName = "users-base-module"

// ErrUnavailable reports that the provider was never enabled.
var ErrUnavailable = errors.New("user storage is unavailable")

// ErrDisabled reports that the users-base module is disabled.
var ErrDisabled = errors.New("user storage is disabled")

// Provider is a read-only provider over users. Credential material (password
// hash, OTP secret, recovery codes) is intentionally not exposed.
type Provider struct {
	db *gorm.DB
}

// NewProvider returns a provider over local users.
func NewProvider(db *gorm.DB) (*Provider, error) {
	if db == nil {
		return nil, errors.New("database is required")
	}
	if err := db.AutoMigrate(&model.User{}); err != nil {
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
	return []string{storageapi.OpGet, storageapi.OpList, storageapi.OpCount, storageapi.OpPut}
}

type entry struct {
	Name        string `json:"name"`
	Status      bool   `json:"status"`
	MFARequired bool   `json:"mfa_required"`
	Language    string `json:"language"`
	// Computed by the GORM after-find hook; carried so the management API keeps
	// returning the same view without a second query.
	EnabledTwoFA    bool   `json:"enabled_2fa"`
	MFAPolicySource string `json:"mfa_policy_source"`
	MFAPending      bool   `json:"mfa_pending"`
}

func encode(user *model.User) (json.RawMessage, error) {
	return json.Marshal(entry{
		Name: user.Name, Status: user.Status, MFARequired: user.MFARequired, Language: user.Language,
		EnabledTwoFA: user.EnabledTwoFA, MFAPolicySource: user.MFAPolicySource, MFAPending: user.MFAPending,
	})
}

func decode(record storageapi.Record) (*model.User, error) {
	var item entry
	if err := json.Unmarshal(record.Data, &item); err != nil {
		return nil, err
	}
	id, err := strconv.ParseUint(record.ID, 10, 64)
	if err != nil {
		return nil, err
	}
	user := &model.User{
		Name: item.Name, Status: item.Status, MFARequired: item.MFARequired, Language: item.Language,
		EnabledTwoFA: item.EnabledTwoFA, MFAPolicySource: item.MFAPolicySource, MFAPending: item.MFAPending,
	}
	user.ID = id
	user.Version = record.Version
	return user, nil
}

// Serve implements storageapi.Provider.
func (p *Provider) Serve(_ context.Context, _ storageapi.Caller, req storageapi.Request) (storageapi.Response, error) {
	switch req.Op {
	case storageapi.OpGet:
		return p.get(req)
	case storageapi.OpList:
		return p.list(req)
	case storageapi.OpCount:
		return p.count(req)
	case storageapi.OpPut:
		return p.put(req)
	default:
		return fail(storageapi.CodeUnsupported, "operation "+req.Op+" is not supported"), nil
	}
}

func (p *Provider) get(req storageapi.Request) (storageapi.Response, error) {
	id, err := strconv.ParseUint(req.ID, 10, 64)
	if err != nil {
		return fail(storageapi.CodeNotFound, "record not found"), nil
	}
	var user model.User
	if err := p.db.First(&user, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return fail(storageapi.CodeNotFound, "record not found"), nil
		}
		return fail(storageapi.CodeUnavailable, err.Error()), nil
	}
	data, err := encode(&user)
	if err != nil {
		return fail(storageapi.CodeUnavailable, err.Error()), nil
	}
	return storageapi.Response{Record: &storageapi.Record{
		ID: strconv.FormatUint(user.ID, 10), Collection: Collection, Version: user.Version, Data: data,
	}}, nil
}

func (p *Provider) list(req storageapi.Request) (storageapi.Response, error) {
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
	var rows []model.User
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
		data, err := encode(&row)
		if err != nil {
			return fail(storageapi.CodeUnavailable, err.Error()), nil
		}
		records = append(records, storageapi.Record{
			ID: strconv.FormatUint(row.ID, 10), Collection: Collection, Version: row.Version, Data: data,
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
	query := p.db.Model(&model.User{})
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
	return query, nil
}

func (p *Provider) put(req storageapi.Request) (storageapi.Response, error) {
	if len(req.Mutations) != 1 || req.Mutations[0].Record == nil {
		return fail(storageapi.CodeUnsupported, "put requires exactly one record"), nil
	}
	mutation := req.Mutations[0]
	if mutation.Record.ID == "" {
		// Accounts are created by the user service with a password hash and
		// session invariants; the provider only updates profile fields.
		return fail(storageapi.CodeUnsupported, "user creation is not supported"), nil
	}
	var item entry
	if err := json.Unmarshal(mutation.Record.Data, &item); err != nil {
		return fail(storageapi.CodeUnsupported, "invalid user payload"), nil
	}
	id, err := strconv.ParseUint(mutation.Record.ID, 10, 64)
	if err != nil {
		return fail(storageapi.CodeNotFound, "record not found"), nil
	}
	var current model.User
	if err := p.db.First(&current, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return fail(storageapi.CodeNotFound, "record not found"), nil
		}
		return fail(storageapi.CodeUnavailable, err.Error()), nil
	}
	if mutation.IfVersion == nil || current.Version != *mutation.IfVersion {
		return fail(storageapi.CodeConflict, "stale version"), nil
	}
	version := current.Version + 1
	if err := p.db.Model(&model.User{}).Where("id = ?", current.ID).
		Updates(map[string]any{
			"name":         item.Name,
			"status":       item.Status,
			"mfa_required": item.MFARequired,
			"language":     item.Language,
			"version":      version,
		}).Error; err != nil {
		return fail(storageapi.CodeUnavailable, err.Error()), nil
	}
	updated := current
	updated.Name = item.Name
	updated.Status = item.Status
	updated.MFARequired = item.MFARequired
	updated.Language = item.Language
	updated.Version = version
	data, err := encode(&updated)
	if err != nil {
		return fail(storageapi.CodeUnavailable, err.Error()), nil
	}
	return storageapi.Response{Record: &storageapi.Record{
		ID: strconv.FormatUint(current.ID, 10), Collection: Collection, Version: version, Data: data,
	}}, nil
}

// PutUser updates profile fields through the contract. Credential material is
// never part of the record and stays in the table.
func PutUser(ctx context.Context, user *model.User) (*model.User, error) {
	read, err := readClient()
	if err != nil {
		return nil, err
	}
	data, err := encode(user)
	if err != nil {
		return nil, err
	}
	record := storageapi.Record{
		Collection: Collection, ID: strconv.FormatUint(user.ID, 10),
		Version: user.Version, Data: data,
	}
	result, err := read.Put(ctx, record)
	if err != nil {
		return nil, err
	}
	return decode(result)
}

// UpdateUser applies mutate and writes the profile back, retrying once on a
// version conflict.
func UpdateUser(ctx context.Context, id uint64, mutate func(*model.User)) (*model.User, error) {
	for attempt := 0; attempt < 2; attempt++ {
		user, err := Get(ctx, id)
		if err != nil {
			return nil, err
		}
		mutate(user)
		updated, err := PutUser(ctx, user)
		if err == nil {
			return updated, nil
		}
		var storageErr *storageapi.Error
		if !errors.As(err, &storageErr) || storageErr.Code != storageapi.CodeConflict {
			return nil, err
		}
	}
	return nil, errors.New("user update kept conflicting")
}

// Filters mirrors the user list query parameters.
type Filters struct {
	NameLike string `json:"name_like,omitempty"`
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

// List returns one offset page of users and the total count.
func List(ctx context.Context, page, pageSize int, filters Filters) ([]model.User, int64, error) {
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
	if filters.NameLike != "" {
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
	items := make([]model.User, 0, pageSize)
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
				user, decodeErr := decode(record)
				if decodeErr != nil {
					return nil, 0, decodeErr
				}
				items = append(items, *user)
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

// Get returns one user.
func Get(ctx context.Context, id uint64) (*model.User, error) {
	read, err := readClient()
	if err != nil {
		return nil, err
	}
	record, err := read.Get(ctx, Collection, strconv.FormatUint(id, 10))
	if err != nil {
		return nil, err
	}
	return decode(record)
}

func fail(code, message string) storageapi.Response {
	return storageapi.Response{Error: &storageapi.Error{Code: code, Message: message}}
}
