package nodeserver

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"

	"github.com/0xJacky/Nginx-UI/internal/access_list"
	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/0xJacky/Nginx-UI/internal/nginx"
	"github.com/0xJacky/Nginx-UI/internal/snippet"
)

// ActionInventoryList lists every inventoried nginx configuration file of the
// node. It is the node-side twin of the agent runtime inventory, so the
// controller can render the local full core and a runtime node with one shape.
const ActionInventoryList = "inventory.list"

const (
	// inventoryMaxEntries bounds one inventory response like the agent
	// scanner.
	inventoryMaxEntries = 2000
	// inventoryMaxReadBytes bounds how much of one file is hashed. A larger
	// file keeps a partial hash, exactly like the agent scanner.
	inventoryMaxReadBytes = 2 << 20
)

// InventoryListResult is the inventory.list response. The entries use the
// agent inventory shape so a controller can return them unchanged.
type InventoryListResult struct {
	OK      bool                      `json:"ok"`
	Entries []agentapi.InventoryEntry `json:"entries"`
}

// InventoryList scans the node nginx configuration layout and returns the files
// an explicit import can adopt. The kinds and directories mirror the agent
// runtime inventory: sites and streams pair their available directory with the
// enabled symlink directory, snippets and access lists are flat, and
// certificates are the files of the conventional ssl directory.
//
// The module environment carries no certificate directory list (the agent
// config's cert_dirs is not exported to the module host), so the scanner uses
// the conventional <config>/ssl directory only instead of guessing another
// location.
//
// A missing directory is an empty inventory, not an error, so a fresh node can
// answer the read before its nginx tree exists. Directories are scanned one
// level deep, entries are sorted by kind and then name, and the response is
// bounded like the agent scanner.
func (s *Store) InventoryList(ctx context.Context) (InventoryListResult, error) {
	if err := loadSettings(s.getenv); err != nil {
		return InventoryListResult{}, fmt.Errorf("load node nginx layout: %w", err)
	}
	entries := make([]agentapi.InventoryEntry, 0)
	entries = appendPairedInventory(entries,
		nginx.GetConfPath("sites-available"), nginx.GetConfPath("sites-enabled"), "site")
	entries = appendPairedInventory(entries,
		nginx.GetConfPath("streams-available"), nginx.GetConfPath("streams-enabled"), "stream")
	entries = appendFlatInventory(entries, snippet.Dir(), "snippet")
	entries = appendFlatInventory(entries, access_list.Dir(), "access_list")
	entries = appendFlatInventory(entries, nginx.GetConfPath("ssl"), "certificate")
	sort.SliceStable(entries, func(i, j int) bool {
		if entries[i].Kind != entries[j].Kind {
			return entries[i].Kind < entries[j].Kind
		}
		return entries[i].Name < entries[j].Name
	})
	return InventoryListResult{OK: true, Entries: entries}, nil
}

// appendPairedInventory appends the files of availableDir and reports the
// matching entry of enabledDir as their enabled state. A directory that cannot
// be read contributes no entry; the caller reports an empty inventory instead.
func appendPairedInventory(entries []agentapi.InventoryEntry, availableDir, enabledDir, kind string) []agentapi.InventoryEntry {
	if availableDir == "" {
		return entries
	}
	files, err := os.ReadDir(availableDir)
	if err != nil {
		return entries
	}
	for _, file := range files {
		if len(entries) >= inventoryMaxEntries {
			break
		}
		if file.IsDir() {
			continue
		}
		path := filepath.Join(availableDir, file.Name())
		info, err := os.Lstat(path)
		if err != nil || info.IsDir() {
			continue
		}
		entry := newInventoryEntry(path, file.Name(), kind, info)
		entry.Enabled = inventoryPathExists(enabledDir, file.Name())
		entries = append(entries, entry)
	}
	return entries
}

// appendFlatInventory appends the files of one directory. Every file of a flat
// directory (snippets, access lists, certificates) counts as enabled, matching
// the agent scanner.
func appendFlatInventory(entries []agentapi.InventoryEntry, dir, kind string) []agentapi.InventoryEntry {
	if dir == "" {
		return entries
	}
	files, err := os.ReadDir(dir)
	if err != nil {
		return entries
	}
	for _, file := range files {
		if len(entries) >= inventoryMaxEntries {
			break
		}
		if file.IsDir() {
			continue
		}
		path := filepath.Join(dir, file.Name())
		info, err := os.Lstat(path)
		if err != nil || info.IsDir() {
			continue
		}
		entry := newInventoryEntry(path, file.Name(), kind, info)
		entry.Enabled = true
		entries = append(entries, entry)
	}
	return entries
}

// newInventoryEntry describes one file with the agent inventory fields. No
// applied/drift state is set: the node inventory is a read of the filesystem,
// not a comparison with an apply journal.
func newInventoryEntry(path, name, kind string, info os.FileInfo) agentapi.InventoryEntry {
	entry := agentapi.InventoryEntry{
		Name:    name,
		Path:    path,
		Kind:    kind,
		Size:    info.Size(),
		Mode:    fmt.Sprintf("0%03o", info.Mode().Perm()),
		ModTime: info.ModTime().UTC(),
		SHA256:  inventoryFileSHA256(path),
	}
	if info.Mode()&os.ModeSymlink != 0 {
		if target, err := os.Readlink(path); err == nil {
			entry.LinkTarget = target
		}
	}
	return entry
}

// inventoryFileSHA256 hashes at most inventoryMaxReadBytes of a file. An
// unreadable file keeps an empty hash instead of failing the inventory.
func inventoryFileSHA256(path string) string {
	file, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, io.LimitReader(file, inventoryMaxReadBytes)); err != nil {
		return ""
	}
	return hex.EncodeToString(hash.Sum(nil))
}

// inventoryPathExists reports whether dir/name exists, including a symlink.
func inventoryPathExists(dir, name string) bool {
	if dir == "" {
		return false
	}
	_, err := os.Lstat(filepath.Join(dir, name))
	return err == nil
}
