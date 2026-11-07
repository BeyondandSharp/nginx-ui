// Package notifystore is the first per-domain storage adapter: it exposes the
// existing notifications table through the storage contract. Writes go through
// the broker; the table, its schema and the module API stay unchanged.
package notifystore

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
	"gorm.io/gorm"
)

// Collection is the notification collection owned by the notify module.
const Collection = storageapi.Collection("notify/notifications")

// consumerName is the core notification writer's broker identity.
const consumerName = "notification-core"

// ErrUnavailable reports that the notification store was not initialized yet.
var ErrUnavailable = errors.New("notification storage is unavailable")

// ErrDisabled reports that the notify module was disabled and its provider
// unregistered; callers must not fall back to direct writes in that case.
var ErrDisabled = errors.New("notification storage is disabled")

// Provider adapts model.Notification to the storage contract.
type Provider struct {
	db *gorm.DB
}

// NewProvider returns a provider over the notifications table.
func NewProvider(db *gorm.DB) (*Provider, error) {
	if db == nil {
		return nil, errors.New("database is required")
	}
	if err := db.AutoMigrate(&model.Notification{}); err != nil {
		return nil, err
	}
	return &Provider{db: db}, nil
}

// Collections implements storageapi.Provider.
func (p *Provider) Collections() []storageapi.Collection {
	return []storageapi.Collection{Collection}
}

// Operations implements storageapi.Provider. Notifications are immutable, so
// batch is not supported and updates are rejected.
func (p *Provider) Operations() []string {
	return []string{storageapi.OpGet, storageapi.OpList, storageapi.OpCount, storageapi.OpPut, storageapi.OpDelete}
}

type entry struct {
	Type      model.NotificationType `json:"type"`
	Title     string                 `json:"title"`
	Content   string                 `json:"content"`
	URL       string                 `json:"url"`
	Details   any                    `json:"details,omitempty"`
	CreatedAt time.Time              `json:"created_at"`
}

func encode(notification *model.Notification) (json.RawMessage, error) {
	return json.Marshal(entry{
		Type: notification.Type, Title: notification.Title, Content: notification.Content,
		URL: notification.URL, Details: notification.Details, CreatedAt: notification.CreatedAt,
	})
}

func decode(raw json.RawMessage) (*model.Notification, error) {
	var item entry
	if err := json.Unmarshal(raw, &item); err != nil {
		return nil, err
	}
	return &model.Notification{
		Type: item.Type, Title: item.Title, Content: item.Content, URL: item.URL, Details: item.Details,
		Model: model.Model{CreatedAt: item.CreatedAt},
	}, nil
}

// Serve implements storageapi.Provider.
func (p *Provider) Serve(_ context.Context, caller storageapi.Caller, req storageapi.Request) (storageapi.Response, error) {
	switch req.Op {
	case storageapi.OpGet:
		return p.get(req)
	case storageapi.OpList:
		return p.list(req)
	case storageapi.OpCount:
		return p.count(req)
	case storageapi.OpPut:
		return p.put(req)
	case storageapi.OpDelete:
		return p.delete(req)
	default:
		return fail(storageapi.CodeUnsupported, "operation "+req.Op+" is not supported"), nil
	}
}

func (p *Provider) get(req storageapi.Request) (storageapi.Response, error) {
	id, err := strconv.ParseUint(req.ID, 10, 64)
	if err != nil {
		return fail(storageapi.CodeNotFound, "record not found"), nil
	}
	var row model.Notification
	if err := p.db.First(&row, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return fail(storageapi.CodeNotFound, "record not found"), nil
		}
		return fail(storageapi.CodeUnavailable, err.Error()), nil
	}
	raw, err := encode(&row)
	if err != nil {
		return fail(storageapi.CodeUnavailable, err.Error()), nil
	}
	return storageapi.Response{Record: &storageapi.Record{
		ID: strconv.FormatUint(row.ID, 10), Collection: Collection, Version: 1, Data: raw,
	}}, nil
}

func (p *Provider) list(req storageapi.Request) (storageapi.Response, error) {
	if req.Query == nil {
		return fail(storageapi.CodeUnsupported, "list requires a query"), nil
	}
	query := p.db.Model(&model.Notification{})
	if len(req.Query.Where) > 0 {
		var filter struct {
			Type *model.NotificationType `json:"type"`
		}
		if err := json.Unmarshal(req.Query.Where, &filter); err != nil {
			return fail(storageapi.CodeUnsupported, "invalid filter"), nil
		}
		if filter.Type != nil {
			query = query.Where("type = ?", *filter.Type)
		}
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
	var rows []model.Notification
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
		raw, err := encode(&row)
		if err != nil {
			return fail(storageapi.CodeUnavailable, err.Error()), nil
		}
		records = append(records, storageapi.Record{
			ID: strconv.FormatUint(row.ID, 10), Collection: Collection, Version: 1, Data: raw,
		})
	}
	return storageapi.Response{Records: records, Next: next}, nil
}

