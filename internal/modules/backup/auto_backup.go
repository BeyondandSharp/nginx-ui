package backupmodule

import (
	"errors"
	"net/http"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/backup"
	"github.com/0xJacky/Nginx-UI/internal/cron"
	internalmcp "github.com/0xJacky/Nginx-UI/internal/mcp"
	backupstore "github.com/0xJacky/Nginx-UI/internal/modules/backup/store"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/gin-gonic/gin"
	"github.com/spf13/cast"
	"github.com/uozi-tech/cosy"
	"github.com/uozi-tech/cosy/logger"
	cosyModel "github.com/uozi-tech/cosy/model"
	cosySettings "github.com/uozi-tech/cosy/settings"
)

type redactedAutoBackup struct {
	model.Model
	Name             string             `json:"name"`
	BackupType       model.BackupType   `json:"backup_type"`
	StorageType      model.StorageType  `json:"storage_type"`
	BackupPath       string             `json:"backup_path"`
	StoragePath      string             `json:"storage_path"`
	CronExpression   string             `json:"cron_expression"`
	Enabled          bool               `json:"enabled"`
	RetentionCount   int                `json:"retention_count"`
	LastBackupTime   *time.Time         `json:"last_backup_time"`
	LastBackupStatus model.BackupStatus `json:"last_backup_status"`
	LastBackupError  string             `json:"last_backup_error"`
	S3Endpoint       string             `json:"s3_endpoint"`
	S3Bucket         string             `json:"s3_bucket"`
	S3Region         string             `json:"s3_region"`
}

func redactAutoBackup(autoBackup *model.AutoBackup) redactedAutoBackup {
	return redactedAutoBackup{
		Model:            autoBackup.Model,
		Name:             autoBackup.Name,
		BackupType:       autoBackup.BackupType,
		StorageType:      autoBackup.StorageType,
		BackupPath:       autoBackup.BackupPath,
		StoragePath:      autoBackup.StoragePath,
		CronExpression:   autoBackup.CronExpression,
		Enabled:          autoBackup.Enabled,
		RetentionCount:   autoBackup.RetentionCount,
		LastBackupTime:   autoBackup.LastBackupTime,
		LastBackupStatus: autoBackup.LastBackupStatus,
		LastBackupError:  autoBackup.LastBackupError,
		S3Endpoint:       autoBackup.S3Endpoint,
		S3Bucket:         autoBackup.S3Bucket,
		S3Region:         autoBackup.S3Region,
	}
}

// GetAutoBackupList retrieves a paginated list of auto backup configurations.
// This endpoint supports fuzzy search by backup name and filtering by backup type and enabled status.
//
// Query Parameters:
//   - page: Page number for pagination
//   - page_size: Number of items per page
//   - name: Fuzzy search filter for backup name
//   - backup_type: Filter by backup type (nginx_config/nginx_ui_config/both_config/custom_dir)
//   - enabled: Filter by enabled status (true/false)
//
// Response: Paginated list of auto backup configurations
func GetAutoBackupList(c *gin.Context) {
	page := cast.ToInt(c.Query("page"))
	if page < 1 {
		page = 1
	}
	pageSize := cosySettings.AppSettings.PageSize
	if raw := c.Query("page_size"); raw != "" {
		if parsed := cast.ToInt(raw); parsed > 0 {
			pageSize = parsed
		}
	}
	if pageSize <= 0 {
		pageSize = 20
	}
	filters := backupstore.Filters{
		NameLike:         c.Query("name"),
		BackupType:       c.Query("backup_type"),
		StorageType:      c.Query("storage_type"),
		LastBackupStatus: c.Query("last_backup_status"),
	}
	if raw := c.Query("enabled"); raw != "" {
		enabled := cast.ToBool(raw)
		filters.Enabled = &enabled
	}
	jobs, total, err := backupstore.List(c.Request.Context(), page, pageSize, filters)
	if errors.Is(err, backupstore.ErrUnavailable) || errors.Is(err, backupstore.ErrDisabled) {
		legacyAutoBackupList(c)
		return
	}
	if err != nil {
		cosy.ErrHandler(c, err)
		return
	}
	var data any = jobs
	if internalmcp.IsServiceTokenRequest(c) {
		redacted := make([]redactedAutoBackup, 0, len(jobs))
		for index := range jobs {
			redacted = append(redacted, redactAutoBackup(&jobs[index]))
		}
		data = redacted
	}
	c.JSON(http.StatusOK, cosyModel.DataList{
		Data: data,
		Pagination: cosyModel.Pagination{
			Total: total, PerPage: pageSize, CurrentPage: page,
			TotalPages: cosyModel.TotalPage(total, pageSize),
		},
	})
}

