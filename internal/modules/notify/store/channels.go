package notifystore

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strconv"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/storageapi"
	"github.com/0xJacky/Nginx-UI/model"
	"gorm.io/gorm"
)

// ChannelCollection is the external notification channel collection.
const ChannelCollection = storageapi.Collection("notify/channels")

// channelConsumerName is the module read client's broker identity.
const channelConsumerName = "notify-module"

// ChannelProvider exposes ExternalNotify records. Channels are read-only in the
// first iteration; the configuration is returned as Secrets and requires the
// secrets grant.
type ChannelProvider struct {
	db *gorm.DB
}

// NewChannelProvider returns a read-only provider over external_notifies.
func NewChannelProvider(db *gorm.DB) (*ChannelProvider, error) {
	if db == nil {
		return nil, errors.New("database is required")
	}
	if err := db.AutoMigrate(&model.ExternalNotify{}); err != nil {
		return nil, err
	}
	return &ChannelProvider{db: db}, nil
}

// Collections implements storageapi.Provider.
func (p *ChannelProvider) Collections() []storageapi.Collection {
	return []storageapi.Collection{ChannelCollection}
}

// Operations implements storageapi.Provider. Mutations stay in the cosy CRUD
// for now; delivery still reads the table directly.
func (p *ChannelProvider) Operations() []string {
	return []string{storageapi.OpGet, storageapi.OpList, storageapi.OpCount}
}

type channelEntry struct {
	Type        string    `json:"type"`
	Description string    `json:"description"`
	Language    string    `json:"language"`
	Enabled     bool      `json:"enabled"`
	CreatedAt   time.Time `json:"created_at"`
}

func encodeChannel(channel *model.ExternalNotify, withSecrets bool) (json.RawMessage, json.RawMessage, error) {
	data, err := json.Marshal(channelEntry{
		Type: channel.Type, Description: channel.Description, Language: channel.Language,
		Enabled: channel.Enabled, CreatedAt: channel.CreatedAt,
	})
	if err != nil {
		return nil, nil, err
	}
	if !withSecrets {
		return data, nil, nil
	}
	secrets, err := json.Marshal(channel.Config)
	if err != nil {
		return nil, nil, err
	}
	return data, secrets, nil
}

func decodeChannel(record storageapi.Record, caller storageapi.Caller) (*model.ExternalNotify, error) {
	var item channelEntry
	if err := json.Unmarshal(record.Data, &item); err != nil {
		return nil, err
	}
	channel := &model.ExternalNotify{
		Type: item.Type, Description: item.Description, Language: item.Language,
		Enabled: item.Enabled, Model: model.Model{CreatedAt: item.CreatedAt},
	}
	id, err := strconv.ParseUint(record.ID, 10, 64)
	if err != nil {
		return nil, err
	}
	channel.ID = id
	if caller.Secrets && len(record.Secrets) > 0 {
		config := map[string]string{}
		if err := json.Unmarshal(record.Secrets, &config); err != nil {
			return nil, err
		}
		channel.Config = config
	}
	return channel, nil
}

// Serve implements storageapi.Provider.
func (p *ChannelProvider) Serve(_ context.Context, caller storageapi.Caller, req storageapi.Request) (storageapi.Response, error) {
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

func (p *ChannelProvider) get(caller storageapi.Caller, req storageapi.Request) (storageapi.Response, error) {
	id, err := strconv.ParseUint(req.ID, 10, 64)
	if err != nil {
		return fail(storageapi.CodeNotFound, "record not found"), nil
	}
	var row model.ExternalNotify
	if err := p.db.First(&row, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return fail(storageapi.CodeNotFound, "record not found"), nil
		}
		return fail(storageapi.CodeUnavailable, err.Error()), nil
	}
	data, secrets, err := encodeChannel(&row, caller.Secrets)
	if err != nil {
		return fail(storageapi.CodeUnavailable, err.Error()), nil
	}
	return storageapi.Response{Record: &storageapi.Record{
		ID: strconv.FormatUint(row.ID, 10), Version: 1, Data: data, Secrets: secrets,
	}}, nil
}

func (p *ChannelProvider) list(caller storageapi.Caller, req storageapi.Request) (storageapi.Response, error) {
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
		query = query.Where("id < ?", id)
	}
	limit := storageapi.NormalizeLimit(req.Query.Limit)
	var rows []model.ExternalNotify
	if err := query.Order("id DESC").Limit(limit + 1).Find(&rows).Error; err != nil {
		return fail(storageapi.CodeUnavailable, err.Error()), nil
	}
	next := ""
	if len(rows) > limit {
		next = base64.RawURLEncoding.EncodeToString([]byte(strconv.FormatUint(rows[limit-1].ID, 10)))
		rows = rows[:limit]
	}
	records := make([]storageapi.Record, 0, len(rows))
	for _, row := range rows {
		data, secrets, err := encodeChannel(&row, caller.Secrets)
		if err != nil {
			return fail(storageapi.CodeUnavailable, err.Error()), nil
		}
		records = append(records, storageapi.Record{
			ID: strconv.FormatUint(row.ID, 10), Version: 1, Data: data, Secrets: secrets,
		})
	}
	return storageapi.Response{Records: records, Next: next}, nil
}

