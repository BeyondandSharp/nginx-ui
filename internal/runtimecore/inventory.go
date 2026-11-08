package runtimecore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"sort"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
)

// ScanInventory lists the site and stream configuration files this shell can
// see, records them in the local store and returns them. The controller uses
// this only for an explicit import; it never flows back automatically.
func (c *Core) ScanInventory(ctx context.Context) (agentapi.Inventory, error) {
	layout := c.nginx.Layout()
	c.ensureLayout(layout)

	applied := make(map[string]AppliedFile)
	if files, err := c.store.AppliedFiles(); err == nil {
		for _, file := range files {
			applied[file.Path] = file
		}
	}
	entries := make([]agentapi.InventoryEntry, 0)
	scanFlat := func(dir, kind string) {
		if dir == "" {
			return
		}
		files, err := os.ReadDir(dir)
		if err != nil {
			return
		}
		for _, file := range files {
			if file.IsDir() || len(entries) >= 2000 {
				continue
			}
			path := filepath.Join(dir, file.Name())
			info, err := os.Lstat(path)
			if err != nil || info.IsDir() {
				continue
			}
			entry := agentapi.InventoryEntry{
				Name: file.Name(), Path: path, Kind: kind, Enabled: true,
				Size: info.Size(), Mode: fileMode(info), ModTime: info.ModTime().UTC(),
				SHA256: inventoryFileSHA256(path),
			}
			if state, ok := applied[path]; ok {
				entry.Managed = true
				entry.AppliedSHA256 = state.SHA256
				entry.Drifted = state.SHA256 != "" && entry.SHA256 != "" && state.SHA256 != entry.SHA256
			}
			entries = append(entries, entry)
		}
	}
	scan := func(availableDir, enabledDir, kind string) {
		if availableDir == "" {
			return
		}
		files, err := os.ReadDir(availableDir)
		if err != nil {
			return
		}
		for _, file := range files {
			if file.IsDir() {
				continue
			}
			path := filepath.Join(availableDir, file.Name())
			info, err := os.Lstat(path)
			if err != nil {
				continue
			}
			entry := agentapi.InventoryEntry{
				Name:    file.Name(),
				Path:    path,
				Kind:    kind,
				Enabled: enabledPathExists(enabledDir, file.Name()),
				Size:    info.Size(),
				Mode:    fileMode(info),
				ModTime: info.ModTime().UTC(),
				SHA256:  inventoryFileSHA256(path),
			}
			if state, ok := applied[path]; ok {
				entry.Managed = true
				entry.AppliedSHA256 = state.SHA256
				entry.Drifted = state.SHA256 != "" && entry.SHA256 != "" && state.SHA256 != entry.SHA256
			}
			if info.Mode()&os.ModeSymlink != 0 {
				if target, err := os.Readlink(path); err == nil {
					entry.LinkTarget = target
				}
			}
			entries = append(entries, entry)
		}
	}
	scan(layout.SitesAvailableDir, layout.SitesEnabledDir, "site")
	scan(layout.StreamsAvailableDir, layout.StreamsEnabledDir, "stream")
	scanFlat(filepath.Join(layout.ConfigDir, "snippets"), "snippet")
	scanFlat(filepath.Join(layout.ConfigDir, "nginx-ui", "access"), "access_list")
	certDirs := layout.CertDirs
	if len(c.certDirs) > 0 {
		certDirs = c.certDirs
	}
	for _, dir := range certDirs {
		scanFlat(dir, "certificate")
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].Kind != entries[j].Kind {
			return entries[i].Kind < entries[j].Kind
		}
		return entries[i].Name < entries[j].Name
	})

	if err := c.store.ReplaceInventory(entries); err != nil {
		return agentapi.Inventory{}, err
	}
	return agentapi.Inventory{Entries: entries}, nil
}

func inventoryFileSHA256(path string) string {
	file, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, io.LimitReader(file, maxReadBytes)); err != nil {
		return ""
	}
	return hex.EncodeToString(hash.Sum(nil))
}

func enabledPathExists(enabledDir, name string) bool {
	if enabledDir == "" {
		return false
	}
	_, err := os.Lstat(filepath.Join(enabledDir, name))
	return err == nil
}

func fileMode(info os.FileInfo) string {
	return "0" + modeString(info.Mode().Perm())
}

func modeString(mode os.FileMode) string {
	const digits = "01234567"
	value := uint32(mode)
	out := make([]byte, 3)
	for i := 2; i >= 0; i-- {
		out[i] = digits[value&7]
		value >>= 3
	}
	return string(out)
}
