// Command nginx-files-module owns the files capability: allowlisted file
// reads, stats and directory listings, plus transactional writes with optional
// nginx test and reload. It supports one-shot execution and an opt-in JSON-lines
// worker mode used by the module host.
package main

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/0xJacky/Nginx-UI/internal/runtimecore/fsx"
)

type request struct {
	Action string         `json:"action"`
	Params map[string]any `json:"params"`
}

func main() {
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 64<<10), 32<<20)
	worker := os.Getenv("NGINX_UI_MODULE_WORKER") == "1"
	for scanner.Scan() {
		var req request
		if err := json.Unmarshal(scanner.Bytes(), &req); err != nil {
			write(map[string]any{"ok": false, "error": err.Error()})
		} else {
			write(handle(req))
		}
		if !worker {
			return
		}
	}
}

func handle(req request) map[string]any {
	switch req.Action {
	case "apply":
		return handleApply(req.Params)
	case "files.read":
		return readFile(req.Params)
	case "files.stat":
		return statFile(req.Params)
	case "files.glob":
		return globFiles(req.Params)
	case "files.eval_symlinks":
		return evalSymlinks(req.Params)
	case "files.list":
		return listFiles(req.Params)
	default:
		return map[string]any{"ok": false, "error": "unsupported action"}
	}
}

// readFile returns the content of one allowlisted file.
func readFile(params map[string]any) map[string]any {
	path, ok := allowPath(params)
	if !ok {
		return map[string]any{"ok": false, "error": "path is not allowlisted"}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return map[string]any{"ok": false, "error": err.Error()}
	}
	return map[string]any{"ok": true, "path": path, "content": string(data)}
}

// statFile reports whether a path exists and its metadata.
func statFile(params map[string]any) map[string]any {
	path, ok := allowPath(params)
	if !ok {
		return map[string]any{"ok": false, "error": "path is not allowlisted"}
	}
	info, err := os.Stat(path)
	if err != nil {
		return map[string]any{"ok": true, "exists": false}
	}
	return map[string]any{"ok": true, "exists": true, "path": path, "name": info.Name(), "is_dir": info.IsDir(), "size": info.Size(), "mode": info.Mode().String(), "modified_at": info.ModTime().UTC().Format(time.RFC3339)}
}

// globFiles expands one allowlisted glob pattern.
func globFiles(params map[string]any) map[string]any {
	pattern, ok := allowPath(params)
	if !ok {
		return map[string]any{"ok": false, "error": "path is not allowlisted"}
	}
	matches, err := filepath.Glob(pattern)
	if err != nil {
		return map[string]any{"ok": false, "error": err.Error()}
	}
	return map[string]any{"ok": true, "matches": matches}
}

// evalSymlinks resolves one allowlisted symlink target.
func evalSymlinks(params map[string]any) map[string]any {
	path, ok := allowPath(params)
	if !ok {
		return map[string]any{"ok": false, "error": "path is not allowlisted"}
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return map[string]any{"ok": false, "error": err.Error()}
	}
	return map[string]any{"ok": true, "path": resolved}
}

// listFiles lists one allowlisted directory.
func listFiles(params map[string]any) map[string]any {
	path, ok := allowPath(params)
	if !ok {
		return map[string]any{"ok": false, "error": "path is not allowlisted"}
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		return map[string]any{"ok": false, "error": err.Error()}
	}
	out := make([]map[string]any, 0, len(entries))
	for _, entry := range entries {
		info, err := entry.Info()
		if err != nil {
			continue
		}
		out = append(out, map[string]any{"name": entry.Name(), "is_dir": entry.IsDir(), "size": info.Size(), "mode": info.Mode().String(), "modified_at": info.ModTime().UTC().Format(time.RFC3339)})
	}
	return map[string]any{"ok": true, "path": path, "entries": out}
}

// allowPath extracts and validates the path parameter.
func allowPath(params map[string]any) (string, bool) {
	path, _ := params["path"].(string)
	return path, allowed(path)
}

