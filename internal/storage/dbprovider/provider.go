// Package dbprovider is the database-backed storageapi.Provider. It stores
// opaque documents in storage_records, versions them with conditional updates
// and relies on the json[aes] serializer to encrypt secret fields at rest.
package dbprovider

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"sync"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/storageapi"
	"github.com/0xJacky/Nginx-UI/model"
	"gorm.io/gorm"
)

// Provider implements the storage contract over the core database.
type Provider struct {
	db          *gorm.DB
	collections []storageapi.Collection
	mu          sync.Mutex
}

// New opens the provider and ensures its table exists. In a running core the
// table is created by the normal model migration; AutoMigrate keeps tests and
// early provider registration self-contained.
func New(db *gorm.DB, collections ...storageapi.Collection) (*Provider, error) {
	if db == nil {
		return nil, errors.New("database is required")
	}
	if len(collections) == 0 {
		return nil, errors.New("db provider needs at least one collection")
	}
	for _, collection := range collections {
		if !validCollection(collection) {
			return nil, errors.New("invalid collection " + string(collection))
		}
	}
	if err := db.AutoMigrate(&model.StorageRecord{}, &model.StorageIdempotency{}); err != nil {
		return nil, err
	}
	return &Provider{
		db:          db,
		collections: append([]storageapi.Collection(nil), collections...),
	}, nil
}

// Collections implements storageapi.Provider.
func (p *Provider) Collections() []storageapi.Collection {
	return append([]storageapi.Collection(nil), p.collections...)
}

// Operations implements storageapi.Provider.
func (p *Provider) Operations() []string {
	return []string{storageapi.OpGet, storageapi.OpList, storageapi.OpCount, storageapi.OpPut, storageapi.OpDelete, storageapi.OpBatch}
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
	case storageapi.OpPut, storageapi.OpDelete:
		return p.single(caller, req)
	case storageapi.OpBatch:
		return p.batch(caller, req)
	default:
		return fail(storageapi.CodeUnsupported, "operation "+req.Op+" is not supported"), nil
	}
}

func (p *Provider) get(caller storageapi.Caller, req storageapi.Request) (storageapi.Response, error) {
	if req.Query == nil || !p.owns(req.Query.Collection) {
		return fail(storageapi.CodeNotFound, "unknown collection"), nil
	}
	var row model.StorageRecord
	err := p.db.Where("collection = ? AND record_id = ?", string(req.Query.Collection), req.ID).First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return fail(storageapi.CodeNotFound, "record not found"), nil
	}
	if err != nil {
		return fail(storageapi.CodeUnavailable, err.Error()), nil
	}
	record := toRecord(req.Query.Collection, row, caller.Secrets, true)
	return storageapi.Response{Record: &record}, nil
}

func (p *Provider) list(caller storageapi.Caller, req storageapi.Request) (storageapi.Response, error) {
	if req.Query == nil || !p.owns(req.Query.Collection) {
		return fail(storageapi.CodeNotFound, "unknown collection"), nil
	}
	query := p.db.Where("collection = ?", string(req.Query.Collection))
	if req.Query.Cursor != "" {
		cursor, err := base64.RawURLEncoding.DecodeString(req.Query.Cursor)
		if err != nil {
			return fail(storageapi.CodeUnsupported, "invalid cursor"), nil
		}
		query = query.Where("record_id > ?", string(cursor))
	}
	limit := storageapi.NormalizeLimit(req.Query.Limit)
	var rows []model.StorageRecord
	if err := query.Order("record_id ASC").Limit(limit + 1).Find(&rows).Error; err != nil {
		return fail(storageapi.CodeUnavailable, err.Error()), nil
	}
	next := ""
	if len(rows) > limit {
		next = base64.RawURLEncoding.EncodeToString([]byte(rows[limit-1].RecordID))
		rows = rows[:limit]
	}
	records := make([]storageapi.Record, 0, len(rows))
	for _, row := range rows {
		records = append(records, toRecord(req.Query.Collection, row, caller.Secrets, req.Query.WithSecrets))
	}
	return storageapi.Response{Records: records, Next: next}, nil
}

