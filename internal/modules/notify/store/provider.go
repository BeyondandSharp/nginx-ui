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

// ErrUnavailable reports that the notification store was not initialized.
var ErrUnavailable = errors.New("notification storage is unavailable")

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
	return []string{storageapi.OpGet, storageapi.OpList, storageapi.OpPut, storageapi.OpDelete}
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
	return storageapi.Response{Record: &storageapi.Record{ID: strconv.FormatUint(row.ID, 10), Version: 1, Data: raw}}, nil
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
		records = append(records, storageapi.Record{ID: strconv.FormatUint(row.ID, 10), Version: 1, Data: raw})
	}
	return storageapi.Response{Records: records, Next: next}, nil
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
		ID: strconv.FormatUint(notification.ID, 10), Version: 1, Data: raw,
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
	clientMu     sync.RWMutex
	activeClient storageapi.Store
	bootstrap    sync.Once
	bootstrapErr error
)

// Initialize registers the provider on broker and installs the core writer
// client. It is exported for tests and for an explicit host bootstrap.
func Initialize(db *gorm.DB, broker *storage.Broker) error {
	provider, err := NewProvider(db)
	if err != nil {
		return err
	}
	if err := broker.Register(provider); err != nil {
		return err
	}
	broker.Grant(consumerName, Collection)
	client, err := broker.Client(consumerName, nil)
	if err != nil {
		return err
	}
	clientMu.Lock()
	activeClient = client
	clientMu.Unlock()
	return nil
}

// Bootstrap registers the notification provider on the process broker during
// core startup. It is idempotent and does nothing without a database.
func Bootstrap() error {
	bootstrap.Do(func() {
		db := model.UseDB()
		if db == nil {
			bootstrapErr = ErrUnavailable
			return
		}
		bootstrapErr = Initialize(db, storage.DefaultBroker())
	})
	return bootstrapErr
}

// Create stores one notification through the contract and fills its ID and
// timestamps. Callers fall back to direct writes when ErrUnavailable is
// returned before the core bootstrap ran.
func Create(ctx context.Context, notification *model.Notification) error {
	clientMu.RLock()
	client := activeClient
	clientMu.RUnlock()
	if client == nil || notification == nil {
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
