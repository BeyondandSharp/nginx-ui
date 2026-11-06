// Command nginx-files-module owns allowlisted runtime file reads, stats and
// directory listings. Writes remain out of scope until the apply module lands.
package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

type request struct {
	Action string         `json:"action"`
	Params map[string]any `json:"params"`
}

func main() {
	var req request
	if err := json.NewDecoder(os.Stdin).Decode(&req); err != nil {
		write(map[string]any{"ok": false, "error": err.Error()})
		return
	}
	path, _ := req.Params["path"].(string)
	if !allowed(path) {
		write(map[string]any{"ok": false, "error": "path is not allowlisted (roots=" + os.Getenv("NGINX_UI_FILE_ROOTS") + ")"})
		return
	}
	switch req.Action {
	case "files.read":
		data, err := os.ReadFile(path)
		if err != nil {
			write(map[string]any{"ok": false, "error": err.Error()})
			return
		}
		write(map[string]any{"ok": true, "path": path, "content": string(data)})
	case "files.stat":
		info, err := os.Stat(path)
		if err != nil {
			write(map[string]any{"ok": true, "exists": false})
			return
		}
		write(map[string]any{"ok": true, "exists": true, "path": path, "name": info.Name(), "is_dir": info.IsDir(), "size": info.Size(), "mode": info.Mode().String(), "modified_at": info.ModTime().UTC().Format("2006-01-02T15:04:05Z07:00")})
	case "files.glob":
		matches, err := filepath.Glob(path)
		if err != nil {
			write(map[string]any{"ok": false, "error": err.Error()})
			return
		}
		write(map[string]any{"ok": true, "matches": matches})
	case "files.eval_symlinks":
		resolved, err := filepath.EvalSymlinks(path)
		if err != nil {
			write(map[string]any{"ok": false, "error": err.Error()})
			return
		}
		write(map[string]any{"ok": true, "path": resolved})
	case "files.list":
		entries, err := os.ReadDir(path)
		if err != nil {
			write(map[string]any{"ok": false, "error": err.Error()})
			return
		}
		out := make([]map[string]any, 0, len(entries))
		for _, entry := range entries {
			info, err := entry.Info()
			if err != nil {
				continue
			}
			out = append(out, map[string]any{"name": entry.Name(), "is_dir": entry.IsDir(), "size": info.Size(), "mode": info.Mode().String(), "modified_at": info.ModTime().UTC().Format("2006-01-02T15:04:05Z07:00")})
		}
		write(map[string]any{"ok": true, "path": path, "entries": out})
	default:
		write(map[string]any{"ok": false, "error": "unsupported action"})
	}
}

func allowed(path string) bool {
	if path == "" {
		return false
	}
	clean := filepath.Clean(path)
	roots := []string{}
	for _, raw := range strings.Split(os.Getenv("NGINX_UI_FILE_ROOTS"), ",") {
		if strings.TrimSpace(raw) != "" {
			roots = append(roots, raw)
		}
	}
	if len(roots) == 0 {
		if conf := os.Getenv("NGINX_CONF_PATH"); conf != "" {
			roots = append(roots, filepath.Dir(conf))
		} else {
			roots = append(roots, "/etc/nginx")
		}
		roots = append(roots, "/var/log/nginx", "/etc/letsencrypt")
	}
	for _, raw := range roots {
		root := filepath.Clean(strings.TrimSpace(raw))
		if root == "." || root == "" {
			continue
		}
		if clean == root || strings.HasPrefix(clean, root+string(filepath.Separator)) {
			return true
		}
	}
	return false
}
func write(value any) { _ = json.NewEncoder(os.Stdout).Encode(value) }
