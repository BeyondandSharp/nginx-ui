// Command nginx-terminal-controller-module is the optional controller-side
// terminal artifact. The core keeps authentication, the caller gates and the
// runtime-agent proxy; this process owns the controller-local PTY.
//
// The wire protocol is the duplex one the runtime agent already speaks: JSON
// frames arrive on stdin (type 1 input, type 2 resize) and raw PTY bytes leave
// on stdout. The module WebSocket gateway pipes both, so the browser protocol
// is unchanged after the terminal moved out of the core.
package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"syscall"

	"github.com/creack/pty"
)

// message is one client frame forwarded by the module WebSocket gateway.
type message struct {
	Type int             `json:"Type"`
	Data json.RawMessage `json:"Data"`
}

type resize struct {
	Cols uint16 `json:"Cols"`
	Rows uint16 `json:"Rows"`
}

func main() {
	// The installer exports settings.TerminalSettings.StartCmd as SHELL, so a
	// configured shell keeps working after the terminal moved into an
	// artifact. A source build without the export falls back to /bin/sh.
	shell := os.Getenv("SHELL")
	if shell == "" {
		shell = "/bin/sh"
	}
	if err := run(shell); err != nil {
		fmt.Fprintln(os.Stderr, "terminal:", err)
		os.Exit(1)
	}
}

func run(shell string) error {
	// StartCmd names the executable directly, exactly like the pre-migration
	// in-process PTY did: "login" opens a login prompt while "bash" or "zsh"
	// start that shell.
	cmd := exec.Command(shell)
	cmd.Env = append(os.Environ(), "TERM=xterm-256color")
	terminal, err := pty.StartWithSize(cmd, &pty.Winsize{Rows: 24, Cols: 80})
	if err != nil {
		return fmt.Errorf("start pty: %w", err)
	}
	defer terminal.Close()

	go func() {
		_, _ = io.Copy(os.Stdout, terminal)
	}()
	go func() {
		_ = cmd.Wait()
		// End the process when the shell exits so the gateway sees stdout close
		// instead of holding a wedged PTY until the browser disconnects.
		os.Exit(0)
	}()

	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 64<<10), 4<<20)
	for scanner.Scan() {
		var msg message
		if err := json.Unmarshal(scanner.Bytes(), &msg); err != nil {
			continue
		}
		switch msg.Type {
		case 1:
			var data string
			if err := json.Unmarshal(msg.Data, &data); err == nil {
				_, _ = terminal.Write([]byte(data))
			}
		case 2:
			var size resize
			if err := json.Unmarshal(msg.Data, &size); err == nil && size.Cols > 0 && size.Rows > 0 {
				_ = pty.Setsize(terminal, &pty.Winsize{Cols: size.Cols, Rows: size.Rows})
			}
		}
	}
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
	return nil
}
