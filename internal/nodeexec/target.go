// Package nodeexec translates controller-side synchronization into either the
// existing full-node HTTP endpoints or primitive apply operations for a runtime
// agent. Keeping the translation here lets clustersync and the per-resource
// sync paths share one implementation.
package nodeexec

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/0xJacky/Nginx-UI/internal/agentclient"
	"github.com/0xJacky/Nginx-UI/internal/agentmodules"
	"github.com/0xJacky/Nginx-UI/model"
)

// Kind identifies the resource type a path refers to.
type Kind string

const (
	KindSite   Kind = "site"
	KindStream Kind = "stream"
)

// ErrExists reports a non-overwrite push that found an existing file on the
// agent. Callers that treat this as a skip can test it with errors.Is.
var ErrExists = errors.New("target file already exists")

// ConfigFile is one configuration file addressed relative to the nginx config
// root. It mirrors clustersync.ConfigFile without importing that package.
type ConfigFile struct {
	BaseDir string
	Name    string
	Content string
}

// Target wraps one node and exposes the runtime-agent path when the node is a
// minimal agent.
type Target struct {
	node   *model.Node
	client *agentclient.Client

	mu   sync.Mutex
	info *agentapi.Info
}

// New creates a target. A full node gets a target with no agent client; callers
// use IsRuntime to keep the existing endpoint path.
func New(node *model.Node) (*Target, error) {
	if node == nil {
		return nil, errors.New("node is required")
	}
	target := &Target{node: node}
	if node.Kind != model.NodeKindRuntime {
		return target, nil
	}
	client, err := agentclient.New(node)
	if err != nil {
		return nil, err
	}
	target.client = client
	return target, nil
}

// Node returns the wrapped node.
func (t *Target) Node() *model.Node { return t.node }

// IsRuntime reports whether the target is a minimal agent.
func (t *Target) IsRuntime() bool { return t.client != nil }

