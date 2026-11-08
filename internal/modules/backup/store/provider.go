// Package backupstore exposes the auto-backup configuration table through the
// storage contract. The provider is a core service: the auto-backup cron
// runner and the runtime-node fallback keep reading it when the backup
// controller artifact is disabled or removed. The artifact opens the same
// table through InitializeWithoutMigration, and the core registers the
// migrated provider during startup through Bootstrap.
package backupstore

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

// Collection is the auto-backup configuration collection.
const Collection = storageapi.Collection("backup/auto_backup")

const consumerName = "backup-module"

// ErrUnavailable reports that the provider was never initialized.
var ErrUnavailable = errors.New("backup storage is unavailable")

// ErrDisabled reports that the backup module is disabled.
var ErrDisabled = errors.New("backup storage is disabled")

// Provider is a read-only provider over auto_backup.
type Provider struct {
	db *gorm.DB
}

// NewProvider returns a provider over the auto-backup table and makes sure the
// table matches the model.
func NewProvider(db *gorm.DB) (*Provider, error) {
	instance, err := NewProviderWithoutMigration(db)
	if err != nil {
		return nil, err
	}
	if err := db.AutoMigrate(&model.AutoBackup{}); err != nil {
		return nil, err
	}
	return instance, nil
}

// NewProviderWithoutMigration returns a provider over a database the caller has
// already migrated. The backup controller artifact opens the core database from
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

// Operations implements storageapi.Provider. The cron runner and validation
// hooks still live in the module; the provider supports versioned writes for
// the delete path and future API migration.
func (p *Provider) Operations() []string {
	return []string{storageapi.OpGet, storageapi.OpList, storageapi.OpCount, storageapi.OpPut, storageapi.OpDelete}
}

type entry struct {
	Name             string             `json:"name"`
	BackupType       model.BackupType   `json:"backup_type"`
	StorageType      model.StorageType  `json:"storage_type"`
	BackupPath       string             `json:"backup_path"`
	StoragePath      string             `json:"storage_path"`
	CronExpression   string             `json:"cron_expression"`
	Enabled          bool               `json:"enabled"`
	RetentionCount   int                `json:"retention_count"`
	LastBackupStatus model.BackupStatus `json:"last_backup_status"`
	LastBackupError  string             `json:"last_backup_error"`
	S3Endpoint       string             `json:"s3_endpoint"`
	S3Bucket         string             `json:"s3_bucket"`
	S3Region         string             `json:"s3_region"`
}

type secrets struct {
	AccessKeyID     string `json:"access_key_id"`
	SecretAccessKey string `json:"secret_access_key"`
}

func encode(job *model.AutoBackup, withSecrets bool) (json.RawMessage, json.RawMessage, error) {
	data, err := json.Marshal(entry{
		Name: job.Name, BackupType: job.BackupType, StorageType: job.StorageType,
		BackupPath: job.BackupPath, StoragePath: job.StoragePath, CronExpression: job.CronExpression,
		Enabled: job.Enabled, RetentionCount: job.RetentionCount,
		LastBackupStatus: job.LastBackupStatus, LastBackupError: job.LastBackupError,
		S3Endpoint: job.S3Endpoint, S3Bucket: job.S3Bucket, S3Region: job.S3Region,
	})
	if err != nil {
		return nil, nil, err
	}
	if !withSecrets {
		return data, nil, nil
	}
	if job.S3AccessKeyID == "" && job.S3SecretAccessKey == "" {
		return data, nil, nil
	}
	secretData, err := json.Marshal(secrets{
		AccessKeyID: job.S3AccessKeyID, SecretAccessKey: job.S3SecretAccessKey,
	})
	if err != nil {
		return nil, nil, err
	}
	return data, secretData, nil
}

