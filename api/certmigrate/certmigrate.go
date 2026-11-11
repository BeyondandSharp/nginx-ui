// Package certmigrate exposes the administrator D3 certificate material
// migration.
package certmigrate

import (
	"errors"
	"io"
	"net/http"

	"github.com/0xJacky/Nginx-UI/internal/moduleaudit"
	certmigration "github.com/0xJacky/Nginx-UI/internal/modules/certstore/certmigrate"
	"github.com/gin-gonic/gin"
	"github.com/uozi-tech/cosy"
	"github.com/uozi-tech/cosy/logger"
)

// runMigration is the package seam the handler test replaces. The default runs
// the bulk material migration.
var runMigration = certmigration.Run

// migrateRequest is the body of a migration call. A missing body is a valid
// request and means a real run.
type migrateRequest struct {
	DryRun bool `json:"dry_run"`
}

// Migrate walks every controller certificate and copies the certificate
// material to the node that owns it.
//
// The route is an administrator action: it writes private keys into node
// databases, so it runs behind the interactive-user, secure-session and demo
// gates. A dry run only probes the owner records. The response reports a
// per-certificate status and never carries certificate material.
func Migrate(c *gin.Context) {
	var request migrateRequest
	if err := c.ShouldBindJSON(&request); err != nil && !errors.Is(err, io.EOF) {
		c.JSON(http.StatusBadRequest, gin.H{
			"message": "invalid certificate material migration request",
		})
		return
	}
	result, err := runMigration(c.Request.Context(), certmigration.Options{DryRun: request.DryRun})
	if err != nil {
		cosy.ErrHandler(c, err)
		return
	}
	moduleaudit.Record(certmigration.ModuleName, certmigration.ActionMaterialMigrate)
	logger.Infof("Certificate material migration: dry_run=%t checked=%d migrated=%d already_present=%d failed=%d skipped=%d",
		result.DryRun, result.Checked, result.Migrated, result.AlreadyPresent, result.Failed, result.Skipped)
	c.JSON(http.StatusOK, result)
}