// Info returns the agent metadata, cached after the first success.
func (t *Target) Info(ctx context.Context) (*agentapi.Info, error) {
	if !t.IsRuntime() {
		return nil, errors.New("node is not a runtime agent")
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.info != nil {
		return t.info, nil
	}
	info, err := t.client.Info(ctx)
	if err != nil {
		return nil, err
	}
	t.info = info
	return info, nil
}

// Layout returns the directory layout advertised by the agent.
func (t *Target) Layout(ctx context.Context) (agentapi.Layout, error) {
	info, err := t.Info(ctx)
	if err != nil {
		return agentapi.Layout{}, err
	}
	if info.Layout.ConfigDir == "" {
		return agentapi.Layout{}, errors.New("agent did not report a configuration directory")
	}
	return info.Layout, nil
}

// Apply sends a primitive plan to the agent.
func (t *Target) Apply(ctx context.Context, ops []agentapi.FileOp, test, reload bool) (*agentapi.ApplyResult, error) {
	if !t.IsRuntime() {
		return nil, errors.New("node is not a runtime agent")
	}
	info, infoErr := t.Info(ctx)
	if infoErr == nil && slices.Contains(info.Capabilities, agentapi.CapabilityModules) && t.filesModuleActive(ctx) {
		if _, err := agentmodules.EnsureApply(ctx, t.node, t.client); err != nil {
			return nil, err
		}
		raw, err := agentmodules.RunApplyAction(ctx, t.client, agentapi.ApplyRequest{
			Ops: ops, Nginx: agentapi.NginxApplyOptions{Test: test, Reload: reload},
		})
		if err != nil {
			return nil, err
		}
		var response struct {
			OK     bool                 `json:"ok"`
			Error  string               `json:"error"`
			Result agentapi.ApplyResult `json:"result"`
		}
		if err := json.Unmarshal(raw, &response); err != nil {
			return nil, err
		}
		if !response.OK {
			return nil, errors.New(response.Error)
		}
		return &response.Result, nil
	}
	return t.client.Apply(ctx, &agentapi.ApplyRequest{Ops: ops, Nginx: agentapi.NginxApplyOptions{Test: test, Reload: reload}})
}

// filesModuleActive reports whether the optional files module is already
// installed and active. Site edits fall back to the core apply endpoint when it
// is absent, so a node with no modules installed remains fully editable.
func (t *Target) filesModuleActive(ctx context.Context) bool {
	status, err := t.client.ModuleStatusNamed(ctx, "files")
	return err == nil && status != nil && status.Enabled && status.Active
}

// PushConfigFiles writes a batch of configuration files. Existing files are
// skipped when overwrite is false.
func (t *Target) PushConfigFiles(ctx context.Context, files []ConfigFile, overwrite bool) ([]string, error) {
	layout, err := t.Layout(ctx)
	if err != nil {
		return nil, err
	}
	ops := make([]agentapi.FileOp, 0, len(files)*2)
	skipped := make([]string, 0)
	createdDirs := make(map[string]struct{})
	for _, file := range files {
		path := configPath(layout.ConfigDir, file)
		if !overwrite {
			exists, err := t.exists(ctx, path)
			if err != nil {
				return nil, err
			}
			if exists {
				skipped = append(skipped, path)
				continue
			}
		}
		if dir := filepath.Dir(path); dir != "" {
			if _, seen := createdDirs[dir]; !seen {
				createdDirs[dir] = struct{}{}
				ops = append(ops, agentapi.FileOp{Type: agentapi.OpMkdir, Path: dir})
			}
		}
		ops = append(ops, agentapi.FileOp{
			Type:    agentapi.OpWrite,
			Path:    path,
			Content: file.Content,
		})
	}
	if len(ops) == 0 {
		return skipped, nil
	}
	if _, err := t.Apply(ctx, ops, true, true); err != nil {
		return nil, err
	}
	return skipped, nil
}

// PushSite writes a site file and mirrors its enabled state.
func (t *Target) PushSite(ctx context.Context, name, content string, enabled, overwrite bool) error {
	layout, err := t.Layout(ctx)
	if err != nil {
		return err
	}
	available := filepath.Join(layout.SitesAvailableDir, name)
	enabledPath := filepath.Join(layout.SitesEnabledDir, name)
	return t.pushFileWithLink(ctx, available, enabledPath, content, enabled, overwrite)
}

// PushStream writes a stream file and mirrors its enabled state.
func (t *Target) PushStream(ctx context.Context, name, content string, enabled, overwrite bool) error {
	layout, err := t.Layout(ctx)
	if err != nil {
		return err
	}
	available := filepath.Join(layout.StreamsAvailableDir, name)
	enabledPath := filepath.Join(layout.StreamsEnabledDir, name)
	return t.pushFileWithLink(ctx, available, enabledPath, content, enabled, overwrite)
}

func (t *Target) pushFileWithLink(ctx context.Context, available, enabledPath, content string, enabled, overwrite bool) error {
	if !overwrite {
		exists, err := t.exists(ctx, available)
		if err != nil {
			return err
		}
		if exists {
			return ErrExists
		}
	}
	ops := []agentapi.FileOp{
		{Type: agentapi.OpMkdir, Path: filepath.Dir(available)},
		{Type: agentapi.OpWrite, Path: available, Content: content},
	}
	if enabled {
		ops = append(ops, agentapi.FileOp{Type: agentapi.OpMkdir, Path: filepath.Dir(enabledPath)})
		ops = append(ops, agentapi.FileOp{Type: agentapi.OpSymlink, Path: enabledPath, Target: available, Replace: true})
	} else {
		ops = append(ops, agentapi.FileOp{Type: agentapi.OpRemove, Path: enabledPath, MissingOK: true})
	}
	_, err := t.Apply(ctx, ops, true, true)
	return err
}

// PushEnable enables a site or stream by creating its enabled link.
func (t *Target) PushEnable(ctx context.Context, kind Kind, name string) error {
	layout, err := t.Layout(ctx)
	if err != nil {
		return err
	}
	available, enabled, err := kindPaths(layout, kind, name)
	if err != nil {
		return err
	}
	_, err = t.Apply(ctx, []agentapi.FileOp{
		{Type: agentapi.OpMkdir, Path: filepath.Dir(enabled)},
		{Type: agentapi.OpSymlink, Path: enabled, Target: available, Replace: true},
	}, true, true)
	return err
}

// PushDisable disables a site or stream by removing its enabled link.
func (t *Target) PushDisable(ctx context.Context, kind Kind, name string) error {
	layout, err := t.Layout(ctx)
	if err != nil {
		return err
	}
	_, enabled, err := kindPaths(layout, kind, name)
	if err != nil {
		return err
	}
	_, err = t.Apply(ctx, []agentapi.FileOp{
		{Type: agentapi.OpRemove, Path: enabled, MissingOK: true},
	}, true, true)
	return err
}

// PushDelete removes a site or stream and its enabled link.
func (t *Target) PushDelete(ctx context.Context, kind Kind, name string) error {
	layout, err := t.Layout(ctx)
	if err != nil {
		return err
	}
	available, enabled, err := kindPaths(layout, kind, name)
	if err != nil {
		return err
	}
	_, err = t.Apply(ctx, []agentapi.FileOp{
		{Type: agentapi.OpRemove, Path: enabled, MissingOK: true},
		{Type: agentapi.OpDelete, Path: available, MissingOK: true},
	}, true, true)
	return err
}

// PushRename renames a site or stream and repairs its enabled link.
func (t *Target) PushRename(ctx context.Context, kind Kind, oldName, newName string, enabled bool) error {
	layout, err := t.Layout(ctx)
	if err != nil {
		return err
	}
	oldAvailable, oldEnabled, err := kindPaths(layout, kind, oldName)
	if err != nil {
		return err
	}
	newAvailable, newEnabled, err := kindPaths(layout, kind, newName)
	if err != nil {
		return err
	}
	ops := []agentapi.FileOp{
		{Type: agentapi.OpRemove, Path: oldEnabled, MissingOK: true},
		{Type: agentapi.OpRename, From: oldAvailable, To: newAvailable},
	}
	if enabled {
		ops = append(ops, agentapi.FileOp{Type: agentapi.OpSymlink, Path: newEnabled, Target: newAvailable, Replace: true})
	}
	_, err = t.Apply(ctx, ops, true, true)
	return err
}

// PushCertificate writes a certificate pair. The caller decides whether the
// pair is staged ahead of a site push or should reload immediately.
func (t *Target) PushCertificate(ctx context.Context, certPath, keyPath string, cert, key []byte, reload bool) error {
	ops := []agentapi.FileOp{
		{Type: agentapi.OpWrite, Path: certPath, Encoding: "utf8", Mode: "0644", Content: string(cert)},
		{Type: agentapi.OpWrite, Path: keyPath, Encoding: "utf8", Mode: "0600", Content: string(key)},
	}
	_, err := t.Apply(ctx, ops, reload, reload)
	return err
}

func (t *Target) exists(ctx context.Context, path string) (bool, error) {
	if _, err := t.client.StatNodeFile(ctx, path); err == nil {
		return true, nil
	} else {
		var agentErr *agentclient.Error
		if errors.As(err, &agentErr) && agentErr.Code == agentapi.CodeNotFound {
			return false, nil
		}
	}
	// Fall back to the files module for an older agent without the shell
	// stat endpoint.
	if _, err := agentmodules.EnsureFiles(ctx, t.node, t.client); err != nil {
		return false, err
	}
	raw, err := agentmodules.RunFilesAction(ctx, t.client, "files.stat", map[string]any{"path": path})
	if err != nil {
		return false, err
	}
	var result struct {
		OK     bool   `json:"ok"`
		Exists bool   `json:"exists"`
		Error  string `json:"error"`
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		return false, err
	}
	if !result.OK {
		return false, errors.New(result.Error)
	}
	return result.Exists, nil
}

func configPath(configDir string, file ConfigFile) string {
	base := strings.TrimPrefix(filepath.ToSlash(file.BaseDir), "/")
	return filepath.Clean(filepath.Join(configDir, filepath.FromSlash(base), file.Name))
}

func kindPaths(layout agentapi.Layout, kind Kind, name string) (available, enabled string, err error) {
	switch kind {
	case KindSite:
		return filepath.Join(layout.SitesAvailableDir, name), filepath.Join(layout.SitesEnabledDir, name), nil
	case KindStream:
		return filepath.Join(layout.StreamsAvailableDir, name), filepath.Join(layout.StreamsEnabledDir, name), nil
	default:
		return "", "", fmt.Errorf("unsupported resource kind %q", kind)
	}
}

func isNotFound(err error) bool {
	var agentErr *agentclient.Error
	if errors.As(err, &agentErr) {
		return agentErr.StatusCode == 404 || agentErr.Code == agentapi.CodeNotFound
	}
	return errors.Is(err, os.ErrNotExist) || errors.Is(err, agentapi.ErrNotFound)
}

// RenamePath renames a plain configuration file and reloads nginx.
func (t *Target) RenamePath(ctx context.Context, from, to string) error {
	_, err := t.Apply(ctx, []agentapi.FileOp{{Type: agentapi.OpRename, From: from, To: to}}, true, true)
	return err
}

// DeletePath removes a plain configuration file and reloads nginx.
func (t *Target) DeletePath(ctx context.Context, path string) error {
	_, err := t.Apply(ctx, []agentapi.FileOp{{Type: agentapi.OpDelete, Path: path, MissingOK: true}}, true, true)
	return err
}

// RemoveConfigFile removes one shared configuration file and reloads nginx.
func (t *Target) RemoveConfigFile(ctx context.Context, baseDir, name string) error {
	layout, err := t.Layout(ctx)
	if err != nil {
		return err
	}
	path := configPath(layout.ConfigDir, ConfigFile{BaseDir: baseDir, Name: name})
	_, err = t.Apply(ctx, []agentapi.FileOp{
		{Type: agentapi.OpRemove, Path: path, MissingOK: true},
	}, true, true)
	return err
}