func decode(record storageapi.Record, caller storageapi.Caller) (*model.AutoBackup, error) {
	var item entry
	if err := json.Unmarshal(record.Data, &item); err != nil {
		return nil, err
	}
	job := &model.AutoBackup{
		Name: item.Name, BackupType: item.BackupType, StorageType: item.StorageType,
		BackupPath: item.BackupPath, StoragePath: item.StoragePath, CronExpression: item.CronExpression,
		Enabled: item.Enabled, RetentionCount: item.RetentionCount,
		LastBackupStatus: item.LastBackupStatus, LastBackupError: item.LastBackupError,
		S3Endpoint: item.S3Endpoint, S3Bucket: item.S3Bucket, S3Region: item.S3Region,
	}
	id, err := strconv.ParseUint(record.ID, 10, 64)
	if err != nil {
		return nil, err
	}
	job.ID = id
	job.Version = record.Version
	if caller.Secrets && len(record.Secrets) > 0 {
		var config secrets
		if err := json.Unmarshal(record.Secrets, &config); err != nil {
			return nil, err
		}
		job.S3AccessKeyID = config.AccessKeyID
		job.S3SecretAccessKey = config.SecretAccessKey
	}
	return job, nil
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
	var job model.AutoBackup
	if err := p.db.First(&job, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return fail(storageapi.CodeNotFound, "record not found"), nil
		}
		return fail(storageapi.CodeUnavailable, err.Error()), nil
	}
	data, secretData, err := encode(&job, caller.Secrets)
	if err != nil {
		return fail(storageapi.CodeUnavailable, err.Error()), nil
	}
	return storageapi.Response{Record: &storageapi.Record{
		ID: strconv.FormatUint(job.ID, 10), Collection: Collection, Version: job.Version,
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
		query = query.Where("id < ?", id)
	}
	limit := storageapi.NormalizeLimit(req.Query.Limit)
	var rows []model.AutoBackup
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
	query := p.db.Model(&model.AutoBackup{})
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
	if filter.BackupType != "" {
		query = query.Where("backup_type = ?", filter.BackupType)
	}
	if filter.StorageType != "" {
		query = query.Where("storage_type = ?", filter.StorageType)
	}
	if filter.Enabled != nil {
		query = query.Where("enabled = ?", *filter.Enabled)
	}
	if filter.LastBackupStatus != "" {
		query = query.Where("last_backup_status = ?", filter.LastBackupStatus)
	}
	return query, nil
}

func (p *Provider) put(caller storageapi.Caller, req storageapi.Request) (storageapi.Response, error) {
	if len(req.Mutations) != 1 || req.Mutations[0].Record == nil {
		return fail(storageapi.CodeUnsupported, "put requires exactly one record"), nil
	}
	mutation := req.Mutations[0]
	if len(mutation.Record.Secrets) > 0 && !caller.Secrets {
		return fail(storageapi.CodeDenied, "S3 credentials require the secrets permission"), nil
	}
	var item entry
	if err := json.Unmarshal(mutation.Record.Data, &item); err != nil {
		return fail(storageapi.CodeUnsupported, "invalid auto-backup payload"), nil
	}
	var s3Secrets secrets
	if len(mutation.Record.Secrets) > 0 {
		if err := json.Unmarshal(mutation.Record.Secrets, &s3Secrets); err != nil {
			return fail(storageapi.CodeUnsupported, "invalid auto-backup secrets"), nil
		}
	}

	if mutation.Record.ID == "" {
		if mutation.IfVersion != nil {
			return fail(storageapi.CodeUnsupported, "create does not take a version"), nil
		}
		job := &model.AutoBackup{
			Name: item.Name, BackupType: item.BackupType, StorageType: item.StorageType,
			BackupPath: item.BackupPath, StoragePath: item.StoragePath, CronExpression: item.CronExpression,
			Enabled: item.Enabled, RetentionCount: item.RetentionCount,
			LastBackupStatus: item.LastBackupStatus, LastBackupError: item.LastBackupError,
			S3Endpoint: item.S3Endpoint, S3Bucket: item.S3Bucket, S3Region: item.S3Region,
			S3AccessKeyID: s3Secrets.AccessKeyID, S3SecretAccessKey: s3Secrets.SecretAccessKey,
			Version: 1,
		}
		if job.LastBackupStatus == "" {
			job.LastBackupStatus = model.BackupStatusPending
		}
		// Select every column so the enabled=false value is not replaced by
		// the GORM default tag on create.
		if err := p.db.Select("*").Create(job).Error; err != nil {
			return fail(storageapi.CodeUnavailable, err.Error()), nil
		}
		if job.Enabled != item.Enabled {
			// GORM still applies the default tag to zero bools on some paths.
			if err := p.db.Model(&model.AutoBackup{}).Where("id = ?", job.ID).
				Update("enabled", item.Enabled).Error; err != nil {
				return fail(storageapi.CodeUnavailable, err.Error()), nil
			}
			job.Enabled = item.Enabled
		}
		data, secretData, err := encode(job, false)
		if err != nil {
			return fail(storageapi.CodeUnavailable, err.Error()), nil
		}
		return storageapi.Response{Record: &storageapi.Record{
			ID: strconv.FormatUint(job.ID, 10), Collection: Collection, Version: job.Version,
			Data: data, Secrets: secretData,
		}}, nil
	}

	id, err := strconv.ParseUint(mutation.Record.ID, 10, 64)
	if err != nil {
		return fail(storageapi.CodeNotFound, "record not found"), nil
	}
	var job model.AutoBackup
	if err := p.db.First(&job, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return fail(storageapi.CodeNotFound, "record not found"), nil
		}
		return fail(storageapi.CodeUnavailable, err.Error()), nil
	}
	if mutation.IfVersion == nil || job.Version != *mutation.IfVersion {
		return fail(storageapi.CodeConflict, "stale version"), nil
	}
	version := job.Version + 1
	update := &model.AutoBackup{
		Name: item.Name, BackupType: item.BackupType, StorageType: item.StorageType,
		BackupPath: item.BackupPath, StoragePath: item.StoragePath, CronExpression: item.CronExpression,
		Enabled: item.Enabled, RetentionCount: item.RetentionCount,
		LastBackupStatus: item.LastBackupStatus, LastBackupError: item.LastBackupError,
		S3Endpoint: item.S3Endpoint, S3Bucket: item.S3Bucket, S3Region: item.S3Region,
		Version: version,
	}
	fields := []string{"name", "backup_type", "storage_type", "backup_path", "storage_path",
		"cron_expression", "enabled", "retention_count", "last_backup_status", "last_backup_error",
		"s3_endpoint", "s3_bucket", "s3_region", "version"}
	if len(mutation.Record.Secrets) > 0 {
		update.S3AccessKeyID = s3Secrets.AccessKeyID
		update.S3SecretAccessKey = s3Secrets.SecretAccessKey
		fields = append(fields, "s3_access_key_id", "s3_secret_access_key")
	}
	if err := p.db.Model(&model.AutoBackup{}).Where("id = ?", job.ID).
		Select(fields).Updates(update).Error; err != nil {
		return fail(storageapi.CodeUnavailable, err.Error()), nil
	}
	data, secretData, err := encode(update, false)
	if err != nil {
		return fail(storageapi.CodeUnavailable, err.Error()), nil
	}
	return storageapi.Response{Record: &storageapi.Record{
		ID: strconv.FormatUint(job.ID, 10), Collection: Collection, Version: version,
		Data: data, Secrets: secretData,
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
	var job model.AutoBackup
	if err := p.db.First(&job, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return fail(storageapi.CodeNotFound, "record not found"), nil
		}
		return fail(storageapi.CodeUnavailable, err.Error()), nil
	}
	if mutation.IfVersion != nil && job.Version != *mutation.IfVersion {
		return fail(storageapi.CodeConflict, "stale version"), nil
	}
	if err := p.db.Delete(&job).Error; err != nil {
		return fail(storageapi.CodeUnavailable, err.Error()), nil
	}
	return storageapi.Response{}, nil
}

