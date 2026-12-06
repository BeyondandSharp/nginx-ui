package main

import (
	"bufio"
	"crypto/rand"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// agentConfig holds the few settings the standalone agent needs. It reads the
// same app.ini the full binary uses, so an existing node configuration keeps
// working when the agent replaces the full binary.
type agentConfig struct {
	ConfPath string
	DataDir  string

	ServerHost string
	ServerPort int

	NodeName       string
	NodeSecret     string
	NodeInstanceID string

	NginxConfigDir     string
	NginxSbinPath      string
	NginxReloadCmd     string
	NginxRestartCmd    string
	NginxTestConfigCmd string
	NginxPIDPath       string
	NginxAccessLogPath string
	NginxErrorLogPath  string

	// NginxLogDirWhiteList lists extra directories whose nginx log files the
	// read-only log endpoints may serve ([nginx] LogDirWhiteList, comma
	// separated). It is merged with the directories of the default access and
	// error logs and the nginx prefix's logs directory by logPathAllowed.
	NginxLogDirWhiteList []string

	// ServiceRestartCmd restarts the agent's own service after a successful
	// binary replacement ([node] ServiceRestartCmd). It must never restart
	// nginx: enforceServiceRestartGuard rejects commands that touch it.
	ServiceRestartCmd string

	// AgentUpgradeDeadlineSeconds bounds how long the watchdog waits for the
	// new binary to report the target version before rolling back
	// ([node] AgentUpgradeDeadlineSeconds, default 120, range 30-600).
	AgentUpgradeDeadlineSeconds int

	// AllowLegacyUpgrade accepts the legacy shared secret for the upgrade
	// endpoints ([node] AllowLegacyUpgrade). Development only.
	AllowLegacyUpgrade bool
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

// loadConfig reads the ini file and fills the agent configuration.
func loadConfig(path string) (*agentConfig, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	file, err := os.Open(abs)
	if err != nil {
		return nil, err
	}
	defer file.Close()

	values := map[string]map[string]string{}
	section := ""
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, ";") || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			section = strings.ToLower(strings.TrimSpace(line[1 : len(line)-1]))
			if _, ok := values[section]; !ok {
				values[section] = map[string]string{}
			}
			continue
		}
		idx := strings.Index(line, "=")
		if idx < 0 || section == "" {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(line[:idx]))
		value := strings.TrimSpace(line[idx+1:])
		value = strings.Trim(value, "\"")
		values[section][key] = value
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}

	get := func(sec, key string) string {
		if m, ok := values[sec]; ok {
			return m[key]
		}
		return ""
	}

	cfg := &agentConfig{
		ConfPath:           abs,
		DataDir:            filepath.Dir(abs),
		ServerHost:         get("server", "host"),
		NodeName:           get("node", "name"),
		NodeSecret:         get("node", "secret"),
		NodeInstanceID:     firstNonEmpty(get("node", "instanceid"), get("node", "instance_id")),
		NginxConfigDir:     get("nginx", "configdir"),
		NginxSbinPath:      get("nginx", "sbinpath"),
		NginxReloadCmd:     get("nginx", "reloadcmd"),
		NginxRestartCmd:    get("nginx", "restartcmd"),
		NginxTestConfigCmd: get("nginx", "testconfigcmd"),
		NginxPIDPath:       get("nginx", "pidpath"),
		NginxAccessLogPath: get("nginx", "accesslogpath"),
		NginxErrorLogPath:  get("nginx", "errorlogpath"),

		NginxLogDirWhiteList: parseIniList(get("nginx", "logdirwhitelist")),

		ServiceRestartCmd: get("node", "servicerestartcmd"),
	}
	cfg.AgentUpgradeDeadlineSeconds = parseUpgradeDeadlineSeconds(get("node", "agentupgradedeadlineseconds"))
	cfg.AllowLegacyUpgrade = parseIniBool(get("node", "allowlegacyupgrade"))
	if strings.TrimSpace(cfg.ServiceRestartCmd) == "" {
		cfg.ServiceRestartCmd = defaultServiceRestartCmd
	}
	if port := get("server", "port"); port != "" {
		if parsed, err := strconv.Atoi(port); err == nil && parsed > 0 {
			cfg.ServerPort = parsed
		}
	}
	if cfg.ServerPort == 0 {
		cfg.ServerPort = 9000
	}
	if cfg.ServerHost == "" {
		cfg.ServerHost = "0.0.0.0"
	}
	return cfg, nil
}

