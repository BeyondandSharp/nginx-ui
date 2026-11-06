// Command nginx-selfcheck-module owns the runtime-node self-check task set.
package main

import (
	"bufio"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

type request struct {
	Action string         `json:"action"`
	Params map[string]any `json:"params"`
}
type message struct {
	Message string `json:"message"`
}
type report struct {
	Key         string  `json:"key"`
	Name        message `json:"name"`
	Description message `json:"description"`
	Fixable     bool    `json:"fixable"`
	Status      string  `json:"status"`
}

func main() {
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 64<<10), 4<<20)
	worker := os.Getenv("NGINX_UI_MODULE_WORKER") == "1"
	for scanner.Scan() {
		var req request
		if err := json.Unmarshal(scanner.Bytes(), &req); err != nil || req.Action != "self_check.run" {
			write([]report{})
		} else {
			write(run())
		}
		if !worker {
			return
		}
	}
}

func run() []report {
	configDir := env("NGINX_CONFIG_DIR")
	configPath := env("NGINX_CONF_PATH")
	if configDir == "" {
		configDir = filepath.Dir(configPath)
	}
	sitesAvailable := env("NGINX_SITES_AVAILABLE")
	if sitesAvailable == "" {
		sitesAvailable = filepath.Join(configDir, "sites-available")
	}
	sitesEnabled := env("NGINX_SITES_ENABLED")
	if sitesEnabled == "" {
		sitesEnabled = filepath.Join(configDir, "sites-enabled")
	}
	confD := filepath.Join(configDir, "conf.d")
	reports := []report{}
	add := func(key, name, desc, status string) {
		reports = append(reports, report{Key: key, Name: message{name}, Description: message{desc}, Status: status, Fixable: false})
	}
	status := "success"
	for _, dir := range []string{sitesAvailable, sitesEnabled} {
		if !isDir(dir) {
			status = "error"
		}
	}
	add("Directory-Sites", "Sites directory exists", "Check if the sites-available and sites-enabled directories are under the nginx configuration directory", status)
	add("NginxConf-Sites-Enabled", "Nginx.conf includes sites-enabled directory", "Check if the nginx.conf includes the sites-enabled directory", boolStatus(includes(configPath, "sites-enabled")))
	add("Directory-ConfD", "Conf.d directory exists", "Check if the conf.d directory is under the nginx configuration directory", dirStatus(confD))
	add("NginxConf-ConfD-Include", "Nginx.conf includes conf.d directory", "Check if the nginx.conf includes the conf.d directory", boolStatus(includes(configPath, "conf.d")))
	add("NginxConf-Directory", "Nginx configuration directory exists", "Check if the nginx configuration directory exists", dirStatus(configDir))
	add("NginxConf-Entry-File", "Nginx configuration entry file exists", "Check if the nginx configuration entry file exists", fileStatus(configPath))
	add("NginxPID-Path", "Nginx PID path exists", "Check if the nginx PID path exists.", fileStatus(env("NGINX_PID_PATH")))
	add("NginxSbin-Path", "Nginx sbin path exists", "Check if the nginx sbin path exists", fileStatus(env("NGINX_SBIN_PATH")))
	add("NginxAccessLog-Path", "Nginx access log path exists", "Check if the nginx access log path exists.", fileStatus(env("NGINX_ACCESS_LOG_PATH")))
	add("NginxErrorLog-Path", "Nginx error log path exists", "Check if the nginx error log path exists.", fileStatus(env("NGINX_ERROR_LOG_PATH")))
	if env("NGINX_STREAMS_AVAILABLE") != "" || env("NGINX_STREAMS_ENABLED") != "" {
		avail := env("NGINX_STREAMS_AVAILABLE")
		enabled := env("NGINX_STREAMS_ENABLED")
		s := "success"
		if !isDir(avail) || !isDir(enabled) {
			s = "error"
		}
		add("Directory-Streams", "Streams directory exists", "Check if the streams-available and streams-enabled directories are under the nginx configuration directory", s)
		add("NginxConf-Streams-Enabled", "Nginx.conf includes streams-enabled directory", "Check if the nginx.conf includes the streams-enabled directory", boolStatus(includes(configPath, "streams-enabled")))
	}
	return reports
}
func env(key string) string  { return strings.TrimSpace(os.Getenv(key)) }
func isDir(path string) bool { info, err := os.Stat(path); return err == nil && info.IsDir() }
func fileStatus(path string) string {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return "error"
	}
	return "success"
}
func dirStatus(path string) string {
	if isDir(path) {
		return "success"
	}
	return "error"
}
func boolStatus(ok bool) string {
	if ok {
		return "success"
	}
	return "error"
}
func includes(path, needle string) bool {
	data, err := os.ReadFile(path)
	return err == nil && strings.Contains(string(data), needle)
}
func write(value any) { _ = json.NewEncoder(os.Stdout).Encode(value) }

var _ = exec.LookPath