// PutAutoBackup creates or updates one configuration through the contract.
func PutAutoBackup(ctx context.Context, job *model.AutoBackup) (*model.AutoBackup, error) {
	read, err := readClient()
	if err != nil {
		return nil, err
	}
	data, secretData, err := encode(job, true)
	if err != nil {
		return nil, err
	}
	record := storageapi.Record{
		Collection: Collection, Version: job.Version, Data: data, Secrets: secretData,
	}
	if job.ID != 0 {
		record.ID = strconv.FormatUint(job.ID, 10)
	}
	result, err := read.Put(ctx, record)
	if err != nil {
		return nil, err
	}
	return decode(result, storageapi.Caller{Secrets: true})
}

// DeleteAutoBackup removes one auto-backup configuration through the provider.
func DeleteAutoBackup(ctx context.Context, id uint64) error {
	read, err := readClient()
	if err != nil {
		return err
	}
	return read.Delete(ctx, Collection, strconv.FormatUint(id, 10), nil)
}

// Filters mirrors the module API query parameters.
type Filters struct {
	NameLike         string `json:"name_like,omitempty"`
	BackupType       string `json:"backup_type,omitempty"`
	StorageType      string `json:"storage_type,omitempty"`
	Enabled          *bool  `json:"enabled,omitempty"`
	LastBackupStatus string `json:"last_backup_status,omitempty"`
}

var (
	stateMu  sync.Mutex
	client   storageapi.Store
	provider *Provider
	broker   *storage.Broker
	disabled bool
)

// Initialize registers the provider on broker and installs the read client.
func Initialize(db *gorm.DB, target *storage.Broker) error {
	return initialize(db, target, true)
}

// InitializeWithoutMigration registers the provider on a database the core has
// already migrated. The backup controller artifact opens the core database from
// its own process and must not run a migration, so it uses this entry point.
func InitializeWithoutMigration(db *gorm.DB, target *storage.Broker) error {
	return initialize(db, target, false)
}

// Bootstrap registers the auto-backup provider on the core broker during
// startup. The cron runner and the runtime-node fallback read the table even
// when the backup controller artifact is disabled or removed, so the core owns
// this bootstrap.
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

// List returns one offset page of auto-backup jobs and the total count.
func List(ctx context.Context, page, pageSize int, filters Filters) ([]model.AutoBackup, int64, error) {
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
	if filters != (Filters{}) {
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
	jobs := make([]model.AutoBackup, 0, pageSize)
	for len(jobs) < pageSize {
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
			if fetched >= skip && len(jobs) < pageSize {
				job, decodeErr := decode(record, storageapi.Caller{Secrets: true})
				if decodeErr != nil {
					return nil, 0, decodeErr
				}
				jobs = append(jobs, *job)
			}
			fetched++
		}
		if result.Next == "" {
			break
		}
		cursor = result.Next
	}
	return jobs, total, nil
}

// Get returns one auto-backup job.
func Get(ctx context.Context, id uint64) (*model.AutoBackup, error) {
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
