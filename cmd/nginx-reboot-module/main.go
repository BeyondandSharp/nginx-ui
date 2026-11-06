// Command nginx-reboot-module owns the host reboot capability for a runtime
// node. Keeping it out of the agent base means the capability can be enabled,
// disabled and audited like every other module.
package main

import (
	"encoding/json"
	"os"
	"os/exec"
)

type request struct {
	Action string         `json:"action"`
	Params map[string]any `json:"params"`
}

func main() {
	var req request
	if err := json.NewDecoder(os.Stdin).Decode(&req); err != nil {
		write(map[string]any{"ok": false, "error": err.Error()})
		return
	}
	if req.Action != "reboot" {
		write(map[string]any{"ok": false, "error": "unsupported action"})
		return
	}
	cmd := exec.Command("shutdown", "-r", "now")
	if err := cmd.Run(); err != nil {
		if err := exec.Command("systemctl", "reboot").Run(); err != nil {
			write(map[string]any{"ok": false, "error": err.Error()})
			return
		}
	}
	write(map[string]any{"ok": true})
}

func write(value any) { _ = json.NewEncoder(os.Stdout).Encode(value) }