func legacyAutoBackupList(c *gin.Context) {
	core := cosy.Core[model.AutoBackup](c).
		SetFussy("name").
		SetEqual("backup_type", "enabled", "storage_type", "last_backup_status")
	if internalmcp.IsServiceTokenRequest(c) {
		core.SetTransformer(redactAutoBackup)
	}
	core.PagingList()
}

// CreateAutoBackup creates a new auto backup configuration with comprehensive validation.
// This endpoint validates all required fields, path permissions, and S3 configuration.
//
// Request Body: AutoBackup model with required fields
// Response: Created auto backup configuration
type autoBackupCreatePayload struct {
	Name              string            `json:"name" binding:"required"`
	BackupType        model.BackupType  `json:"backup_type" binding:"required"`
	StorageType       model.StorageType `json:"storage_type" binding:"required"`
	BackupPath        string            `json:"backup_path"`
	StoragePath       string            `json:"storage_path" binding:"required"`
	CronExpression    string            `json:"cron_expression" binding:"required"`
	Enabled           *bool             `json:"enabled"`
	RetentionCount    int               `json:"retention_count" binding:"omitempty,min=0"`
	S3Endpoint        string            `json:"s3_endpoint"`
	S3AccessKeyID     string            `json:"s3_access_key_id"`
	S3SecretAccessKey string            `json:"s3_secret_access_key"`
	S3Bucket          string            `json:"s3_bucket"`
	S3Region          string            `json:"s3_region"`
}

type autoBackupModifyPayload struct {
	Name              *string            `json:"name"`
	BackupType        *model.BackupType  `json:"backup_type"`
	StorageType       *model.StorageType `json:"storage_type"`
	BackupPath        *string            `json:"backup_path"`
	StoragePath       *string            `json:"storage_path"`
	CronExpression    *string            `json:"cron_expression"`
	Enabled           *bool              `json:"enabled"`
	RetentionCount    *int               `json:"retention_count"`
	S3Endpoint        *string            `json:"s3_endpoint"`
	S3AccessKeyID     *string            `json:"s3_access_key_id"`
	S3SecretAccessKey *string            `json:"s3_secret_access_key"`
	S3Bucket          *string            `json:"s3_bucket"`
	S3Region          *string            `json:"s3_region"`
}

func CreateAutoBackup(c *gin.Context) {
	var body autoBackupCreatePayload
	if !cosy.BindAndValid(c, &body) {
		return
	}
	enabled := true
	if body.Enabled != nil {
		enabled = *body.Enabled
	}
	job := &model.AutoBackup{
		Name: body.Name, BackupType: body.BackupType, StorageType: body.StorageType,
		BackupPath: body.BackupPath, StoragePath: body.StoragePath, CronExpression: body.CronExpression,
		Enabled: enabled, RetentionCount: body.RetentionCount,
		S3Endpoint: body.S3Endpoint, S3AccessKeyID: body.S3AccessKeyID,
		S3SecretAccessKey: body.S3SecretAccessKey, S3Bucket: body.S3Bucket, S3Region: body.S3Region,
	}
	if err := backup.ValidateAutoBackupConfig(job); err != nil {
		cosy.ErrHandler(c, err)
		return
	}
	created, err := backupstore.PutAutoBackup(c.Request.Context(), job)
	if errors.Is(err, backupstore.ErrUnavailable) || errors.Is(err, backupstore.ErrDisabled) {
		createAutoBackupDirect(c, job)
		return
	}
	if err != nil {
		cosy.ErrHandler(c, err)
		return
	}
	if created.Enabled {
		if err := cron.AddAutoBackupJob(created.ID, created.CronExpression); err != nil {
			cosy.ErrHandler(c, err)
			return
		}
	}
	c.JSON(http.StatusOK, created)
}

func createAutoBackupDirect(c *gin.Context, job *model.AutoBackup) {
	db := model.UseDB()
	if db == nil {
		cosy.ErrHandler(c, errors.New("database is not initialized"))
		return
	}
	if err := db.Create(job).Error; err != nil {
		cosy.ErrHandler(c, err)
		return
	}
	if job.Enabled {
		if err := cron.AddAutoBackupJob(job.ID, job.CronExpression); err != nil {
			cosy.ErrHandler(c, err)
			return
		}
	}
	c.JSON(http.StatusOK, job)
}