// handleApply executes one transactional write and, when requested, tests and
// reloads nginx before committing the transaction.
func handleApply(params map[string]any) map[string]any {
	raw, err := json.Marshal(params)
	if err != nil {
		return map[string]any{"ok": false, "error": err.Error()}
	}
	var applyRequest agentapi.ApplyRequest
	if err := json.Unmarshal(raw, &applyRequest); err != nil {
		return map[string]any{"ok": false, "error": err.Error()}
	}
	roots := fsx.NewRoots("/etc/nginx", "/var/log/nginx", "/etc/letsencrypt")
	if rawRoots := os.Getenv("NGINX_UI_FILE_ROOTS"); rawRoots != "" {
		roots = fsx.NewRoots(strings.Split(rawRoots, ",")...)
	}
	tx := fsx.NewTransaction(fsx.LocalTarget{}, roots)
	result := &agentapi.ApplyResult{State: agentapi.ApplyStateNoop}
	for _, op := range applyRequest.Ops {
		if err := applyOp(tx, op, result, roots); err != nil {
			_ = tx.Rollback()
			return map[string]any{"ok": false, "error": err.Error()}
		}
	}
	if applyRequest.Nginx.Test {
		ok, output := nginxTest()
		result.Test = &agentapi.ControlResult{OK: ok, Output: output, Level: level(ok)}
		if !ok {
			_ = tx.Rollback()
			return map[string]any{"ok": false, "error": output}
		}
	}
	if applyRequest.Nginx.Reload {
		ok, output := nginxReload()
		result.Reload = &agentapi.ControlResult{OK: ok, Output: output, Level: level(ok)}
		if !ok {
			_ = tx.Rollback()
			return map[string]any{"ok": false, "error": output}
		}
	}
	for _, change := range tx.Changes() {
		result.Applied = append(result.Applied, agentapi.AppliedOp{Type: change.Type, Path: change.Path, Size: change.Size, SHA256: change.SHA256})
	}
	if len(result.Applied) > 0 || applyRequest.Nginx.Test || applyRequest.Nginx.Reload {
		result.State = agentapi.ApplyStateApplied
	}
	return map[string]any{"ok": true, "result": result}
}

func applyOp(tx *fsx.Transaction, op agentapi.FileOp, result *agentapi.ApplyResult, roots fsx.Roots) error {
	switch op.Type {
	case agentapi.OpWrite:
		content, err := op.DecodeContent()
		if err != nil {
			return err
		}
		if op.ExpectedSHA256 != "" {
			current, readErr := os.ReadFile(op.Path)
			sum := sha256.Sum256(current)
			if readErr == nil && hex.EncodeToString(sum[:]) == op.ExpectedSHA256 {
				result.Skipped = append(result.Skipped, agentapi.SkippedOp{Type: op.Type, Path: op.Path})
				return nil
			}
		}
		mode, err := op.ModeBits()
		if err != nil {
			return err
		}
		changed, err := tx.Write(op.Path, content, mode)
		if err != nil {
			return err
		}
		if !changed {
			result.Skipped = append(result.Skipped, agentapi.SkippedOp{Type: op.Type, Path: op.Path})
		}
	case agentapi.OpMkdir:
		mode, _ := op.ModeBits()
		return tx.Mkdir(op.Path, mode)
	case agentapi.OpRemove:
		return tx.RemoveLink(op.Path, op.MissingOK)
	case agentapi.OpSymlink:
		return tx.Symlink(op.Path, op.Target, op.Replace)
	case agentapi.OpRename:
		return tx.Rename(op.From, op.To)
	case "chmod":
		if err := roots.Contain(op.Path); err != nil {
			return err
		}
		return os.Chmod(op.Path, os.FileMode(op.UID))
	case "chown":
		if err := roots.Contain(op.Path); err != nil {
			return err
		}
		return os.Chown(op.Path, op.UID, op.GID)
	case "chtimes":
		if err := roots.Contain(op.Path); err != nil {
			return err
		}
		return os.Chtimes(op.Path, time.Unix(op.Atime, 0), time.Unix(op.Mtime, 0))
	case "remove_all":
		if err := roots.Contain(op.Path); err != nil {
			return err
		}
		return os.RemoveAll(op.Path)
	default:
		return errors.New("unsupported operation")
	}
	return nil
}

// allowed reports whether path is inside one of the configured file roots.
func allowed(path string) bool {
	if path == "" {
		return false
	}
	clean := filepath.Clean(path)
	roots := []string{}
	for _, raw := range strings.Split(os.Getenv("NGINX_UI_FILE_ROOTS"), ",") {
		if strings.TrimSpace(raw) != "" {
			roots = append(roots, raw)
		}
	}
	if len(roots) == 0 {
		if conf := os.Getenv("NGINX_CONF_PATH"); conf != "" {
			roots = append(roots, filepath.Dir(conf))
		} else {
			roots = append(roots, "/etc/nginx")
		}
		roots = append(roots, "/var/log/nginx", "/etc/letsencrypt")
	}
	for _, raw := range roots {
		root := filepath.Clean(strings.TrimSpace(raw))
		if root == "." || root == "" {
			continue
		}
		if clean == root || strings.HasPrefix(clean, root+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

func nginxTest() (bool, string) {
	conf := os.Getenv("NGINX_CONF_PATH")
	args := []string{"-t"}
	if conf != "" {
		args = append(args, "-c", conf)
	}
	return run(env("NGINX_SBIN_PATH", "nginx"), args...)
}

func nginxReload() (bool, string) {
	if ok, out := run("rc-service", "nginx", "reload"); ok {
		return true, out
	}
	if ok, out := run("systemctl", "reload", "nginx"); ok {
		return true, out
	}
	return run(env("NGINX_SBIN_PATH", "nginx"), "-s", "reload")
}

func run(name string, args ...string) (bool, string) {
	cmd := exec.Command(name, args...)
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	err := cmd.Run()
	return err == nil, out.String()
}

func level(ok bool) string {
	if ok {
		return "success"
	}
	return "error"
}

func env(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func write(value any) { _ = json.NewEncoder(os.Stdout).Encode(value) }