func (p *Provider) count(req storageapi.Request) (storageapi.Response, error) {
	if req.Query == nil || !p.owns(req.Query.Collection) {
		return fail(storageapi.CodeNotFound, "unknown collection"), nil
	}
	var count int64
	if err := p.db.Model(&model.StorageRecord{}).
		Where("collection = ?", string(req.Query.Collection)).Count(&count).Error; err != nil {
		return fail(storageapi.CodeUnavailable, err.Error()), nil
	}
	return storageapi.Response{Count: count}, nil
}

func (p *Provider) single(caller storageapi.Caller, req storageapi.Request) (storageapi.Response, error) {
	if len(req.Mutations) != 1 {
		return fail(storageapi.CodeUnsupported, req.Op+" requires exactly one mutation"), nil
	}
	record, storageErr := p.commit(caller, req.Mutations, "")
	if storageErr != nil {
		return storageapi.Response{Error: storageErr}, nil
	}
	if req.Op == storageapi.OpPut && record != nil {
		return storageapi.Response{Record: record}, nil
	}
	return storageapi.Response{}, nil
}

func (p *Provider) batch(caller storageapi.Caller, req storageapi.Request) (storageapi.Response, error) {
	if len(req.Mutations) == 0 {
		return fail(storageapi.CodeUnsupported, "empty batch"), nil
	}
	if _, storageErr := p.commit(caller, req.Mutations, req.Idempotency); storageErr != nil {
		return storageapi.Response{Error: storageErr}, nil
	}
	return storageapi.Response{}, nil
}

func (p *Provider) commit(caller storageapi.Caller, mutations []storageapi.Mutation, idempotency string) (*storageapi.Record, *storageapi.Error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if idempotency != "" {
		var count int64
		if err := p.db.Model(&model.StorageIdempotency{}).
			Where("module = ? AND key = ?", caller.Module, idempotency).Count(&count).Error; err != nil {
			return nil, &storageapi.Error{Code: storageapi.CodeUnavailable, Message: err.Error()}
		}
		if count > 0 {
			return nil, nil
		}
	}
	var lastPut *storageapi.Record
	err := p.db.Transaction(func(tx *gorm.DB) error {
		for _, mutation := range mutations {
			record, storageErr := p.apply(tx, mutation)
			if storageErr != nil {
				return storageErr
			}
			if record != nil {
				lastPut = record
			}
		}
		if idempotency != "" {
			return tx.Create(&model.StorageIdempotency{Module: caller.Module, Key: idempotency}).Error
		}
		return nil
	})
	if err != nil {
		var storageErr *storageapi.Error
		if errors.As(err, &storageErr) {
			return nil, storageErr
		}
		return nil, &storageapi.Error{Code: storageapi.CodeUnavailable, Message: err.Error()}
	}
	return lastPut, nil
}

