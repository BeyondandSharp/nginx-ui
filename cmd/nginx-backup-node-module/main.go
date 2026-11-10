// Command nginx-backup-node-module creates and serves node-local nginx/config
// snapshots. Archives stay below NGINX_UI_MODULE_DATA_DIR; the controller only
// requests creation, listing or a download.
package main

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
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

func main() {
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 0, 64<<10), 8<<20)
	worker := os.Getenv("NGINX_UI_MODULE_WORKER") == "1"
	for scanner.Scan() {
		var req request
		if err := json.Unmarshal(scanner.Bytes(), &req); err != nil {
			write(map[string]any{"error": "invalid request"})
		} else {
			write(handle(req))
		}
		if !worker {
			return
		}
	}
}

func handle(req request) any {
	switch req.Action {
	case "backup.create":
		return create(req.Params)
	case "backup.list":
		return list()
	case "backup.read":
		name, _ := req.Params["name"].(string)
		data, err := os.ReadFile(filepath.Join(backupDir(), filepath.Base(name)))
		if err != nil {
			return map[string]any{"error": err.Error()}
		}
		return map[string]any{"name": filepath.Base(name), "content": base64.StdEncoding.EncodeToString(data)}
	default:
		return map[string]any{"error": "unsupported action " + req.Action}
	}
}

func backupDir() string {
	dir := filepath.Join(os.Getenv("NGINX_UI_MODULE_DATA_DIR"), "backups")
	if os.Getenv("NGINX_UI_MODULE_DATA_DIR") == "" {
		dir = filepath.Join(".", "backups")
	}
	_ = os.MkdirAll(dir, 0o700)
	return dir
}

func create(params map[string]any) any {
	paths := make([]string, 0)
	if raw, ok := params["paths"].([]any); ok {
		for _, item := range raw {
			if value, ok := item.(string); ok && strings.TrimSpace(value) != "" {
				paths = append(paths, value)
			}
		}
	}
	if len(paths) == 0 {
		if value := strings.TrimSpace(os.Getenv("NGINX_CONFIG_DIR")); value != "" {
			paths = append(paths, value)
		}
	}
	if len(paths) == 0 {
		return map[string]any{"error": "no backup paths configured"}
	}
	name := fmt.Sprintf("nginx-backup-%s.tar.gz", time.Now().UTC().Format("20060102-150405"))
	path := filepath.Join(backupDir(), name)
	file, err := os.Create(path)
	if err != nil {
		return map[string]any{"error": err.Error()}
	}
	gz := gzip.NewWriter(file)
	tw := tar.NewWriter(gz)
	for _, root := range paths {
		err = filepath.Walk(root, func(item string, info os.FileInfo, walkErr error) error {
			if walkErr != nil || info == nil {
				return nil
			}
			header, headerErr := tar.FileInfoHeader(info, "")
			if headerErr != nil {
				return nil
			}
			header.Name = item
			if err := tw.WriteHeader(header); err != nil {
				return err
			}
			if info.Mode().IsRegular() {
				f, err := os.Open(item)
				if err != nil {
					return nil
				}
				_, _ = io.Copy(tw, f)
				_ = f.Close()
			}
			return nil
		})
		if err != nil {
			break
		}
	}
	if err == nil {
		err = tw.Close()
	}
	if closeErr := gz.Close(); err == nil {
		err = closeErr
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		_ = os.Remove(path)
		return map[string]any{"error": err.Error()}
	}
	data, _ := os.ReadFile(path)
	sum := sha256.Sum256(data)
	info, _ := os.Stat(path)
	return map[string]any{"name": name, "size": info.Size(), "sha256": hex.EncodeToString(sum[:])}
}

func list() any {
	entries, _ := os.ReadDir(backupDir())
	items := make([]map[string]any, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		items = append(items, map[string]any{"name": entry.Name(), "size": info.Size(), "modified": info.ModTime().UTC().Format(time.RFC3339)})
	}
	sort.Slice(items, func(a, b int) bool { return items[a]["name"].(string) > items[b]["name"].(string) })
	return map[string]any{"backups": items}
}

func write(value any) { _ = json.NewEncoder(os.Stdout).Encode(value) }