func (p *ChannelProvider) count(req storageapi.Request) (storageapi.Response, error) {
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

func (p *ChannelProvider) filteredQuery(where json.RawMessage) (*gorm.DB, error) {
	query := p.db.Model(&model.ExternalNotify{})
	if len(where) == 0 {
		return query, nil
	}
	var filter struct {
		Type     string `json:"type"`
		Language string `json:"language"`
		Enabled  *bool  `json:"enabled"`
	}
	if err := json.Unmarshal(where, &filter); err != nil {
		return nil, err
	}
	if filter.Type != "" {
		query = query.Where("type = ?", filter.Type)
	}
	if filter.Language != "" {
		query = query.Where("language = ?", filter.Language)
	}
	if filter.Enabled != nil {
		query = query.Where("enabled = ?", *filter.Enabled)
	}
	return query, nil
}

// ChannelFilters narrows a channel list.
type ChannelFilters struct {
	Type     string
	Language string
	Enabled  *bool
}

// ListChannels returns one offset page of channels and the total count.
func ListChannels(ctx context.Context, page, pageSize int, filters ChannelFilters) ([]model.ExternalNotify, int64, error) {
	if page < 1 {
		page = 1
	}
	if pageSize <= 0 {
		pageSize = 20
	}
	client, err := channelClient()
	if err != nil {
		return nil, 0, err
	}
	query := storageapi.Query{Collection: ChannelCollection}
	if filters.Type != "" || filters.Language != "" || filters.Enabled != nil {
		where, err := json.Marshal(map[string]any{
			"type": filters.Type, "language": filters.Language, "enabled": filters.Enabled,
		})
		if err != nil {
			return nil, 0, err
		}
		query.Where = where
	}
	total, err := client.Count(ctx, query)
	if err != nil {
		return nil, 0, err
	}
	skip := (page - 1) * pageSize
	fetched := 0
	cursor := ""
	channels := make([]model.ExternalNotify, 0, pageSize)
	for len(channels) < pageSize {
		pageQuery := query
		pageQuery.Cursor = cursor
		pageQuery.Limit = pageSize
		result, err := client.List(ctx, pageQuery)
		if err != nil {
			return nil, 0, err
		}
		if len(result.Records) == 0 {
			break
		}
		for _, record := range result.Records {
			if fetched >= skip && len(channels) < pageSize {
				channel, decodeErr := decodeChannel(record, storageapi.Caller{Secrets: true})
				if decodeErr != nil {
					return nil, 0, decodeErr
				}
				channels = append(channels, *channel)
			}
			fetched++
		}
		if result.Next == "" {
			break
		}
		cursor = result.Next
	}
	return channels, total, nil
}

// GetChannel returns one channel including its configuration.
func GetChannel(ctx context.Context, id uint64) (*model.ExternalNotify, error) {
	client, err := channelClient()
	if err != nil {
		return nil, err
	}
	record, err := client.Get(ctx, ChannelCollection, strconv.FormatUint(id, 10))
	if err != nil {
		return nil, err
	}
	return decodeChannel(record, storageapi.Caller{Secrets: true})
}

func channelClient() (storageapi.Store, error) {
	stateMu.Lock()
	defer stateMu.Unlock()
	if activeChannel != nil {
		return activeChannel, nil
	}
	if disabled {
		return nil, ErrDisabled
	}
	return nil, ErrUnavailable
}

// EnabledChannels returns the enabled channels, optionally limited to ids, with
// their configuration. Callers fall back to the table only when the store was
// never bootstrapped; a disabled module intentionally delivers nothing.
func EnabledChannels(ctx context.Context, ids []uint64) ([]*model.ExternalNotify, error) {
	client, err := channelClient()
	if err != nil {
		return nil, err
	}
	enabled := true
	query := storageapi.Query{Collection: ChannelCollection}
	where, err := json.Marshal(map[string]any{"enabled": &enabled})
	if err != nil {
		return nil, err
	}
	query.Where = where
	selected := make(map[uint64]bool, len(ids))
	for _, id := range ids {
		selected[id] = true
	}
	var channels []*model.ExternalNotify
	cursor := ""
	for {
		pageQuery := query
		pageQuery.Cursor = cursor
		pageQuery.Limit = storageapi.MaxLimit
		result, err := client.List(ctx, pageQuery)
		if err != nil {
			return nil, err
		}
		for _, record := range result.Records {
			channel, decodeErr := decodeChannel(record, storageapi.Caller{Secrets: true})
			if decodeErr != nil {
				return nil, decodeErr
			}
			if ids != nil && !selected[channel.ID] {
				continue
			}
			channels = append(channels, channel)
		}
		if result.Next == "" {
			break
		}
		cursor = result.Next
	}
	return channels, nil
}
