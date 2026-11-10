package nodeserver

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/0xJacky/Nginx-UI/settings"
	"github.com/caarlos0/env/v11"
	"github.com/uozi-tech/cosy/logger"
)

// Environment variables the agent module host exports for the node nginx
// layout. The relocated handlers resolve the nginx tree through
// settings.NginxSettings, so the node bootstrap maps this environment onto that
// struct instead of loading app.ini.
const (
	envConfPath         = "NGINX_CONF_PATH"
	envConfigDir        = "NGINX_CONFIG_DIR"
	envSitesAvailable   = "NGINX_SITES_AVAILABLE"
	envSitesEnabled     = "NGINX_SITES_ENABLED"
	envStreamsAvailable = "NGINX_STREAMS_AVAILABLE"
	envStreamsEnabled   = "NGINX_STREAMS_ENABLED"
	envPIDPath          = "NGINX_PID_PATH"
	envSbinPath         = "NGINX_SBIN_PATH"
	envLogDirs          = "NGINX_LOG_DIRS"
	envAccessLogPath    = "NGINX_ACCESS_LOG_PATH"
	envErrorLogPath     = "NGINX_ERROR_LOG_PATH"
)

// defaultConfDir is the fallback nginx configuration root on a node.
const defaultConfDir = "/etc/nginx"

// nodeLayout is the directory layout read from the agent environment. The
// handler packages resolve the sibling directories from
// settings.NginxSettings.ConfigDir, which is why the bootstrap derives ConfigDir
// from the exported available directory when it is not set explicitly.
type nodeLayout struct {
	ConfPath         string
	ConfigDir        string
	SitesAvailable   string
	SitesEnabled     string
	StreamsAvailable string
	StreamsEnabled   string
}

// loadSettings maps the agent environment into settings.NginxSettings. It does
// not call settings.Init: a node module has no app.ini. Optional NGINX_UI_*
// overrides use the same variable names settings.Init would parse
// (NGINX_UI_NGINX_CONFIG_DIR and so on), applied last so an operator can
// override a host-provided value.
func loadSettings(getenv func(string) string) error {
	if getenv == nil {
		return nil
	}
	n := settings.NginxSettings
	n.ConfigPath = strings.TrimSpace(getenv(envConfPath))
	n.ConfigDir = strings.TrimSpace(getenv(envConfigDir))
	n.PIDPath = strings.TrimSpace(getenv(envPIDPath))
	n.SbinPath = strings.TrimSpace(getenv(envSbinPath))
	if raw := strings.TrimSpace(getenv(envAccessLogPath)); raw != "" {
		n.AccessLogPath = raw
	}
	if raw := strings.TrimSpace(getenv(envErrorLogPath)); raw != "" {
		n.ErrorLogPath = raw
	}
	if raw := strings.TrimSpace(getenv(envLogDirs)); raw != "" {
		n.LogDirWhiteList = splitList(raw)
	}

	layout := nodeLayout{
		ConfPath:         n.ConfigPath,
		ConfigDir:        n.ConfigDir,
		SitesAvailable:   strings.TrimSpace(getenv(envSitesAvailable)),
		SitesEnabled:     strings.TrimSpace(getenv(envSitesEnabled)),
		StreamsAvailable: strings.TrimSpace(getenv(envStreamsAvailable)),
		StreamsEnabled:   strings.TrimSpace(getenv(envStreamsEnabled)),
	}

	// The handler packages build sites-available, streams-available and the
	// other sibling paths from ConfigDir. Derive it from the exported layout
	// when the host did not export it explicitly.
	if n.ConfigDir == "" {
		switch {
		case layout.SitesAvailable != "":
			n.ConfigDir = filepath.Dir(layout.SitesAvailable)
		case layout.StreamsAvailable != "":
			n.ConfigDir = filepath.Dir(layout.StreamsAvailable)
		case layout.ConfPath != "":
			n.ConfigDir = filepath.Dir(layout.ConfPath)
		default:
			n.ConfigDir = defaultConfDir
		}
	}
	if n.ConfigPath == "" {
		n.ConfigPath = filepath.Join(n.ConfigDir, "nginx.conf")
	}

	// Optional operator overrides, matching the settings.Init environment
	// naming for the nginx section.
	if err := env.ParseWithOptions(n, env.Options{
		Prefix:                settings.EnvPrefix + "NGINX_",
		UseFieldNameByDefault: true,
	}); err != nil {
		return fmt.Errorf("parse node nginx settings: %w", err)
	}

	warnLayoutMismatch(layout, n.ConfigDir)
	return nil
}

// warnLayoutMismatch reports an exported directory tree the handlers cannot
// honor because it does not live below the resolved configuration directory.
func warnLayoutMismatch(layout nodeLayout, configDir string) {
	if configDir == "" {
		return
	}
	for _, dir := range []string{
		layout.SitesAvailable,
		layout.SitesEnabled,
		layout.StreamsAvailable,
		layout.StreamsEnabled,
		layout.ConfPath,
	} {
		if dir == "" {
			continue
		}
		if dir != configDir && !strings.HasPrefix(dir, configDir+string(filepath.Separator)) {
			logger.Warnf("node nginx directory %s is outside the resolved configuration directory %s; the handlers resolve sibling directories from the configuration directory", dir, configDir)
			return
		}
	}
}

// splitList splits a comma separated environment value and drops empty items.
func splitList(value string) []string {
	parts := strings.Split(value, ",")
	items := make([]string, 0, len(parts))
	for _, part := range parts {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			items = append(items, trimmed)
		}
	}
	return items
}
