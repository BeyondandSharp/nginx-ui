package auditmodule

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/moduleaudit"
	"github.com/gin-gonic/gin"
)

// InitRouter registers the audit read surface.
func InitRouter(r *gin.RouterGroup) {
	r.GET("audit/module-actions", AuditModuleActions)
	r.GET("audit/events", AuditEvents)
	r.GET("audit/events/export", AuditExport)
}

// AuditEvents lists recorded mutating requests, newest first. Optional
// filters: method, user_id, path (substring) and since (RFC 3339).
func AuditEvents(c *gin.Context) {
	limit, _ := strconv.Atoi(c.Query("limit"))
	if limit <= 0 || limit > 1000 {
		limit = 100
	}
	filter, ok := parseAuditFilter(c)
	if !ok {
		return
	}
	c.JSON(http.StatusOK, gin.H{"events": List(limit, filter)})
}

// AuditExport downloads the matching entries as JSONL (default) or CSV, capped
// at maxExportEntries.
func AuditExport(c *gin.Context) {
	filter, ok := parseAuditFilter(c)
	if !ok {
		return
	}
	entries := All(filter)
	filename := fmt.Sprintf("audit-%s", time.Now().UTC().Format("20060102"))
	switch c.DefaultQuery("format", "jsonl") {
	case "csv":
		c.Header("Content-Type", "text/csv; charset=utf-8")
		c.Header("Content-Disposition", fmt.Sprintf("attachment; filename=%q", filename+".csv"))
		writer := csv.NewWriter(c.Writer)
		_ = writer.Write([]string{"time", "request_id", "user_id", "ip", "method", "path", "status", "latency"})
		for _, entry := range entries {
			_ = writer.Write([]string{
				entry.Time.UTC().Format(time.RFC3339), entry.RequestID, entry.UserID, entry.IP,
				entry.Method, entry.Path, entry.Status, entry.Latency,
			})
		}
		writer.Flush()
	default:
		c.Header("Content-Type", "application/x-ndjson")
		c.Header("Content-Disposition", fmt.Sprintf("attachment; filename=%q", filename+".jsonl"))
		encoder := json.NewEncoder(c.Writer)
		for _, entry := range entries {
			_ = encoder.Encode(entry)
		}
	}
}

func parseAuditFilter(c *gin.Context) (Filter, bool) {
	filter := Filter{
		Method: c.Query("method"),
		UserID: c.Query("user_id"),
		Path:   c.Query("path"),
	}
	if since := c.Query("since"); since != "" {
		parsed, err := time.Parse(time.RFC3339, since)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"message": "since must be RFC 3339"})
			return Filter{}, false
		}
		filter.Since = parsed
	}
	return filter, true
}

// AuditModuleActions lists controller records for sensitive module actions.
func AuditModuleActions(c *gin.Context) {
	limit, _ := strconv.Atoi(c.Query("limit"))
	c.JSON(http.StatusOK, gin.H{"audits": moduleaudit.List(limit)})
}
