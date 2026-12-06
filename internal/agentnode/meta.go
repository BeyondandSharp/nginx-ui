package agentnode

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/0xJacky/Nginx-UI/model"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// SiteMeta is the controller-side metadata of one site on a standalone agent
// node. An agent has no database, so the description and the basic/advanced
// editor mode live in the controller.
type SiteMeta struct {
	Description string
	Advanced    bool
}

// SiteMetaFor returns the metadata stored for one site of a node. A site
// without metadata returns the zero value, which is the default an agent site
// starts from.
func SiteMetaFor(ctx context.Context, nodeID uint64, name string) (SiteMeta, error) {
	db, err := metaDatabase()
	if err != nil {
		return SiteMeta{}, err
	}
	if nodeID == 0 || name == "" {
		return SiteMeta{}, nil
	}
	var record model.AgentSiteMeta
	err = db.WithContext(ctx).
		Where("node_id = ? AND name = ?", nodeID, name).
		First(&record).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return SiteMeta{}, nil
	}
	if err != nil {
		return SiteMeta{}, fmt.Errorf("read site metadata: %w", err)
	}
	return SiteMeta{Description: record.Description, Advanced: record.Advanced}, nil
}

// SaveSiteMeta stores the metadata of one site of a node, creating the row on
// first save.
func SaveSiteMeta(ctx context.Context, nodeID uint64, name string, meta SiteMeta) error {
	db, err := metaDatabase()
	if err != nil {
		return err
	}
	if nodeID == 0 || name == "" {
		return errors.New("a site metadata row needs a node id and a site name")
	}
	now := time.Now()
	record := model.AgentSiteMeta{
		Model:       model.Model{UpdatedAt: now},
		NodeID:      nodeID,
		Name:        name,
		Description: meta.Description,
		Advanced:    meta.Advanced,
	}
	err = db.WithContext(ctx).Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "node_id"}, {Name: "name"}},
		DoUpdates: clause.Assignments(map[string]any{
			"description": meta.Description,
			"advanced":    meta.Advanced,
			"updated_at":  now,
		}),
	}).Create(&record).Error
	if err != nil {
		return fmt.Errorf("save site metadata: %w", err)
	}
	return nil
}

// SocketEnabled reports whether the availability checker probes one upstream
// socket of a node. A socket without a stored row is enabled.
func SocketEnabled(ctx context.Context, nodeID uint64, socket string) (bool, error) {
	db, err := metaDatabase()
	if err != nil {
		return false, err
	}
	if nodeID == 0 || socket == "" {
		return true, nil
	}
	var record model.AgentUpstreamSocket
	err = db.WithContext(ctx).
		Where("node_id = ? AND socket = ?", nodeID, socket).
		First(&record).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("read upstream socket metadata: %w", err)
	}
	return record.Enabled, nil
}

// SetSocketEnabled stores whether the availability checker probes one upstream
// socket of a node.
func SetSocketEnabled(ctx context.Context, nodeID uint64, socket string, enabled bool) error {
	db, err := metaDatabase()
	if err != nil {
		return err
	}
	if nodeID == 0 || socket == "" {
		return errors.New("an upstream socket row needs a node id and a socket")
	}
	now := time.Now()
	record := model.AgentUpstreamSocket{
		Model:   model.Model{UpdatedAt: now},
		NodeID:  nodeID,
		Socket:  socket,
		Enabled: enabled,
	}
	err = db.WithContext(ctx).Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "node_id"}, {Name: "socket"}},
		DoUpdates: clause.Assignments(map[string]any{
			"enabled":    enabled,
			"updated_at": now,
		}),
	}).Create(&record).Error
	if err != nil {
		return fmt.Errorf("save upstream socket metadata: %w", err)
	}
	return nil
}

// metaDatabase returns the current database, or an error when the controller
// has not been initialized yet.
func metaDatabase() (*gorm.DB, error) {
	db := model.UseDB()
	if db == nil {
		return nil, errors.New("the controller database is unavailable")
	}
	return db, nil
}
