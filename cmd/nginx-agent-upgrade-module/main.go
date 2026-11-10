// Command nginx-agent-upgrade-module replaces the node's agent binary. The
// controller only supplies the release URL and digest; the download, checksum
// verification, replacement and restart all happen on the node.
package main

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
)

type request struct {
	Action string         `json:"action"`
	Params map[string]any `json:"params"`
}

func main() {
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 0, 64<<10), 4<<20)
	worker := os.Getenv("NGINX_UI_MODULE_WORKER") == "1"
	for scanner.Scan() {
		var req request
		if err := json.Unmarshal(scanner.Bytes(), &req); err != nil {
			write(map[string]any{"error": "invalid request"})
		} else {
			write(handle(req))
		}
		if !worker {
			return
		}
	}
}

func handle(req request) any {
	switch req.Action {
	case "agent.info":
		binary := agentBinary()
		info, err := os.Stat(binary)
		result := map[string]any{"binary": binary, "exists": err == nil}
		if err == nil {
			result["size"] = info.Size()
		}
		return result
	case "agent.upgrade":
		url, _ := req.Params["url"].(string)
		sha, _ := req.Params["sha256"].(string)
		if strings.TrimSpace(url) == "" || strings.TrimSpace(sha) == "" {
			return map[string]any{"error": "url and sha256 are required"}
		}
		if err := upgrade(url, sha); err != nil {
			return map[string]any{"error": err.Error()}
		}
		return map[string]any{"ok": true, "message": "agent binary replaced; restart scheduled"}
	default:
		return map[string]any{"error": "unsupported action " + req.Action}
	}
}

func agentBinary() string {
	if value := strings.TrimSpace(os.Getenv("NGINX_UI_AGENT_BINARY")); value != "" {
		return value
	}
	return "/usr/local/bin/nginx-ui-agent"
}

func upgrade(url, expectedSHA string) error {
	resp, err := http.Get(url)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download status %d", resp.StatusCode)
	}
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(data)
	if !strings.EqualFold(hex.EncodeToString(sum[:]), expectedSHA) {
		return fmt.Errorf("download checksum mismatch")
	}
	binary, err := extractBinary(url, data)
	if err != nil {
		return err
	}
	target := agentBinary()
	tmp := target + ".new"
	if err := os.WriteFile(tmp, binary, 0o755); err != nil {
		return err
	}
	if err := os.Rename(target, target+".previous"); err != nil && !os.IsNotExist(err) {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, target); err != nil {
		_ = os.Rename(target+".previous", target)
		return err
	}
	scheduleRestart()
	return nil
}

func extractBinary(url string, data []byte) ([]byte, error) {
	if !strings.HasSuffix(url, ".tar.gz") && !strings.HasSuffix(url, ".tgz") {
		return data, nil
	}
	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	defer gz.Close()
	reader := tar.NewReader(gz)
	for {
		header, err := reader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		name := filepath.Base(header.Name)
		if !strings.Contains(name, "nginx-ui-agent") || header.Typeflag != tar.TypeReg {
			continue
		}
		return io.ReadAll(reader)
	}
	return nil, fmt.Errorf("agent binary not found in archive")
}

func scheduleRestart() {
	command := strings.TrimSpace(os.Getenv("NGINX_UI_AGENT_RESTART"))
	if command == "" {
		command = "rc-service nginx-ui-agent restart || systemctl restart nginx-ui-agent"
	}
	cmd := exec.Command("sh", "-c", "sleep 2; "+command)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	_ = cmd.Start()
	_ = cmd.Process.Release()
}

func write(value any) { _ = json.NewEncoder(os.Stdout).Encode(value) }
