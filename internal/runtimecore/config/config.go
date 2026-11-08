// Package config loads the minimal agent configuration. It intentionally does
// not use the controller's settings package: the agent must stay small and must
// not depend on GORM, Gin, or the controller's environment mapping.
package config

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"gopkg.in/ini.v1"
)

// Default values are deliberately conservative. The agent refuses to listen on
// a non-loopback address without TLS unless AllowInsecure is set explicitly.
const (
	DefaultConfigPath = "agent.ini"
	DefaultHost       = "0.0.0.0"
	DefaultPort       = 9001
	DefaultDataDir    = "/var/lib/nginx-ui-agent"
	DefaultMaxBody    = int64(16 << 20)
	DefaultTimeout    = 30 * time.Second
)

// Config is the complete agent configuration.
type Config struct {
	Server Server
	TLS    TLS
	Nginx  Nginx
	Node   Node
	Agent  Agent
}

// Server controls the inbound listener.
type Server struct {
	Host    string
	Port    int
	RunMode string
}

// TLS controls the inbound certificate. Both fields must be set together.
type TLS struct {
	CertFile string
	KeyFile  string
}

// Nginx describes the local nginx installation and the directories the agent
// is allowed to touch.
type Nginx struct {
	SbinPath            string
	ConfigDir           string
	ConfigPath          string
	PIDPath             string
	AccessLogPath       string
	ErrorLogPath        string
	SitesAvailableDir   string
	SitesEnabledDir     string
	StreamsAvailableDir string
	StreamsEnabledDir   string
	MaintenanceDir      string
	LogDirs             []string
	CertDirs            []string
	CommandTimeout      time.Duration
	RestartStrategy     string
}

// Node identifies this agent to the controller.
type Node struct {
	Name            string
	BootstrapSecret string
	DataDir         string
	InstanceID      string
}

// Agent tunes the HTTP edge.
type Agent struct {
	AllowInsecure bool
	MaxBodyBytes  int64
	// Modules enables the module host that provides the node's features. The
	// zero value is false because installed modules execute with the agent's
	// privileges; managed deployments set it to true.
	Modules bool
}

// Load reads path when it exists and then applies NGINX_UI_AGENT_* overrides.
// A missing file is not an error so a container can be configured entirely
// through environment variables.
func Load(path string) (*Config, error) {
	cfg := defaults()
	if path == "" {
		path = DefaultConfigPath
	}
	if _, err := os.Stat(path); err == nil {
		source, err := ini.LoadSources(ini.LoadOptions{AllowShadows: true}, path)
		if err != nil {
			return nil, fmt.Errorf("load agent config %s: %w", path, err)
		}
		applyINI(cfg, source)
	} else if !os.IsNotExist(err) {
		return nil, fmt.Errorf("stat agent config %s: %w", path, err)
	}
	applyEnv(cfg)
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return cfg, nil
}

func defaults() *Config {
	return &Config{
		Server: Server{Host: DefaultHost, Port: DefaultPort, RunMode: "release"},
		Node:   Node{DataDir: DefaultDataDir},
		Nginx:  Nginx{CommandTimeout: DefaultTimeout, RestartStrategy: "auto"},
		Agent:  Agent{MaxBodyBytes: DefaultMaxBody},
	}
}

func applyINI(cfg *Config, source *ini.File) {
	server := source.Section("server")
	cfg.Server.Host = stringOr(server, "host", cfg.Server.Host)
	cfg.Server.Port = intOr(server, "port", cfg.Server.Port)
	cfg.Server.RunMode = stringOr(server, "run_mode", cfg.Server.RunMode)

	tls := source.Section("tls")
	cfg.TLS.CertFile = stringOr(tls, "cert_file", cfg.TLS.CertFile)
	cfg.TLS.KeyFile = stringOr(tls, "key_file", cfg.TLS.KeyFile)

	nginx := source.Section("nginx")
	cfg.Nginx.SbinPath = stringOr(nginx, "sbin_path", cfg.Nginx.SbinPath)
	cfg.Nginx.ConfigDir = stringOr(nginx, "config_dir", cfg.Nginx.ConfigDir)
	cfg.Nginx.ConfigPath = stringOr(nginx, "config_path", cfg.Nginx.ConfigPath)
	cfg.Nginx.PIDPath = stringOr(nginx, "pid_path", cfg.Nginx.PIDPath)
	cfg.Nginx.AccessLogPath = stringOr(nginx, "access_log_path", cfg.Nginx.AccessLogPath)
	cfg.Nginx.ErrorLogPath = stringOr(nginx, "error_log_path", cfg.Nginx.ErrorLogPath)
	cfg.Nginx.SitesAvailableDir = stringOr(nginx, "sites_available_dir", cfg.Nginx.SitesAvailableDir)
	cfg.Nginx.SitesEnabledDir = stringOr(nginx, "sites_enabled_dir", cfg.Nginx.SitesEnabledDir)
	cfg.Nginx.StreamsAvailableDir = stringOr(nginx, "streams_available_dir", cfg.Nginx.StreamsAvailableDir)
	cfg.Nginx.StreamsEnabledDir = stringOr(nginx, "streams_enabled_dir", cfg.Nginx.StreamsEnabledDir)
	cfg.Nginx.MaintenanceDir = stringOr(nginx, "maintenance_dir", cfg.Nginx.MaintenanceDir)
	cfg.Nginx.LogDirs = stringsOrList(nginx, "log_dirs", cfg.Nginx.LogDirs)
	cfg.Nginx.CertDirs = stringsOrList(nginx, "cert_dirs", cfg.Nginx.CertDirs)
	cfg.Nginx.CommandTimeout = durationOr(nginx, "command_timeout", cfg.Nginx.CommandTimeout)
	cfg.Nginx.RestartStrategy = stringOr(nginx, "restart_strategy", cfg.Nginx.RestartStrategy)

	node := source.Section("node")
	cfg.Node.Name = stringOr(node, "name", cfg.Node.Name)
	cfg.Node.BootstrapSecret = stringOr(node, "bootstrap_secret", cfg.Node.BootstrapSecret)
	cfg.Node.DataDir = stringOr(node, "data_dir", cfg.Node.DataDir)
	cfg.Node.InstanceID = stringOr(node, "instance_id", cfg.Node.InstanceID)

	agent := source.Section("agent")
	cfg.Agent.AllowInsecure = boolOr(agent, "allow_insecure", cfg.Agent.AllowInsecure)
	cfg.Agent.MaxBodyBytes = int64Or(agent, "max_body_bytes", cfg.Agent.MaxBodyBytes)
	cfg.Agent.Modules = boolOr(agent, "modules", cfg.Agent.Modules)
}

