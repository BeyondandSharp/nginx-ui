package migrate

import (
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/go-gormigrate/gormigrate/v2"
	"gorm.io/gorm"
)

// BackfillNodeKind labels every node created before node kinds existed as a
// full Nginx UI peer. Without it an existing cluster would compare an empty
// kind against the runtime branch and unexpectedly stop using the full-node
// sync path.
var BackfillNodeKind = &gormigrate.Migration{
	ID: "20261105000001",
	Migrate: func(tx *gorm.DB) error {
		if !tx.Migrator().HasTable("nodes") || !tx.Migrator().HasColumn(&model.Node{}, "kind") {
			return nil
		}
		return tx.Exec("UPDATE nodes SET kind = ? WHERE kind IS NULL OR kind = ''", model.NodeKindFull).Error
	},
}