// GetAutoBackup retrieves a single auto backup configuration by ID.
//
// Path Parameters:
//   - id: Auto backup configuration ID
//
// Response: Auto backup configuration details
func GetAutoBackup(c *gin.Context) {
	id := cast.ToUint64(c.Param("id"))
	job, err := backupstore.Get(c.Request.Context(), id)
	if errors.Is(err, backupstore.ErrUnavailable) || errors.Is(err, backupstore.ErrDisabled) {
		core := cosy.Core[model.AutoBackup](c)
		if internalmcp.IsServiceTokenRequest(c) {
			core.SetTransformer(redactAutoBackup)
		}
		core.Get()
		return
	}
	if err != nil {
		cosy.ErrHandler(c, err)
		return
	}
	if internalmcp.IsServiceTokenRequest(c) {
		c.JSON(http.StatusOK, redactAutoBackup(job))
		return
	}
	c.JSON(http.StatusOK, job)
}

// ModifyAutoBackup updates an existing auto backup configuration with validation.
// This endpoint performs the same validation as creation for modified fields.
//
// Path Parameters:
//   - id: Auto backup configuration ID
//
// Request Body: Partial AutoBackup model with fields to update
// Response: Updated auto backup configuration
func ModifyAutoBackup(c *gin.Context) {
	var body autoBackupModifyPayload
	if !cosy.BindAndValid(c, &body) {
		return
	}
	id := cast.ToUint64(c.Param("id"))
	job, err := backupstore.Get(c.Request.Context(), id)
	if errors.Is(err, backupstore.ErrUnavailable) || errors.Is(err, backupstore.ErrDisabled) {
		modifyAutoBackupDirect(c, id, body)
		return
	}
	if err != nil {
		cosy.ErrHandler(c, err)
		return
	}
	applyAutoBackupPayload(job, body)
	if err := backup.ValidateAutoBackupConfig(job); err != nil {
		cosy.ErrHandler(c, err)
		return
	}
	updated, err := backupstore.PutAutoBackup(c.Request.Context(), job)
	if err != nil {
		cosy.ErrHandler(c, err)
		return
	}
	if updated.Enabled {
		if err := cron.UpdateAutoBackupJob(updated.ID, updated.CronExpression); err != nil {
			cosy.ErrHandler(c, err)
			return
		}
	} else if err := cron.RemoveAutoBackupJob(updated.ID); err != nil {
		cosy.ErrHandler(c, err)
		return
	}
	c.JSON(http.StatusOK, updated)
}

func applyAutoBackupPayload(job *model.AutoBackup, body autoBackupModifyPayload) {
	if body.Name != nil {
		job.Name = *body.Name
	}
	if body.BackupType != nil {
		job.BackupType = *body.BackupType
	}
	if body.StorageType != nil {
		job.StorageType = *body.StorageType
	}
	if body.BackupPath != nil {
		job.BackupPath = *body.BackupPath
	}
	if body.StoragePath != nil {
		job.StoragePath = *body.StoragePath
	}
	if body.CronExpression != nil {
		job.CronExpression = *body.CronExpression
	}
	if body.Enabled != nil {
		job.Enabled = *body.Enabled
	}
	if body.RetentionCount != nil {
		job.RetentionCount = *body.RetentionCount
	}
	if body.S3Endpoint != nil {
		job.S3Endpoint = *body.S3Endpoint
	}
	if body.S3AccessKeyID != nil {
		job.S3AccessKeyID = *body.S3AccessKeyID
	}
	if body.S3SecretAccessKey != nil {
		job.S3SecretAccessKey = *body.S3SecretAccessKey
	}
	if body.S3Bucket != nil {
		job.S3Bucket = *body.S3Bucket
	}
	if body.S3Region != nil {
		job.S3Region = *body.S3Region
	}
}

func modifyAutoBackupDirect(c *gin.Context, id uint64, body autoBackupModifyPayload) {
	db := model.UseDB()
	if db == nil {
		cosy.ErrHandler(c, errors.New("database is not initialized"))
		return
	}
	var job model.AutoBackup
	if err := db.First(&job, id).Error; err != nil {
		cosy.ErrHandler(c, err)
		return
	}
	applyAutoBackupPayload(&job, body)
	if err := backup.ValidateAutoBackupConfig(&job); err != nil {
		cosy.ErrHandler(c, err)
		return
	}
	if err := db.Save(&job).Error; err != nil {
		cosy.ErrHandler(c, err)
		return
	}
	if job.Enabled {
		if err := cron.UpdateAutoBackupJob(job.ID, job.CronExpression); err != nil {
			cosy.ErrHandler(c, err)
			return
		}
	} else if err := cron.RemoveAutoBackupJob(job.ID); err != nil {
		cosy.ErrHandler(c, err)
		return
	}
	c.JSON(http.StatusOK, &job)
}

