package nginx_log

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/helper"
	"github.com/0xJacky/Nginx-UI/internal/modules/logstore/nginxlog"
	"github.com/0xJacky/Nginx-UI/internal/nodecontext"
	"github.com/0xJacky/Nginx-UI/internal/nodemodule"
	"github.com/gin-gonic/gin"
	"github.com/uozi-tech/cosy/logger"
)

// GetLogList returns a list of Nginx log files with their index status
func GetLogList(c *gin.Context) {
	if nodecontext.IsRuntime(c) {
		runtimeLogList(c)
		return
	}
	var filters []func(*nginx_log.NginxLogWithIndex) bool

	if logType := c.Query("type"); logType != "" {
		filters = append(filters, func(entry *nginx_log.NginxLogWithIndex) bool {
			return entry.Type == logType
		})
	}

	if name := c.Query("name"); name != "" {
		filters = append(filters, func(entry *nginx_log.NginxLogWithIndex) bool {
			return strings.Contains(entry.Name, name)
		})
	}

	if path, _ := helper.DecodePathParam(c.Query("path")); path != "" {
		filters = append(filters, func(entry *nginx_log.NginxLogWithIndex) bool {
			return strings.Contains(entry.Path, path)
		})
	}

	// Add filter for indexed status if requested
	if indexed := c.Query("indexed"); indexed != "" {
		filters = append(filters, func(entry *nginx_log.NginxLogWithIndex) bool {
			switch indexed {
			case "true":
				return entry.IndexStatus == nginx_log.IndexStatusIndexed
			case "false":
				return entry.IndexStatus == nginx_log.IndexStatusNotIndexed
			case "indexing":
				return entry.IndexStatus == nginx_log.IndexStatusIndexing
			default:
				return true
			}
		})
	}

	data := nginx_log.GetAllLogsWithIndexGrouped(filters...)

	orderBy := c.DefaultQuery("sort_by", "name")
	sort := c.DefaultQuery("order", "desc")

	data = nginx_log.SortWithIndex(orderBy, sort, data)

	// Calculate summary statistics
	totalCount := len(data)
	indexedCount := 0
	indexingCount := 0
	var totalDocuments uint64 = 0

	// Try to get total document count from modern indexer if available
	// The indexer is the source of truth for document counts.
	indexer := nginx_log.GetIndexer()
	if indexer != nil {
		stats := indexer.GetStats()
		if stats != nil {
			totalDocuments = stats.TotalDocuments
			logger.Debugf("Retrieved document count from indexer stats: %d", totalDocuments)
		}
	}

	for _, log := range data {
		switch log.IndexStatus {
		case nginx_log.IndexStatusIndexed:
			indexedCount++
			if totalDocuments == 0 {
				// Fallback to summing up document counts from the database records
				// This handles the case where the searcher might not be immediately up-to-date
				var dbCount uint64
				for _, l := range data {
					dbCount += l.DocumentCount
				}
				totalDocuments = dbCount
			}
		case nginx_log.IndexStatusIndexing:
			indexingCount++
		}
	}

	c.JSON(http.StatusOK, LogListResponse{
		Data: data,
		Summary: LogListSummary{
			TotalFiles:    totalCount,
			IndexedFiles:  indexedCount,
			IndexingFiles: indexingCount,
			DocumentCount: int(totalDocuments),
		},
	})
}

func runtimeLogList(c *gin.Context) {
	node, ok := nodecontext.Node(c)
	if !ok {
		c.JSON(http.StatusBadGateway, gin.H{"message": "runtime node context is missing"})
		return
	}
	client, err := nodecontext.Agent(c)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
		return
	}
	if err := nodemodule.Ensure(c.Request.Context(), node, client, "log-display"); err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
		return
	}
	raw, err := nodemodule.Run(c.Request.Context(), node, client, "log-display", "logs.list", nil)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
		return
	}
	var payload struct {
		Files []struct {
			Path       string `json:"path"`
			Name       string `json:"name"`
			Size       int64  `json:"size"`
			ModifiedAt string `json:"modified_at"`
			Type       string `json:"type"`
		} `json:"files"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
		return
	}
	entries := make([]*nginx_log.NginxLogWithIndex, 0, len(payload.Files))
	for _, file := range payload.Files {
		if logType := c.Query("type"); logType != "" && file.Type != logType {
			continue
		}
		modified, _ := time.Parse(time.RFC3339, file.ModifiedAt)
		entries = append(entries, &nginx_log.NginxLogWithIndex{
			Path: file.Path, Type: file.Type, Name: file.Name,
			IndexStatus:  nginx_log.IndexStatusNotIndexed,
			LastModified: modified.Unix(), LastSize: file.Size,
		})
	}
	c.JSON(http.StatusOK, LogListResponse{
		Data: entries,
		Summary: LogListSummary{
			TotalFiles: len(entries),
		},
	})
}
