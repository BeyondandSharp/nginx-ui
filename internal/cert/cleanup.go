package cert

import (
	"context"
	"errors"

	certstorestore "github.com/0xJacky/Nginx-UI/internal/modules/certstore/store"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/uozi-tech/cosy/logger"
	"gorm.io/gorm"
)

// SweepStalePending converts any pending cert records to failure.
// Called at server startup: a process restart kills in-flight issuance,
// leaving the WebSocket client with no way to receive a terminal status.
// Any record still marked pending at boot is by definition orphaned.
func SweepStalePending() error {
	db := model.UseDB()
	if db == nil {
		return nil
	}

	var ids []uint64
	if err := db.Model(&model.Cert{}).
		Where("status = ?", model.CertStatusPending).
		Pluck("id", &ids).Error; err != nil {
		logger.Errorf("SweepStalePending: %v", err)
		return err
	}
	if len(ids) == 0 {
		return nil
	}

	converted := 0
	for _, id := range ids {
		if _, err := certstorestore.UpdateCertificate(context.Background(), id, func(stored *model.Cert) {
			stored.Status = model.CertStatusFailure
			stored.LastError = "Server restarted during issuance"
		}); err != nil {
			if errors.Is(err, certstorestore.ErrUnavailable) || errors.Is(err, certstorestore.ErrDisabled) {
				return sweepStalePendingDirect(db)
			}
			logger.Errorf("SweepStalePending: %v", err)
			return err
		}
		converted++
	}
	if converted > 0 {
		logger.Infof("SweepStalePending: converted %d pending cert(s) to failure", converted)
	}
	return nil
}

// sweepStalePendingDirect is the bulk fallback used before the certificate
// provider is registered.
func sweepStalePendingDirect(db *gorm.DB) error {
	result := db.Model(&model.Cert{}).
		Where("status = ?", model.CertStatusPending).
		Updates(map[string]any{
			"status":     model.CertStatusFailure,
			"last_error": "Server restarted during issuance",
		})
	if result.Error != nil {
		logger.Errorf("SweepStalePending: %v", result.Error)
		return result.Error
	}
	if result.RowsAffected > 0 {
		logger.Infof("SweepStalePending: converted %d pending cert(s) to failure", result.RowsAffected)
	}
	return nil
}
