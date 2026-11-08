// Package backupmodule holds the backup handler package. The backup and
// auto-backup HTTP API ships as the nginx-backup-module controller artifact,
// which links this package as a transitional bridge. The archive service, the
// restore code (including POST /api/restore and POST /api/setup/restore) and
// the auto-backup cron/runner stay core-owned: a restore replaces the
// application database and files and restarts this process, so it must run in
// the core, and the cron runner needs a resident scheduler.
package backupmodule

import (
	"github.com/0xJacky/Nginx-UI/internal/middleware"
	"github.com/gin-gonic/gin"
)

// InitRouter mounts the in-core backup and restore routes. The controller
// router registers the moved routes explicitly with the dispatch wrapper, so
// this is the runtime-node fallback and the handler test mount. The archive
// service and the restore code stay core-owned: a restore replaces the
// application database and files and restarts this process.
func InitRouter(r *gin.RouterGroup) {
	// A backup archive carries the crypto secret and every stored credential,
	// and a restore can rewrite app.ini wholesale. Both stay closed in demo mode.
	r.GET("/backup", middleware.AuthRequired(), middleware.RequireSecureSession(), middleware.RejectInDemo(), CreateBackup)
	// Restoring the application database also replaces interactive accounts.
	r.POST("/restore", middleware.AuthRequired(), middleware.RequireInteractiveUser(), middleware.RequireSecureSession(), middleware.RejectInDemo(), middleware.EncryptedForm(), RestoreBackup)
}

func InitSetupRouter(r *gin.RouterGroup) {
	r.POST("restore", middleware.EncryptedForm(), RestoreBackup)
}

// InitAutoBackupRouter mounts the auto-backup HTTP API with the caller gates the
// in-core handlers had. The core router registers the same routes explicitly
// with the dispatch wrapper, so this helper is kept for the core handler tests
// and for the runtime-node fallback contract.
func InitAutoBackupRouter(r *gin.RouterGroup) {
	r.GET("/auto_backup", GetAutoBackupList)
	r.GET("/auto_backup/:id", GetAutoBackup)
	o := r.Group("", middleware.RequireSecureSession())
	{
		o.POST("/auto_backup", CreateAutoBackup)
		o.POST("/auto_backup/:id", ModifyAutoBackup)
		o.DELETE("/auto_backup/:id", DestroyAutoBackup)
		o.PATCH("/auto_backup/:id", middleware.RejectInDemo(), RestoreAutoBackup)
		// Running a job and testing S3 both reach an external endpoint.
		o.POST("/auto_backup/:id/run", middleware.RejectInDemo(), RunAutoBackup)
		o.POST("/auto_backup/test_s3", middleware.RejectInDemo(), TestS3Connection)
	}
}

// InitArtifactRouter mounts the HTTP routes that may run inside the controller
// artifact process: the backup archive download and the auto-backup
// configuration API. The controller applies authentication, the secure-session
// step-up gate and the demo refusal before it dispatches an action, so the
// artifact registers bare handlers. POST /api/restore and POST
// /api/setup/restore are deliberately not mounted: they replace the application
// database and files and restart the core, so they stay core-owned.
func InitArtifactRouter(r *gin.RouterGroup) {
	r.GET("/backup", CreateBackup)

	r.GET("/auto_backup", GetAutoBackupList)
	r.GET("/auto_backup/:id", GetAutoBackup)
	r.POST("/auto_backup", CreateAutoBackup)
	r.POST("/auto_backup/:id", ModifyAutoBackup)
	r.DELETE("/auto_backup/:id", DestroyAutoBackup)
	// Restoring here only un-deletes a soft-deleted auto-backup configuration;
	// it does not replace application data or restart the process.
	r.PATCH("/auto_backup/:id", RestoreAutoBackup)
	// Running a job and testing S3 both reach an external endpoint.
	r.POST("/auto_backup/:id/run", RunAutoBackup)
	r.POST("/auto_backup/test_s3", TestS3Connection)
}
