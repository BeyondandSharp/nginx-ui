package nginx_log

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/nodecontext"
	"github.com/0xJacky/Nginx-UI/internal/nodemodule"
	"github.com/0xJacky/Nginx-UI/settings"
	"github.com/gin-gonic/gin"
)

// GetLogList lists the visible log files. The controller only discovers local
// files or asks the node's log-display module; index metadata comes from the
// node log-index module.
func GetLogList(c *gin.Context) {
	if nodecontext.IsRuntime(c) {
		runtimeLogList(c)
		return
	}
	entries := localLogEntries()
	mergeIndexStatus(c, entries)
	entries = filterAndSortEntries(c, entries)
	c.JSON(http.StatusOK, LogListResponse{
		Data:    entries,
		Summary: summarizeEntries(entries),
	})
}

func localLogEntries() []*LogEntry {
	dirs := make([]string, 0)
	for _, dir := range settings.NginxSettings.LogDirWhiteList {
		if trimmed := strings.TrimSpace(dir); trimmed != "" {
			dirs = append(dirs, trimmed)
		}
	}
	for _, path := range []string{settings.NginxSettings.AccessLogPath, settings.NginxSettings.ErrorLogPath} {
		if trimmed := strings.TrimSpace(path); trimmed != "" {
			dirs = append(dirs, filepath.Dir(trimmed))
		}
	}
	if len(dirs) == 0 {
		dirs = append(dirs, "/var/log/nginx")
	}
	seen := make(map[string]struct{})
	entries := make([]*LogEntry, 0)
	for _, dir := range dirs {
		items, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, item := range items {
			if item.IsDir() {
				continue
			}
			path := filepath.Join(dir, item.Name())
			if _, ok := seen[path]; ok {
				continue
			}
			info, err := item.Info()
			if err != nil {
				continue
			}
			seen[path] = struct{}{}
			entries = append(entries, &LogEntry{
				Path: path, Name: item.Name(), Type: logType(item.Name()),
				IndexStatus: "not_indexed", LastModified: info.ModTime().Unix(),
				LastSize: info.Size(), IsCompressed: strings.HasSuffix(strings.ToLower(item.Name()), ".gz"),
			})
		}
	}
	sort.Slice(entries, func(a, b int) bool { return entries[a].Path < entries[b].Path })
	return entries
}

func logType(name string) string {
	lower := strings.ToLower(name)
	switch {
	case strings.Contains(lower, "error"):
		return "error"
	case strings.Contains(lower, "access"):
		return "access"
	default:
		return "other"
	}
}

type indexStatusPayload struct {
	Files []struct {
		Path        string `json:"path"`
		Documents   int64  `json:"documents"`
		IndexedAt   int64  `json:"indexed_at"`
		IndexedSize int64  `json:"indexed_size"`
		Status      string `json:"status"`
	} `json:"files"`
}

func mergeIndexStatus(c *gin.Context, entries []*LogEntry) {
	var status indexStatusPayload
	if !runLogIndexAction(c, "index.status", map[string]any{}, &status) {
		return
	}
	byPath := make(map[string]struct {
		Documents int64
		IndexedAt int64
		Status    string
	}, len(status.Files))
	for _, file := range status.Files {
		byPath[file.Path] = struct {
			Documents int64
			IndexedAt int64
			Status    string
		}{file.Documents, file.IndexedAt, file.Status}
	}
	for _, entry := range entries {
		meta, ok := byPath[entry.Path]
		if !ok {
			continue
		}
		entry.LastIndexed = meta.IndexedAt
		entry.DocumentCount = uint64(meta.Documents)
		if meta.Documents > 0 {
			entry.IndexStatus = "indexed"
		} else if meta.Status != "" {
			entry.IndexStatus = meta.Status
		}
	}
}

func filterAndSortEntries(c *gin.Context, entries []*LogEntry) []*LogEntry {
	logTypeFilter := c.Query("type")
	statusFilter := c.Query("index_status")
	filtered := entries[:0]
	for _, entry := range entries {
		if logTypeFilter != "" && entry.Type != logTypeFilter {
			continue
		}
		if statusFilter != "" && entry.IndexStatus != statusFilter {
			continue
		}
		filtered = append(filtered, entry)
	}
	orderBy := c.Query("order_by")
	sortOrder := c.Query("sort")
	sort.SliceStable(filtered, func(a, b int) bool {
		left, right := filtered[a], filtered[b]
		var less bool
		switch orderBy {
		case "size":
			less = left.LastSize < right.LastSize
		case "modified":
			less = left.LastModified < right.LastModified
		case "path":
			less = left.Path < right.Path
		default:
			less = left.Name < right.Name
		}
		if strings.EqualFold(sortOrder, "desc") {
			return !less
		}
		return less
	})
	return filtered
}

func summarizeEntries(entries []*LogEntry) LogListSummary {
	summary := LogListSummary{TotalFiles: len(entries)}
	for _, entry := range entries {
		switch entry.IndexStatus {
		case "indexed":
			summary.IndexedFiles++
			summary.DocumentCount += int(entry.DocumentCount)
		case "indexing":
			summary.IndexingFiles++
		}
	}
	return summary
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
	entries := make([]*LogEntry, 0, len(payload.Files))
	for _, file := range payload.Files {
		modified, _ := time.Parse(time.RFC3339, file.ModifiedAt)
		entries = append(entries, &LogEntry{
			Path: file.Path, Type: file.Type, Name: file.Name,
			IndexStatus: "not_indexed", LastModified: modified.Unix(), LastSize: file.Size,
		})
	}
	mergeIndexStatus(c, entries)
	entries = filterAndSortEntries(c, entries)
	c.JSON(http.StatusOK, LogListResponse{
		Data:    entries,
		Summary: summarizeEntries(entries),
	})
}
