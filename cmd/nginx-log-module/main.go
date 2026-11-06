// Command nginx-log-module is the optional raw log collector for a runtime
// agent. It only lists and reads allowlisted log files; parsing, indexing,
// search and analytics stay in the controller.
package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

type request struct {
	Action string         `json:"action"`
	Params map[string]any `json:"params"`
}

type fileInfo struct {
	Path       string `json:"path"`
	Name       string `json:"name"`
	Size       int64  `json:"size"`
	ModifiedAt string `json:"modified_at"`
	Type       string `json:"type"`
}

func main() {
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 64<<10), 4<<20)
	worker := os.Getenv("NGINX_UI_MODULE_WORKER") == "1"
	for scanner.Scan() {
		var req request
		if err := json.Unmarshal(scanner.Bytes(), &req); err != nil {
			write(map[string]any{"ok": false, "error": err.Error()})
		} else {
			write(handle(req))
		}
		if !worker {
			return
		}
	}
}

func handle(req request) map[string]any {
	switch req.Action {
	case "logs.list":
		return map[string]any{"ok": true, "files": listLogs()}
	case "logs.read":
		return readLog(req.Params)
	case "logs.info":
		return logInfo()
	case "logs.page":
		return readLogPage(req.Params)
	default:
		return map[string]any{"ok": false, "error": "unsupported action"}
	}
}

func logDirs() []string {
	raw := strings.TrimSpace(os.Getenv("NGINX_LOG_DIRS"))
	dirs := make([]string, 0)
	if raw != "" {
		for _, dir := range strings.Split(raw, ",") {
			dir = strings.TrimSpace(dir)
			if dir != "" {
				dirs = append(dirs, dir)
			}
		}
	}
	if len(dirs) == 0 {
		dirs = []string{"/var/log/nginx"}
	}
	return dirs
}

func listLogs() []fileInfo {
	seen := make(map[string]struct{})
	files := make([]fileInfo, 0)
	for _, dir := range logDirs() {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if entry.IsDir() {
				continue
			}
			path := filepath.Join(dir, entry.Name())
			if _, ok := seen[path]; ok {
				continue
			}
			info, err := entry.Info()
			if err != nil {
				continue
			}
			seen[path] = struct{}{}
			files = append(files, fileInfo{
				Path: path, Name: entry.Name(), Size: info.Size(),
				ModifiedAt: info.ModTime().UTC().Format(time.RFC3339),
				Type:       logType(entry.Name()),
			})
		}
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	return files
}

func logType(name string) string {
	lower := strings.ToLower(name)
	if strings.Contains(lower, "error") {
		return "error"
	}
	if strings.Contains(lower, "access") {
		return "access"
	}
	return "other"
}

func readLog(params map[string]any) map[string]any {
	path, _ := params["path"].(string)
	limit := int64(1000)
	if value, ok := params["limit"].(float64); ok && value > 0 {
		limit = int64(value)
	}
	if limit > 5000 {
		limit = 5000
	}
	if path == "" || !allowed(path) {
		return map[string]any{"ok": false, "error": "path is not under an allowed log directory"}
	}
	content, err := os.ReadFile(path)
	if err != nil {
		return map[string]any{"ok": false, "error": err.Error()}
	}
	lines := strings.Split(string(content), "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	if int64(len(lines)) > limit {
		lines = lines[len(lines)-int(limit):]
	}
	return map[string]any{"ok": true, "path": path, "content": strings.Join(lines, "\n")}
}

func logInfo() map[string]any {
	return map[string]any{
		"ok":              true,
		"access_log_path": envOr("NGINX_ACCESS_LOG_PATH", "/var/log/nginx/access.log"),
		"error_log_path":  envOr("NGINX_ERROR_LOG_PATH", "/var/log/nginx/error.log"),
	}
}

func envOr(key, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(key)); value != "" {
		return value
	}
	return fallback
}

// readLogPage returns one byte page of a log file. The core uses the same
// page size for every node, so a local and a remote page look identical.
func readLogPage(params map[string]any) map[string]any {
	path, _ := params["path"].(string)
	if path == "" || !allowed(path) {
		return map[string]any{"ok": false, "error": "path_not_allowed"}
	}
	page := int64(0)
	if value, ok := params["page"].(float64); ok {
		page = int64(value)
	}
	if page < 0 {
		page = 0
	}
	pageSize := int64(128 * 1024)
	if value, ok := params["page_size"].(float64); ok && value > 0 {
		pageSize = int64(value)
	}
	if pageSize > 1024*1024 {
		pageSize = 1024 * 1024
	}
	info, err := os.Stat(path)
	if err != nil {
		return map[string]any{"ok": false, "error": err.Error()}
	}
	if !info.Mode().IsRegular() {
		return map[string]any{"ok": false, "error": "not_regular_file"}
	}
	size := info.Size()
	if size == 0 {
		return map[string]any{"ok": true, "page": int64(1), "total_pages": int64(0), "size": int64(0), "content": ""}
	}
	totalPages := size / pageSize
	if size%pageSize > 0 {
		totalPages++
	}
	if page == 0 {
		page = totalPages
	}
	offset := (page - 1) * pageSize
	if offset < 0 || offset >= size {
		return map[string]any{"ok": true, "page": page, "total_pages": totalPages, "size": size, "content": ""}
	}
	length := pageSize
	if size-offset < length {
		length = size - offset
	}
	file, err := os.Open(path)
	if err != nil {
		return map[string]any{"ok": false, "error": err.Error()}
	}
	defer file.Close()
	buffer := make([]byte, length)
	n, err := file.ReadAt(buffer, offset)
	if err != nil && err != io.EOF {
		return map[string]any{"ok": false, "error": err.Error()}
	}
	return map[string]any{"ok": true, "page": page, "total_pages": totalPages, "size": size, "content": string(buffer[:n])}
}

func allowed(path string) bool {
	clean := filepath.Clean(path)
	for _, dir := range logDirs() {
		base := filepath.Clean(dir)
		if clean == base || strings.HasPrefix(clean, base+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

func write(value any) {
	_ = json.NewEncoder(os.Stdout).Encode(value)
	_ = fmt.Sprintf
}