// parseIniList splits a comma separated ini value the way the controller's
// settings package does (comma delimiter, entries trimmed, empty entries
// dropped). The controller stores LogDirWhiteList as a []string, which the ini
// mapper fills from one comma separated value.
func parseIniList(value string) []string {
	if strings.TrimSpace(value) == "" {
		return nil
	}
	parts := strings.Split(value, ",")
	items := make([]string, 0, len(parts))
	for _, part := range parts {
		if part = strings.TrimSpace(part); part != "" {
			items = append(items, part)
		}
	}
	if len(items) == 0 {
		return nil
	}
	return items
}

func parseIniBool(value string) bool {
	parsed, err := strconv.ParseBool(strings.TrimSpace(value))
	return err == nil && parsed
}

func parseUpgradeDeadlineSeconds(value string) int {
	value = strings.TrimSpace(value)
	if value == "" {
		return defaultUpgradeDeadlineSeconds
	}
	parsed, err := strconv.Atoi(value)
	if err != nil {
		return defaultUpgradeDeadlineSeconds
	}
	if parsed < minUpgradeDeadlineSeconds {
		return minUpgradeDeadlineSeconds
	}
	if parsed > maxUpgradeDeadlineSeconds {
		return maxUpgradeDeadlineSeconds
	}
	return parsed
}

// ensureNodeIdentity generates the node secret and instance id when the
// configuration does not carry them yet, and writes them back so the controller
// can be pointed at a stable identity.
func ensureNodeIdentity(cfg *agentConfig) error {
	changed := false
	if cfg.NodeSecret == "" {
		secret, err := newUUID()
		if err != nil {
			return err
		}
		cfg.NodeSecret = secret
		if err := setIniKey(cfg.ConfPath, "node", "Secret", secret); err != nil {
			return err
		}
		changed = true
	}
	if cfg.NodeInstanceID == "" {
		id, err := newUUID()
		if err != nil {
			return err
		}
		cfg.NodeInstanceID = id
		if err := setIniKey(cfg.ConfPath, "node", "InstanceID", id); err != nil {
			return err
		}
		changed = true
	}
	if changed {
		fmt.Fprintln(os.Stderr, "agent: generated node identity in", cfg.ConfPath)
	}
	return nil
}

// setIniKey replaces or appends a key inside a section, keeping the rest of the
// file untouched.
func setIniKey(path, section, key, value string) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	lines := strings.Split(string(raw), "\n")
	sectionHeader := "[" + section + "]"
	inSection := false
	replaced := false
	insertAt := -1

	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]") {
			if inSection && !replaced {
				insertAt = i
			}
			inSection = strings.EqualFold(trimmed, sectionHeader)
			continue
		}
		if !inSection {
			continue
		}
		if trimmed != "" {
			insertAt = i + 1
		}
		idx := strings.Index(trimmed, "=")
		if idx < 0 {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(trimmed[:idx]), key) {
			lines[i] = key + " = " + value
			replaced = true
		}
	}
	if inSection && !replaced && insertAt < 0 {
		insertAt = len(lines)
	}

	if !replaced {
		entry := key + " = " + value
		if insertAt >= 0 {
			lines = append(lines[:insertAt], append([]string{entry}, lines[insertAt:]...)...)
		} else {
			if len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) != "" {
				lines = append(lines, "")
			}
			lines = append(lines, sectionHeader, entry)
		}
	}

	content := strings.Join(lines, "\n")
	if !strings.HasSuffix(content, "\n") {
		content += "\n"
	}
	return os.WriteFile(path, []byte(content), 0o600)
}

// newUUID returns a random RFC 4122 version 4 identifier.
func newUUID() (string, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	buf[6] = (buf[6] & 0x0f) | 0x40
	buf[8] = (buf[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", buf[0:4], buf[4:6], buf[6:8], buf[8:10], buf[10:16]), nil
}
