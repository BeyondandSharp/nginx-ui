package plugins

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/nginx"
)

type moduleFileInfo struct {
	name    string
	size    int64
	mode    os.FileMode
	modTime time.Time
	isDir   bool
}

func (m moduleFileInfo) Name() string       { return m.name }
func (m moduleFileInfo) Size() int64        { return m.size }
func (m moduleFileInfo) Mode() os.FileMode  { return m.mode }
func (m moduleFileInfo) ModTime() time.Time { return m.modTime }
func (m moduleFileInfo) IsDir() bool        { return m.isDir }
func (m moduleFileInfo) Sys() any           { return nil }

type moduleDirEntry struct{ info os.FileInfo }

func (d moduleDirEntry) Name() string               { return d.info.Name() }
func (d moduleDirEntry) IsDir() bool                { return d.info.IsDir() }
func (d moduleDirEntry) Type() os.FileMode          { return d.info.Mode().Type() }
func (d moduleDirEntry) Info() (os.FileInfo, error) { return d.info, nil }

// EnableLocalReadHooks is opt-in because a one-shot module process per read is
// significantly more expensive than a local syscall. Set
// NGINX_UI_LOCAL_MODULE_READS=true to route reads through nginx-files.
func EnableLocalReadHooks() {
	if os.Getenv("NGINX_UI_LOCAL_MODULE_READS") != "true" {
		return
	}
	nginx.SetLocalReadHooks(
		func(path string) ([]byte, error) {
			raw, err := RunLocalFiles(context.Background(), "files.read", map[string]any{"path": path})
			if err != nil {
				return nil, err
			}
			var result struct {
				OK      bool   `json:"ok"`
				Content string `json:"content"`
			}
			if err := json.Unmarshal(raw, &result); err != nil || !result.OK {
				return nil, fmt.Errorf("local files module rejected read")
			}
			return []byte(result.Content), nil
		},
		func(path string) (os.FileInfo, error) {
			raw, err := RunLocalFiles(context.Background(), "files.stat", map[string]any{"path": path})
			if err != nil {
				return nil, err
			}
			var result struct {
				OK     bool   `json:"ok"`
				Exists bool   `json:"exists"`
				Name   string `json:"name"`
				Size   int64  `json:"size"`
				IsDir  bool   `json:"is_dir"`
			}
			if err := json.Unmarshal(raw, &result); err != nil || !result.OK {
				return nil, fmt.Errorf("local files module rejected stat")
			}
			if !result.Exists {
				return nil, os.ErrNotExist
			}
			mode := os.FileMode(0o644)
			if result.IsDir {
				mode = 0o755
			}
			return moduleFileInfo{name: result.Name, size: result.Size, mode: mode, isDir: result.IsDir}, nil
		},
		func(path string) ([]os.DirEntry, error) {
			raw, err := RunLocalFiles(context.Background(), "files.list", map[string]any{"path": path})
			if err != nil {
				return nil, err
			}
			var result struct {
				OK      bool `json:"ok"`
				Entries []struct {
					Name  string `json:"name"`
					Size  int64  `json:"size"`
					IsDir bool   `json:"is_dir"`
				} `json:"entries"`
			}
			if err := json.Unmarshal(raw, &result); err != nil || !result.OK {
				return nil, fmt.Errorf("local files module rejected list")
			}
			entries := make([]os.DirEntry, 0, len(result.Entries))
			for _, entry := range result.Entries {
				mode := os.FileMode(0o644)
				if entry.IsDir {
					mode = 0o755
				}
				entries = append(entries, moduleDirEntry{info: moduleFileInfo{name: entry.Name, size: entry.Size, mode: mode, isDir: entry.IsDir}})
			}
			return entries, nil
		},
	)
}

// EnableLocalPathHooks installs glob/eval helpers when local module reads are enabled.
func EnableLocalPathHooks() {
	if os.Getenv("NGINX_UI_LOCAL_MODULE_READS") != "true" {
		return
	}
	nginx.SetLocalPathHooks(
		func(pattern string) ([]string, error) {
			raw, err := RunLocalFiles(context.Background(), "files.glob", map[string]any{"path": pattern})
			if err != nil {
				return nil, err
			}
			var result struct {
				OK      bool     `json:"ok"`
				Matches []string `json:"matches"`
			}
			if err := json.Unmarshal(raw, &result); err != nil || !result.OK {
				return nil, fmt.Errorf("local files module rejected glob")
			}
			return result.Matches, nil
		},
		func(path string) (string, error) {
			raw, err := RunLocalFiles(context.Background(), "files.eval_symlinks", map[string]any{"path": path})
			if err != nil {
				return "", err
			}
			var result struct {
				OK   bool   `json:"ok"`
				Path string `json:"path"`
			}
			if err := json.Unmarshal(raw, &result); err != nil || !result.OK {
				return "", fmt.Errorf("local files module rejected eval")
			}
			return result.Path, nil
		},
	)
}

// EnableLocalOpenHook installs the read-only Open executor.
func EnableLocalOpenHook() {
	if os.Getenv("NGINX_UI_LOCAL_MODULE_READS") != "true" {
		return
	}
	nginx.SetLocalOpenReadHook(func(path string) ([]byte, error) {
		raw, err := RunLocalFiles(context.Background(), "files.read", map[string]any{"path": path})
		if err != nil {
			return nil, err
		}
		var result struct {
			OK      bool   `json:"ok"`
			Content string `json:"content"`
		}
		if err := json.Unmarshal(raw, &result); err != nil || !result.OK {
			return nil, fmt.Errorf("local files module rejected open")
		}
		return []byte(result.Content), nil
	})
}
