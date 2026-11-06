// Command nginx-control-module owns non-destructive Nginx control actions.
package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
)

type request struct {
	Action string         `json:"action"`
	Params map[string]any `json:"params"`
}

func main() {
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 64<<10), 1<<20)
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
	sbin := env("NGINX_SBIN_PATH", "nginx")
	conf := env("NGINX_CONF_PATH", "")
	switch req.Action {
	case "test":
		args := []string{"-t"}
		if conf != "" {
			args = append(args, "-c", conf)
		}
		ok, output := run(sbin, args...)
		return map[string]any{"ok": ok, "output": output}
	case "restart":
		if ok, output := run("rc-service", "nginx", "restart"); ok {
			return map[string]any{"ok": true, "output": output}
		}
		if ok, output := run("systemctl", "restart", "nginx"); ok {
			return map[string]any{"ok": true, "output": output}
		}
		return map[string]any{"ok": false, "error": "nginx restart failed"}
	case "reload":
		if ok, output := run("rc-service", "nginx", "reload"); ok {
			return map[string]any{"ok": true, "output": output}
		}
		if ok, output := run("systemctl", "reload", "nginx"); ok {
			return map[string]any{"ok": true, "output": output}
		}
		ok, output := run(sbin, "-s", "reload")
		return map[string]any{"ok": ok, "output": output}
	default:
		return map[string]any{"ok": false, "error": "unsupported action"}
	}
}

func env(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}

func run(name string, args ...string) (bool, string) {
	cmd := exec.Command(name, args...)
	var output bytes.Buffer
	cmd.Stdout = &output
	cmd.Stderr = &output
	err := cmd.Run()
	return err == nil, output.String()
}

func write(value any) { _ = json.NewEncoder(os.Stdout).Encode(value) }