func applyEnv(cfg *Config) {
	envString("SERVER_HOST", &cfg.Server.Host)
	envInt("SERVER_PORT", &cfg.Server.Port)
	envString("SERVER_RUN_MODE", &cfg.Server.RunMode)

	envString("TLS_CERT_FILE", &cfg.TLS.CertFile)
	envString("TLS_KEY_FILE", &cfg.TLS.KeyFile)

	envString("NGINX_SBIN_PATH", &cfg.Nginx.SbinPath)
	envString("NGINX_CONFIG_DIR", &cfg.Nginx.ConfigDir)
	envString("NGINX_CONFIG_PATH", &cfg.Nginx.ConfigPath)
	envString("NGINX_PID_PATH", &cfg.Nginx.PIDPath)
	envString("NGINX_ACCESS_LOG_PATH", &cfg.Nginx.AccessLogPath)
	envString("NGINX_ERROR_LOG_PATH", &cfg.Nginx.ErrorLogPath)
	envString("NGINX_SITES_AVAILABLE_DIR", &cfg.Nginx.SitesAvailableDir)
	envString("NGINX_SITES_ENABLED_DIR", &cfg.Nginx.SitesEnabledDir)
	envString("NGINX_STREAMS_AVAILABLE_DIR", &cfg.Nginx.StreamsAvailableDir)
	envString("NGINX_STREAMS_ENABLED_DIR", &cfg.Nginx.StreamsEnabledDir)
	envString("NGINX_MAINTENANCE_DIR", &cfg.Nginx.MaintenanceDir)
	envList("NGINX_LOG_DIRS", &cfg.Nginx.LogDirs)
	envList("NGINX_CERT_DIRS", &cfg.Nginx.CertDirs)
	envDuration("NGINX_COMMAND_TIMEOUT", &cfg.Nginx.CommandTimeout)
	envString("NGINX_RESTART_STRATEGY", &cfg.Nginx.RestartStrategy)

	envString("NODE_NAME", &cfg.Node.Name)
	envString("NODE_BOOTSTRAP_SECRET", &cfg.Node.BootstrapSecret)
	envString("NODE_DATA_DIR", &cfg.Node.DataDir)
	envString("NODE_INSTANCE_ID", &cfg.Node.InstanceID)

	envBool("ALLOW_INSECURE", &cfg.Agent.AllowInsecure)
	envInt64("MAX_BODY_BYTES", &cfg.Agent.MaxBodyBytes)
	envBool("MODULES", &cfg.Agent.Modules)
}