// DestroyAutoBackup deletes an auto backup configuration and removes its cron job.
// This endpoint ensures proper cleanup of both database records and scheduled tasks.
//
// Path Parameters:
//   - id: Auto backup configuration ID
//
// Response: Success confirmation
func DestroyAutoBackup(c *gin.Context) {
	id := cast.ToUint64(c.Param("id"))
	// Remove cron job before deleting the backup task, as the legacy path did.
	if err := cron.RemoveAutoBackupJob(id); err != nil {
		logger.Errorf("Failed to remove auto backup job %d: %v", id, err)
	}
	err := backupstore.DeleteAutoBackup(c.Request.Context(), id)
	if errors.Is(err, backupstore.ErrUnavailable) || errors.Is(err, backupstore.ErrDisabled) {
		cosy.Core[model.AutoBackup](c).BeforeExecuteHook(func(ctx *cosy.Ctx[model.AutoBackup]) {
			if err := cron.RemoveAutoBackupJob(ctx.Model.ID); err != nil {
				logger.Errorf("Failed to remove auto backup job %d: %v", ctx.Model.ID, err)
			}
		}).Destroy()
		return
	}
	if err != nil {
		cosy.ErrHandler(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

// TestS3Connection tests the S3 connection for auto backup configuration.
// This endpoint allows users to verify their S3 settings before saving the configuration.
//
// Request Body: AutoBackup model with S3 configuration
// Response: Success confirmation or error details
func TestS3Connection(c *gin.Context) {
	var autoBackup model.AutoBackup
	if !cosy.BindAndValid(c, &autoBackup) {
		return
	}

	// Validate S3 configuration
	if err := backup.ValidateS3Config(&autoBackup); err != nil {
		cosy.ErrHandler(c, err)
		return
	}

	// Test S3 connection
	if err := backup.TestS3ConnectionForConfig(&autoBackup); err != nil {
		cosy.ErrHandler(c, err)
		return
	}

	c.JSON(http.StatusOK, gin.H{"message": "S3 connection test successful"})
}

// RunAutoBackup immediately executes a saved auto backup configuration.
// The enabled flag only controls cron scheduling and does not prevent a manual run.
func RunAutoBackup(c *gin.Context) {
	autoBackup, err := backup.GetAutoBackupByID(cast.ToUint64(c.Param("id")))
	if err != nil {
		cosy.ErrHandler(c, err)
		return
	}

	if err := backup.ExecuteAutoBackup(autoBackup); err != nil {
		cosy.ErrHandler(c, err)
		return
	}

	c.JSON(http.StatusOK, gin.H{"message": "Auto backup completed successfully"})
}

// RestoreAutoBackup restores a soft-deleted auto backup configuration.
// This endpoint restores the backup configuration and re-registers the cron job if enabled.
//
// Path Parameters:
//   - id: Auto backup configuration ID to restore
//
// Response: Success confirmation
func RestoreAutoBackup(c *gin.Context) {
	var autoBackup model.AutoBackup
	if err := c.ShouldBindUri(&autoBackup); err != nil {
		cosy.ErrHandler(c, err)
		return
	}

	// Restore the backup configuration
	if err := backup.RestoreAutoBackup(autoBackup.ID); err != nil {
		cosy.ErrHandler(c, err)
		return
	}

	// Get the restored backup configuration to check if it's enabled
	restoredBackup, err := backup.GetAutoBackupByID(autoBackup.ID)
	if err != nil {
		logger.Errorf("Failed to get restored auto backup %d: %v", autoBackup.ID, err)
	} else if restoredBackup.Enabled {
		// Register cron job if the backup is enabled
		if err := cron.AddAutoBackupJob(restoredBackup.ID, restoredBackup.CronExpression); err != nil {
			logger.Errorf("Failed to add auto backup job %d after restore: %v", restoredBackup.ID, err)
		}
	}

	c.JSON(http.StatusOK, gin.H{"message": "Auto backup restored successfully"})
}