func (p *Provider) apply(tx *gorm.DB, mutation storageapi.Mutation) (*storageapi.Record, *storageapi.Error) {
	if !p.owns(mutation.Collection) {
		return nil, &storageapi.Error{Code: storageapi.CodeNotFound, Message: "unknown collection"}
	}
	switch mutation.Op {
	case storageapi.OpPut:
		if mutation.Record == nil {
			return nil, &storageapi.Error{Code: storageapi.CodeUnsupported, Message: "put requires a record"}
		}
		record := *mutation.Record
		if record.ID == "" {
			record.ID = newID()
		}
		if mutation.IfVersion != nil {
			var row model.StorageRecord
			err := tx.Where("collection = ? AND record_id = ?", string(mutation.Collection), record.ID).First(&row).Error
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return nil, &storageapi.Error{Code: storageapi.CodeNotFound, Message: "record not found"}
			}
			if err != nil {
				return nil, &storageapi.Error{Code: storageapi.CodeUnavailable, Message: err.Error()}
			}
			if row.Version != *mutation.IfVersion {
				return nil, &storageapi.Error{Code: storageapi.CodeConflict, Message: "stale version"}
			}
			version := row.Version + 1
			update := &model.StorageRecord{
				Version: version, Data: record.Data, Secrets: record.Secrets, UpdatedAt: time.Now(),
			}
			if err := tx.Model(&model.StorageRecord{}).Where("id = ?", row.ID).
				Select("version", "data", "secrets", "updated_at").Updates(update).Error; err != nil {
				return nil, &storageapi.Error{Code: storageapi.CodeUnavailable, Message: err.Error()}
			}
			return &storageapi.Record{ID: record.ID, Collection: mutation.Collection, Version: version, Data: record.Data}, nil
		}
		var count int64
		if err := tx.Model(&model.StorageRecord{}).
			Where("collection = ? AND record_id = ?", string(mutation.Collection), record.ID).Count(&count).Error; err != nil {
			return nil, &storageapi.Error{Code: storageapi.CodeUnavailable, Message: err.Error()}
		}
		if count > 0 {
			return nil, &storageapi.Error{Code: storageapi.CodeConflict, Message: "record already exists"}
		}
		row := &model.StorageRecord{
			Collection: string(mutation.Collection), RecordID: record.ID, Version: 1,
			Data: record.Data, Secrets: record.Secrets,
		}
		if err := tx.Create(row).Error; err != nil {
			return nil, &storageapi.Error{Code: storageapi.CodeUnavailable, Message: err.Error()}
		}
		return &storageapi.Record{ID: record.ID, Collection: mutation.Collection, Version: 1, Data: record.Data}, nil
	case storageapi.OpDelete:
		query := tx.Where("collection = ? AND record_id = ?", string(mutation.Collection), mutation.ID)
		if mutation.IfVersion != nil {
			query = query.Where("version = ?", *mutation.IfVersion)
		}
		result := query.Delete(&model.StorageRecord{})
		if result.Error != nil {
			return nil, &storageapi.Error{Code: storageapi.CodeUnavailable, Message: result.Error.Error()}
		}
		if result.RowsAffected == 0 {
			var count int64
			if err := tx.Model(&model.StorageRecord{}).
				Where("collection = ? AND record_id = ?", string(mutation.Collection), mutation.ID).Count(&count).Error; err != nil {
				return nil, &storageapi.Error{Code: storageapi.CodeUnavailable, Message: err.Error()}
			}
			if count == 0 {
				return nil, &storageapi.Error{Code: storageapi.CodeNotFound, Message: "record not found"}
			}
			return nil, &storageapi.Error{Code: storageapi.CodeConflict, Message: "stale version"}
		}
		return nil, nil
	default:
		return nil, &storageapi.Error{Code: storageapi.CodeUnsupported, Message: "unsupported mutation " + mutation.Op}
	}
}

func (p *Provider) owns(collection storageapi.Collection) bool {
	for _, owned := range p.collections {
		if owned == collection {
			return true
		}
	}
	return false
}

func toRecord(collection storageapi.Collection, row model.StorageRecord, callerSecrets, withSecrets bool) storageapi.Record {
	record := storageapi.Record{
		ID: row.RecordID, Collection: collection, Version: row.Version, Data: row.Data,
	}
	if callerSecrets && withSecrets {
		record.Secrets = row.Secrets
	}
	return record
}

func validCollection(collection storageapi.Collection) bool {
	if len(collection) == 0 {
		return false
	}
	depth := 0
	partLen := 0
	for _, char := range string(collection) {
		switch {
		case char == '/':
			if partLen == 0 {
				return false
			}
			partLen = 0
			depth++
		case char == '.' && partLen == 0:
			return false
		default:
			partLen++
		}
	}
	return depth == 1 && partLen > 0
}

func newID() string {
	buffer := make([]byte, 12)
	if _, err := rand.Read(buffer); err != nil {
		return "record"
	}
	return hex.EncodeToString(buffer)
}

func fail(code, message string) storageapi.Response {
	return storageapi.Response{Error: &storageapi.Error{Code: code, Message: message}}
}
