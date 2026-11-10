// Command nginx-geolite-module owns the GeoLite2 city database on a node. The
// controller only asks for status or triggers a download; the database never
// leaves the node.
package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ulikunitz/xz"
)

const downloadURL = "http://cloud.nginxui.com/geolite/GeoLite2-City.mmdb.xz"

type request struct {
	Action string         `json:"action"`
	Params map[string]any `json:"params"`
}

type status struct {
	Exists       bool   `json:"exists"`
	Path         string `json:"path"`
	Size         int64  `json:"size"`
	LastModified string `json:"last_modified"`
}

func main() {
	if os.Getenv("NGINX_UI_PLUGIN") != "" {
		runDownload()
		return
	}
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 0, 64<<10), 4<<20)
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
	if req.Action == "http" {
		path, _ := req.Params["path"].(string)
		if strings.TrimSuffix(path, "/") == "/api/geolite/status" {
			return currentStatus()
		}
		return map[string]string{"error": "not found"}
	}
	switch req.Action {
	case "geolite.status":
		return currentStatus()
	case "geolite.download":
		if err := download(); err != nil {
			return map[string]string{"error": err.Error()}
		}
		return currentStatus()
	default:
		return map[string]string{"error": "unsupported action " + req.Action}
	}
}

func dataDir() string {
	dir := strings.TrimSpace(os.Getenv("NGINX_UI_MODULE_DATA_DIR"))
	if dir == "" {
		dir = filepath.Join(".", "geolite")
	}
	_ = os.MkdirAll(dir, 0o700)
	return dir
}

func dbPath() string { return filepath.Join(dataDir(), "GeoLite2-City.mmdb") }
func xzPath() string { return filepath.Join(dataDir(), "GeoLite2-City.mmdb.xz") }

func currentStatus() status {
	payload := status{Path: dbPath()}
	info, err := os.Stat(payload.Path)
	if err != nil || info.IsDir() {
		return payload
	}
	payload.Exists = true
	payload.Size = info.Size()
	payload.LastModified = info.ModTime().UTC().Format(time.RFC3339)
	return payload
}

func download() error {
	resp, err := http.Get(downloadURL)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download status %d", resp.StatusCode)
	}
	tmp := xzPath() + ".tmp"
	file, err := os.Create(tmp)
	if err != nil {
		return err
	}
	if _, err := io.Copy(file, resp.Body); err != nil {
		file.Close()
		os.Remove(tmp)
		return err
	}
	if err := file.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	compressed, err := os.Open(tmp)
	if err != nil {
		return err
	}
	defer compressed.Close()
	reader, err := xz.NewReader(compressed)
	if err != nil {
		return err
	}
	out, err := os.Create(dbPath() + ".tmp")
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, reader); err != nil {
		out.Close()
		os.Remove(out.Name())
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	if err := os.Rename(out.Name(), dbPath()); err != nil {
		return err
	}
	_ = os.Remove(tmp)
	return nil
}

func runDownload() {
	encoder := json.NewEncoder(os.Stdout)
	send := func(kind, message string, progress float64) {
		_ = encoder.Encode(map[string]any{"status": kind, "progress": progress, "message": message})
	}
	send("info", "Starting download...", 0)
	if err := download(); err != nil {
		send("error", "Download failed: "+err.Error(), 0)
		return
	}
	send("info", "Download complete", 100)
}

func write(value any) { _ = json.NewEncoder(os.Stdout).Encode(value) }
