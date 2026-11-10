package nodeserver

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// buildDSN renders the modernc SQLite DSN for one database file. WAL keeps a
// reader from blocking the writing module; busy_timeout serializes concurrent
// writers; foreign keys stay off because the controller schema has no usable
// foreign key between node-owned tables.
func buildDSN(path string) string {
	u := &url.URL{Scheme: "file", Path: filepath.ToSlash(path)}
	query := url.Values{}
	query.Set("_busy_timeout", strconv.Itoa(BusyTimeoutMS))
	query.Add("_pragma", "journal_mode(WAL)")
	query.Add("_pragma", "synchronous(NORMAL)")
	query.Add("_pragma", "foreign_keys(0)")
	u.RawQuery = query.Encode()
	return u.String()
}

// ensureDatabaseFile creates the node key directory 0700 and the database file
// 0600, and tightens the permissions of an existing file.
func ensureDatabaseFile(path string) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, databaseDirPerm); err != nil {
		return fmt.Errorf("create node database directory: %w", err)
	}
	if err := os.Chmod(dir, databaseDirPerm); err != nil {
		return fmt.Errorf("set node database directory permissions: %w", err)
	}
	file, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, databaseFilePerm)
	if err == nil {
		return file.Close()
	}
	if !errors.Is(err, os.ErrExist) {
		return fmt.Errorf("create node database file: %w", err)
	}
	if err := os.Chmod(path, databaseFilePerm); err != nil {
		return fmt.Errorf("set node database permissions: %w", err)
	}
	file, err = os.OpenFile(path, os.O_RDWR, databaseFilePerm)
	if err != nil {
		return fmt.Errorf("open node database file: %w", err)
	}
	return file.Close()
}

// readMeta reads one meta value.
func readMeta(db *gorm.DB, key string) (string, bool, error) {
	var record nodeMeta
	err := db.Where("key = ?", key).First(&record).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("read node meta %s: %w", key, err)
	}
	return record.Value, true, nil
}

// writeMeta upserts one meta value.
func writeMeta(db *gorm.DB, key, value string) error {
	record := nodeMeta{Key: key, Value: value, UpdatedAt: time.Now().UTC()}
	err := db.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "key"}},
		DoUpdates: clause.AssignmentColumns([]string{"value", "updated_at"}),
	}).Create(&record).Error
	if err != nil {
		return fmt.Errorf("write node meta %s: %w", key, err)
	}
	return nil
}

// countRecords counts every node-owned row in the database. It is the adoption
// guard for a database that has no meta record yet.
func countRecords(db *gorm.DB) (int64, error) {
	var total int64
	for _, record := range recordModels() {
		var count int64
		if err := db.Model(record.Model).Count(&count).Error; err != nil {
			return 0, fmt.Errorf("count %s: %w", record.Name, err)
		}
		total += count
	}
	return total, nil
}