func (p *Provider) count(req storageapi.Request) (storageapi.Response, error) {
	if req.Query == nil {
		return fail(storageapi.CodeUnsupported, "count requires a query"), nil
	}
	query := p.db.Model(&model.Notification{})
	if len(req.Query.Where) > 0 {
		var filter struct {
			Type *model.NotificationType `json:"type"`
		}
		if err := json.Unmarshal(req.Query.Where, &filter); err != nil {
			return fail(storageapi.CodeUnsupported, "invalid filter"), nil
		}
		if filter.Type != nil {
			query = query.Where("type = ?", *filter.Type)
		}
	}
	var count int64
	if err := query.Count(&count).Error; err != nil {
		return fail(storageapi.CodeUnavailable, err.Error()), nil
	}
	return storageapi.Response{Count: count}, nil
}

func (p *Provider) put(req storageapi.Request) (storageapi.Response, error) {
	if len(req.Mutations) != 1 || req.Mutations[0].Record == nil {
		return fail(storageapi.CodeUnsupported, "put requires exactly one record"), nil
	}
	mutation := req.Mutations[0]
	if mutation.IfVersion != nil || mutation.Record.ID != "" {
		return fail(storageapi.CodeUnsupported, "notifications are immutable"), nil
	}
	notification, err := decode(mutation.Record.Data)
	if err != nil {
		return fail(storageapi.CodeUnsupported, "invalid notification payload"), nil
	}
	if err := p.db.Create(notification).Error; err != nil {
		return fail(storageapi.CodeUnavailable, err.Error()), nil
	}
	raw, err := encode(notification)
	if err != nil {
		return fail(storageapi.CodeUnavailable, err.Error()), nil
	}
	return storageapi.Response{Record: &storageapi.Record{
		ID: strconv.FormatUint(notification.ID, 10), Collection: Collection,
		Version: 1, Data: raw,
	}}, nil
}

func (p *Provider) delete(req storageapi.Request) (storageapi.Response, error) {
	if len(req.Mutations) != 1 {
		return fail(storageapi.CodeUnsupported, "delete requires exactly one mutation"), nil
	}
	mutation := req.Mutations[0]
	id, err := strconv.ParseUint(mutation.ID, 10, 64)
	if err != nil {
		return fail(storageapi.CodeNotFound, "record not found"), nil
	}
	var row model.Notification
	if err := p.db.First(&row, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return fail(storageapi.CodeNotFound, "record not found"), nil
		}
		return fail(storageapi.CodeUnavailable, err.Error()), nil
	}
	if mutation.IfVersion != nil && *mutation.IfVersion != 1 {
		return fail(storageapi.CodeConflict, "stale version"), nil
	}
	if err := p.db.Delete(&row).Error; err != nil {
		return fail(storageapi.CodeUnavailable, err.Error()), nil
	}
	return storageapi.Response{}, nil
}

func fail(code, message string) storageapi.Response {
	return storageapi.Response{Error: &storageapi.Error{Code: code, Message: message}}
}

var (
	stateMu               sync.Mutex
	activeClient          storageapi.Store
	activeChannel         storageapi.Store
	activeProvider        *Provider
	activeChannelProvider *ChannelProvider
	activeBroker          *storage.Broker
	bootstrapped          bool
	disabled              bool
)

// Initialize registers the provider on broker and installs the core writer
// client. It is exported for tests and for an explicit host bootstrap.
func Initialize(db *gorm.DB, broker *storage.Broker) error {
	stateMu.Lock()
	defer stateMu.Unlock()
	if err := enableLocked(db, broker); err != nil {
		return err
	}
	bootstrapped = true
	disabled = false
	return nil
}

func enableLocked(db *gorm.DB, broker *storage.Broker) error {
	if activeProvider != nil && activeBroker == broker {
		if activeClient != nil {
			return nil
		}
	}
	if activeProvider != nil && activeBroker != nil {
		activeBroker.Unregister(activeProvider)
	}
	provider, err := NewProvider(db)
	if err != nil {
		return err
	}
	channelProvider, err := NewChannelProvider(db)
	if err != nil {
		return err
	}
	if err := broker.Register(provider); err != nil {
		return err
	}
	if err := broker.Register(channelProvider); err != nil {
		return err
	}
	broker.Grant(consumerName, Collection)
	client, err := broker.Client(consumerName, nil)
	if err != nil {
		return err
	}
	broker.Grant(channelConsumerName, ChannelCollection)
	broker.GrantSecrets(channelConsumerName)
	channelClient, err := broker.Client(channelConsumerName, nil)
	if err != nil {
		return err
	}
	activeProvider = provider
	activeChannelProvider = channelProvider
	activeBroker = broker
	activeClient = client
	activeChannel = channelClient
	return nil
}

// Bootstrap registers the notification provider on the process broker during
// core startup. It is idempotent and does nothing without a database.
func Bootstrap() error {
	stateMu.Lock()
	defer stateMu.Unlock()
	if bootstrapped {
		return nil
	}
	db := model.UseDB()
	if db == nil {
		return ErrUnavailable
	}
	if err := enableLocked(db, storage.DefaultBroker()); err != nil {
		return err
	}
	bootstrapped = true
	disabled = false
	return nil
}