// Validate rejects configurations that would either fail at runtime or weaken
// the agent's security boundary.
func (c *Config) Validate() error {
	if c == nil {
		return fmt.Errorf("config is required")
	}
	if c.Server.Port < 1 || c.Server.Port > 65535 {
		return fmt.Errorf("server port %d is out of range", c.Server.Port)
	}
	if c.Server.Host == "" {
		return fmt.Errorf("server host is required")
	}
	if (c.TLS.CertFile == "") != (c.TLS.KeyFile == "") {
		return fmt.Errorf("tls cert_file and key_file must be set together")
	}
	if c.TLS.CertFile == "" && !c.Agent.AllowInsecure && !hostIsLoopback(c.Server.Host) {
		return fmt.Errorf("refusing plaintext listener on %s: configure TLS or set agent.allow_insecure", c.Server.Host)
	}
	if !validRestartStrategy(c.Nginx.RestartStrategy) {
		return fmt.Errorf("invalid nginx restart_strategy %q", c.Nginx.RestartStrategy)
	}
	if c.Nginx.CommandTimeout < time.Second || c.Nginx.CommandTimeout > 10*time.Minute {
		return fmt.Errorf("nginx command_timeout must be between 1s and 10m")
	}
	if c.Agent.MaxBodyBytes < 1<<20 || c.Agent.MaxBodyBytes > 128<<20 {
		return fmt.Errorf("agent max_body_bytes must be between 1 MiB and 128 MiB")
	}
	if strings.TrimSpace(c.Node.DataDir) == "" {
		return fmt.Errorf("node data_dir is required")
	}
	for _, path := range append(append([]string{}, c.Nginx.LogDirs...), c.Nginx.CertDirs...) {
		if !filepath.IsAbs(path) {
			return fmt.Errorf("directory %q must be absolute", path)
		}
	}
	for _, path := range []string{
		c.Nginx.SbinPath, c.Nginx.ConfigDir, c.Nginx.ConfigPath, c.Nginx.PIDPath,
		c.Nginx.AccessLogPath, c.Nginx.ErrorLogPath, c.Nginx.MaintenanceDir,
		c.Nginx.SitesAvailableDir, c.Nginx.SitesEnabledDir,
		c.Nginx.StreamsAvailableDir, c.Nginx.StreamsEnabledDir,
	} {
		if path != "" && !filepath.IsAbs(path) {
			return fmt.Errorf("nginx path %q must be absolute", path)
		}
	}
	return nil
}

func validRestartStrategy(value string) bool {
	switch value {
	case "", "auto", "start-stop-daemon", "signal":
		return true
	default:
		return false
	}
}

func hostIsLoopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	return ip != nil && ip.IsLoopback()
}

func envString(name string, target *string) {
	if value, ok := os.LookupEnv("NGINX_UI_AGENT_" + name); ok {
		*target = value
	}
}

func envInt(name string, target *int) {
	if value, ok := os.LookupEnv("NGINX_UI_AGENT_" + name); ok {
		if parsed, err := strconv.Atoi(strings.TrimSpace(value)); err == nil {
			*target = parsed
		}
	}
}

func envInt64(name string, target *int64) {
	if value, ok := os.LookupEnv("NGINX_UI_AGENT_" + name); ok {
		if parsed, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64); err == nil {
			*target = parsed
		}
	}
}

func envBool(name string, target *bool) {
	if value, ok := os.LookupEnv("NGINX_UI_AGENT_" + name); ok {
		if parsed, err := strconv.ParseBool(strings.TrimSpace(value)); err == nil {
			*target = parsed
		}
	}
}

func envDuration(name string, target *time.Duration) {
	if value, ok := os.LookupEnv("NGINX_UI_AGENT_" + name); ok {
		if parsed, err := time.ParseDuration(strings.TrimSpace(value)); err == nil {
			*target = parsed
		}
	}
}

func envList(name string, target *[]string) {
	if value, ok := os.LookupEnv("NGINX_UI_AGENT_" + name); ok {
		*target = splitList(value)
	}
}

func stringOr(section *ini.Section, key, fallback string) string {
	if !section.HasKey(key) {
		return fallback
	}
	value := strings.TrimSpace(section.Key(key).String())
	if value == "" {
		return fallback
	}
	return value
}

func intOr(section *ini.Section, key string, fallback int) int {
	if !section.HasKey(key) {
		return fallback
	}
	value, err := section.Key(key).Int()
	if err != nil {
		return fallback
	}
	return value
}

func int64Or(section *ini.Section, key string, fallback int64) int64 {
	if !section.HasKey(key) {
		return fallback
	}
	value, err := section.Key(key).Int64()
	if err != nil {
		return fallback
	}
	return value
}

func boolOr(section *ini.Section, key string, fallback bool) bool {
	if !section.HasKey(key) {
		return fallback
	}
	value, err := section.Key(key).Bool()
	if err != nil {
		return fallback
	}
	return value
}

func durationOr(section *ini.Section, key string, fallback time.Duration) time.Duration {
	if !section.HasKey(key) {
		return fallback
	}
	value, err := time.ParseDuration(strings.TrimSpace(section.Key(key).String()))
	if err != nil {
		return fallback
	}
	return value
}

func stringsOrList(section *ini.Section, key string, fallback []string) []string {
	if !section.HasKey(key) {
		return fallback
	}
	values := splitList(section.Key(key).String())
	if len(values) == 0 {
		return fallback
	}
	return values
}

func splitList(value string) []string {
	parts := strings.FieldsFunc(value, func(r rune) bool {
		return r == ',' || r == '\n' || r == '\r'
	})
	seen := make(map[string]struct{}, len(parts))
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if _, ok := seen[part]; ok {
			continue
		}
		seen[part] = struct{}{}
		out = append(out, part)
	}
	return out
}
