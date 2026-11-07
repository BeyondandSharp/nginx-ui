package coremodules

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

// DefaultRoot returns the module storage root configured for this process.
func DefaultRoot() string {
	if root := strings.TrimSpace(os.Getenv("NGINX_UI_PLUGINS_DIR")); root != "" {
		return root
	}
	return "/etc/nginx-ui/plugins"
}

// BuiltinEnabled reports whether a builtin module is installed and enabled in
// the persisted host state. A missing state file or record means the builtin
// keeps its default state, which is installed and enabled.
//
// Kernel services and cron jobs use this before the module host is created, so
// a module disabled in a previous run is not started at boot.
func BuiltinEnabled(root, name string) bool {
	raw, err := os.ReadFile(filepath.Join(root, "state.json"))
	if err != nil {
		return true
	}
	var file stateFile
	if err := json.Unmarshal(raw, &file); err != nil {
		return true
	}
	if record, ok := file.Builtins[name]; ok {
		return record.Installed && record.Enabled
	}
	return true
}