// Enable registers the provider for the builtin module lifecycle.
func Enable(db *gorm.DB, broker *storage.Broker) error {
	if err := Initialize(db, broker); err != nil {
		return err
	}
	return nil
}

// Disable unregisters the provider and marks the store disabled, so callers do
// not fall back to direct writes.
func Disable() {
	stateMu.Lock()
	defer stateMu.Unlock()
	if activeProvider != nil && activeBroker != nil {
		activeBroker.Unregister(activeProvider)
	}
	if activeChannelProvider != nil && activeBroker != nil {
		activeBroker.Unregister(activeChannelProvider)
	}
	activeProvider = nil
	activeChannelProvider = nil
	activeBroker = nil
	activeClient = nil
	activeChannel = nil
	disabled = true
}

// Enabled reports whether a writer client is active.
func Enabled() bool {
	stateMu.Lock()
	defer stateMu.Unlock()
	return activeClient != nil
}

// Create stores one notification through the contract and fills its ID and
// timestamps. Callers fall back to direct writes when ErrUnavailable is
// returned before the core bootstrap ran.
func Create(ctx context.Context, notification *model.Notification) error {
	client, err := writerClient()
	if err != nil {
		return err
	}
	if notification == nil {
		return ErrUnavailable
	}
	raw, err := encode(notification)
	if err != nil {
		return err
	}
	record, err := client.Put(ctx, storageapi.Record{Collection: Collection, Data: raw})
	if err != nil {
		return err
	}
	id, err := strconv.ParseUint(record.ID, 10, 64)
	if err != nil {
		return err
	}
	notification.ID = id
	if len(record.Data) > 0 {
		if stored, decodeErr := decode(record.Data); decodeErr == nil {
			notification.CreatedAt = stored.CreatedAt
			notification.UpdatedAt = stored.UpdatedAt
		}
	}
	return nil
}

func writerClient() (storageapi.Store, error) {
	stateMu.Lock()
	defer stateMu.Unlock()
	if activeClient != nil {
		return activeClient, nil
	}
	if disabled {
		return nil, ErrDisabled
	}
	return nil, ErrUnavailable
}

// Get returns one notification through the contract.
func Get(ctx context.Context, id uint64) (*model.Notification, error) {
	client, err := writerClient()
	if err != nil {
		return nil, err
	}
	record, err := client.Get(ctx, Collection, strconv.FormatUint(id, 10))
	if err != nil {
		return nil, err
	}
	notification, err := decode(record.Data)
	if err != nil {
		return nil, err
	}
	notification.ID = id
	return notification, nil
}

// Delete removes one notification through the contract.
func Delete(ctx context.Context, id uint64) error {
	client, err := writerClient()
	if err != nil {
		return err
	}
	return client.Delete(ctx, Collection, strconv.FormatUint(id, 10), nil)
}

// List returns one offset page of notifications and the total count. It walks
// the provider's cursor pages, so the module API keeps its page-number shape.
func List(ctx context.Context, page, pageSize int, notificationType *int) ([]model.Notification, int64, error) {
	if page < 1 {
		page = 1
	}
	if pageSize <= 0 {
		pageSize = 20
	}
	client, err := writerClient()
	if err != nil {
		return nil, 0, err
	}
	query := storageapi.Query{Collection: Collection}
	if notificationType != nil {
		where, marshalErr := json.Marshal(map[string]any{"type": *notificationType})
		if marshalErr != nil {
			return nil, 0, marshalErr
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
	notifications := make([]model.Notification, 0, pageSize)
	for len(notifications) < pageSize {
		pageQuery := query
		pageQuery.Cursor = cursor
		pageQuery.Limit = pageSize
		records, next, listErr := func() ([]storageapi.Record, string, error) {
			result, callErr := client.List(ctx, pageQuery)
			if callErr != nil {
				return nil, "", callErr
			}
			return result.Records, result.Next, nil
		}()
		if listErr != nil {
			return nil, 0, listErr
		}
		if len(records) == 0 {
			break
		}
		for _, record := range records {
			if fetched >= skip && len(notifications) < pageSize {
				notification, decodeErr := decode(record.Data)
				if decodeErr != nil {
					return nil, 0, decodeErr
				}
				id, parseErr := strconv.ParseUint(record.ID, 10, 64)
				if parseErr != nil {
					return nil, 0, parseErr
				}
				notification.ID = id
				notifications = append(notifications, *notification)
			}
			fetched++
		}
		if next == "" {
			break
		}
		cursor = next
	}
	return notifications, total, nil
}

// DeleteAll removes every notification through the contract. It walks the list
// pages because deletion shifts the cursor window; the batch size is capped by
// the page limit.
func DeleteAll(ctx context.Context) error {
	client, err := writerClient()
	if err != nil {
		return err
	}
	for {
		page, err := client.List(ctx, storageapi.Query{Collection: Collection, Limit: storageapi.MaxLimit})
		if err != nil {
			return err
		}
		if len(page.Records) == 0 {
			return nil
		}
		for _, record := range page.Records {
			if err := client.Delete(ctx, Collection, record.ID, nil); err != nil {
				return err
			}
		}
	}
}
