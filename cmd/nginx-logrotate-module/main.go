// Command nginx-logrotate-module runs the configured logrotate command on the
// node. The controller only sends the command string; the rotation itself is
// node-local.
package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

type request struct {
	Action string         `json:"action"`
	Params map[string]any `json:"params"`
}

type response struct {
	OK     bool   `json:"ok"`
	Output string `json:"output,omitempty"`
	Error  string `json:"error,omitempty"`
}

func main() {
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 0, 64<<10), 4<<20)
	worker := os.Getenv("NGINX_UI_MODULE_WORKER") == "1"
	for scanner.Scan() {
		var req request
		if err := json.Unmarshal(scanner.Bytes(), &req); err != nil {
			write(response{Error: "invalid request"})
		} else {
			write(handle(req))
		}
		if !worker {
			return
		}
	}
}

func handle(req request) response {
	if req.Action != "logrotate.run" {
		return response{Error: "unsupported action " + req.Action}
	}
	cmdline, _ := req.Params["cmd"].(string)
	parts := strings.Fields(cmdline)
	if len(parts) == 0 {
		return response{Error: "logrotate command is empty"}
	}
	out, err := exec.Command(parts[0], parts[1:]...).CombinedOutput()
	if err != nil {
		return response{Error: fmt.Sprintf("%v: %s", err, strings.TrimSpace(string(out)))}
	}
	return response{OK: true, Output: strings.TrimSpace(string(out))}
}

func write(value response) { _ = json.NewEncoder(os.Stdout).Encode(value) }
