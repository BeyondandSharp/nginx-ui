package model

import "time"

// StorageIdempotency records the last completed batch keys per consumer so a
// replay after a restart does not apply the same mutations twice.
type StorageIdempotency struct {
	ID        uint64 `gorm:"primaryKey"`
	Module    string `gorm:"size:191;uniqueIndex:idx_storage_idempotency"`
	Key       string `gorm:"size:191;uniqueIndex:idx_storage_idempotency"`
	CreatedAt time.Time
}

// TableName keeps the provider ledger out of the domain tables.
func (StorageIdempotency) TableName() string {
	return "storage_idempotency"
}
