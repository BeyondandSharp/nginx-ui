package nodeserver

import (
	"context"
	"fmt"
	"os"

	"gorm.io/gorm"
)

// Status is the db.status response. Counts is the record count per node-owned
// table and doubles as the controller-side seed marker: once it is non-zero the
// controller knows the node slice exists.
type Status struct {
	OK            bool             `json:"ok"`
	Path          string           `json:"path"`
	NodeKey       string           `json:"node_key"`
	Module        string           `json:"module"`
	SchemaVersion string           `json:"schema_version"`
	Mode          string           `json:"mode"`
	Size          int64            `json:"size"`
	Counts        map[string]int64 `json:"counts"`
}

// Status reports the database location, its file mode, the record counts and
// the module schema version.
func (s *Store) Status(ctx context.Context) (Status, error) {
	info, err := os.Stat(s.path)
	if err != nil {
		return Status{}, fmt.Errorf("stat node database: %w", err)
	}
	counts := make(map[string]int64, len(recordModels()))
	for _, record := range recordModels() {
		var count int64
		if err := s.db.WithContext(ctx).Model(record.Model).Count(&count).Error; err != nil {
			return Status{}, fmt.Errorf("count %s: %w", record.Name, err)
		}
		counts[record.Name] = count
	}
	return Status{
		OK:            true,
		Path:          s.path,
		NodeKey:       s.nodeKey,
		Module:        ModuleName,
		SchemaVersion: SchemaVersion,
		Mode:          info.Mode().String(),
		Size:          info.Size(),
		Counts:        counts,
	}, nil
}

// ResetResult is the db.reset response.
type ResetResult struct {
	OK     bool             `json:"ok"`
	Path   string           `json:"path"`
	Counts map[string]int64 `json:"counts"`
}

// Reset removes every node-owned record from this node's database. It is a
// test and debug action: the node key, the module meta record and the schema
// stay in place, so the database can be seeded again immediately.
func (s *Store) Reset(ctx context.Context) (ResetResult, error) {
	counts := make(map[string]int64, len(recordModels()))
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// Delete the tables that reference another record first; foreign keys
		// are off but the order keeps the action correct if a future schema
		// turns them on.
		order := []string{"config_backups", "configs", "site_health_alert_states", "site_configs", "certificates", "upstream_configs", "access_lists", "streams", "sites", "namespaces"}
		models := make(map[string]any, len(recordModels()))
		for _, record := range recordModels() {
			models[record.Name] = record.Model
		}
		for _, name := range order {
			result := tx.Unscoped().Where("1 = 1").Delete(models[name])
			if result.Error != nil {
				return fmt.Errorf("reset %s: %w", name, result.Error)
			}
			counts[name] = result.RowsAffected
		}
		return nil
	})
	if err != nil {
		return ResetResult{}, err
	}
	return ResetResult{OK: true, Path: s.path, Counts: counts}, nil
}
