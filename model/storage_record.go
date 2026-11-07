package model

import (
	"encoding/json"
	"time"
)

// StorageRecord is the generic row behind the database storage provider. Each
// collection stores opaque JSON documents; Secrets is encrypted at rest by the
// json[aes] serializer.
type StorageRecord struct {
	ID         uint64          `gorm:"primaryKey"`
	Collection string          `gorm:"size:191;uniqueIndex:idx_storage_record"`
	RecordID   string          `gorm:"column:record_id;size:191;uniqueIndex:idx_storage_record"`
	Version    uint64          `gorm:"not null"`
	Data       json.RawMessage `gorm:"serializer:json"`
	Secrets    json.RawMessage `gorm:"serializer:json[aes]"`
	CreatedAt  time.Time
	UpdatedAt  time.Time
}

// TableName keeps the provider table out of the per-domain tables.
func (StorageRecord) TableName() string {
	return "storage_records"
}
