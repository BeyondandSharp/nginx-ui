package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestLoadDefaultsWhenFileMissing(t *testing.T) {
	cfg, err := Load(filepath.Join(t.TempDir(), "missing.ini"))
	if err == nil {
		t.Fatalf("expected validation error for the default non-loopback listener without TLS, got %+v", cfg)
	}
}

func TestLoadINIAndEnvOverrides(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "agent.ini")
	content := `
[server]
host = 127.0.0.1
port = 9443
[tls]
cert_file = /etc/nginx-ui-agent/tls.crt
key_file = /etc/nginx-ui-agent/tls.key
[nginx]
sbin_path = /usr/sbin/nginx
config_dir = /etc/nginx
log_dirs = /var/log/nginx, /var/log/nginx/extra
cert_dirs = /etc/nginx/ssl
command_timeout = 45s
restart_strategy = signal
[node]
name = edge-1
bootstrap_secret = secret
data_dir = /var/lib/nginx-ui-agent
[agent]
max_body_bytes = 33554432
`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.Server.Port != 9443 || cfg.Server.Host != "127.0.0.1" {
		t.Fatalf("server = %+v", cfg.Server)
	}
	if cfg.Nginx.CommandTimeout != 45*time.Second || cfg.Nginx.RestartStrategy != "signal" {
		t.Fatalf("nginx = %+v", cfg.Nginx)
	}
	if len(cfg.Nginx.LogDirs) != 2 || cfg.Nginx.LogDirs[1] != "/var/log/nginx/extra" {
		t.Fatalf("log dirs = %v", cfg.Nginx.LogDirs)
	}
	if cfg.Agent.MaxBodyBytes != 32<<20 {
		t.Fatalf("max body = %d", cfg.Agent.MaxBodyBytes)
	}

	t.Setenv("NGINX_UI_AGENT_SERVER_PORT", "9099")
	t.Setenv("NGINX_UI_AGENT_NODE_NAME", "edge-env")
	t.Setenv("NGINX_UI_AGENT_MAX_BODY_BYTES", "1048576")
	cfg, err = Load(path)
	if err != nil {
		t.Fatalf("load with env: %v", err)
	}
	if cfg.Server.Port != 9099 || cfg.Node.Name != "edge-env" || cfg.Agent.MaxBodyBytes != 1<<20 {
		t.Fatalf("env overrides not applied: %+v %+v %d", cfg.Server, cfg.Node, cfg.Agent.MaxBodyBytes)
	}
}

func TestValidate(t *testing.T) {
	base := func() *Config {
		cfg := defaults()
		cfg.Node.DataDir = t.TempDir()
		cfg.Server.Host = "127.0.0.1"
		cfg.Agent.AllowInsecure = true
		return cfg
	}

	if err := base().Validate(); err != nil {
		t.Fatalf("valid baseline rejected: %v", err)
	}

	cases := map[string]func(*Config){
		"port":                      func(c *Config) { c.Server.Port = 0 },
		"tls pair":                  func(c *Config) { c.TLS.CertFile = "/tmp/cert" },
		"plaintext public listener": func(c *Config) { c.Server.Host = "0.0.0.0"; c.Agent.AllowInsecure = false },
		"restart strategy":          func(c *Config) { c.Nginx.RestartStrategy = "kill" },
		"timeout":                   func(c *Config) { c.Nginx.CommandTimeout = 0 },
		"max body":                  func(c *Config) { c.Agent.MaxBodyBytes = 1 },
		"relative log dir":          func(c *Config) { c.Nginx.LogDirs = []string{"logs"} },
		"relative nginx path":       func(c *Config) { c.Nginx.SbinPath = "nginx" },
		"empty data dir":            func(c *Config) { c.Node.DataDir = "" },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			cfg := base()
			mutate(cfg)
			if err := cfg.Validate(); err == nil {
				t.Fatalf("expected validation error for %+v", cfg)
			}
		})
	}
}

func TestLoopbackPlaintextIsAllowed(t *testing.T) {
	cfg := defaults()
	cfg.Node.DataDir = t.TempDir()
	cfg.Server.Host = "127.0.0.1"
	if err := cfg.Validate(); err != nil {
		t.Fatalf("loopback plaintext rejected: %v", err)
	}
}
