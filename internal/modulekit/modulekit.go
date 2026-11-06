// Package modulekit is the runtime contract a module can rely on. It depends
// on the standard library only, so linking it keeps a module small.
package modulekit

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// ErrNoDataDir reports a module started outside the core module host.
var ErrNoDataDir = errors.New("NGINX_UI_MODULE_DATA_DIR is not set")

// Name returns the manifest name of the running module.
func Name() string { return strings.TrimSpace(os.Getenv("NGINX_UI_MODULE_NAME")) }

// Version returns the installed version of the running module.
func Version() string { return strings.TrimSpace(os.Getenv("NGINX_UI_MODULE_VERSION")) }

// DataDir returns the private directory of this module, creating it when
// needed. State must live here: it survives module upgrades and is removed
// only when the module is uninstalled.
func DataDir() (string, error) {
	dir := strings.TrimSpace(os.Getenv("NGINX_UI_MODULE_DATA_DIR"))
	if dir == "" {
		return "", ErrNoDataDir
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	return dir, nil
}

func documentPath(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || name == "." || name == ".." ||
		strings.ContainsAny(name, `/\`) || strings.ContainsRune(name, 0) {
		return "", fmt.Errorf("invalid document name %q", name)
	}
	dir, err := DataDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, name+".json"), nil
}

// LoadJSON decodes one document written by SaveJSON. It returns false when the
// document does not exist yet.
func LoadJSON(name string, out any) (bool, error) {
	path, err := documentPath(name)
	if err != nil {
		return false, err
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return false, fmt.Errorf("decode %s: %w", name, err)
	}
	return true, nil
}

// SaveJSON writes one document atomically.
func SaveJSON(name string, value any) error {
	path, err := documentPath(name)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// RemoveJSON deletes one document. A missing document is not an error.
func RemoveJSON(name string) error {
	path, err := documentPath(name)
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}
