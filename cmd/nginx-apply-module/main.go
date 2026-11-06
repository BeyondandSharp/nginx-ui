// Command nginx-apply-module owns transactional file writes for a runtime node.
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
	"strings"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/0xJacky/Nginx-UI/internal/runtimecore/fsx"
)

type request struct {
	Action string                `json:"action"`
	Params agentapi.ApplyRequest `json:"params"`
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
	if req.Action != "apply" {
		return map[string]any{"ok": false, "error": "unsupported action"}
	}
	roots := fsx.NewRoots("/etc/nginx", "/var/log/nginx", "/etc/letsencrypt")
	if raw := os.Getenv("NGINX_UI_FILE_ROOTS"); raw != "" {
		roots = fsx.NewRoots(strings.Split(raw, ",")...)
	}
	tx := fsx.NewTransaction(fsx.LocalTarget{}, roots)
	result := &agentapi.ApplyResult{State: agentapi.ApplyStateNoop}
	for _, op := range req.Params.Ops {
		if err := applyOp(tx, op, result, roots); err != nil {
			_ = tx.Rollback()
			return map[string]any{"ok": false, "error": err.Error()}
		}
	}
	if req.Params.Nginx.Test {
		ok, output := nginxTest()
		result.Test = &agentapi.ControlResult{OK: ok, Output: output, Level: level(ok)}
		if !ok {
			_ = tx.Rollback()
			return map[string]any{"ok": false, "error": output}
		}
	}
	if req.Params.Nginx.Reload {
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
	if len(result.Applied) > 0 || req.Params.Nginx.Test || req.Params.Nginx.Reload {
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
func fail(err error) { write(map[string]any{"ok": false, "error": err.Error()}) }
func write(v any)    { _ = json.NewEncoder(os.Stdout).Encode(v) }
