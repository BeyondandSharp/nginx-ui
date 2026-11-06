// Command nginx-terminal-module is the optional duplex module that gives a
// runtime agent a local PTY. The agent only pipes WebSocket frames to this
// process; terminal protocol handling lives here.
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

type message struct {
	Type int             `json:"Type"`
	Data json.RawMessage `json:"Data"`
}

type resize struct {
	Cols uint16 `json:"Cols"`
	Rows uint16 `json:"Rows"`
}

func main() {
	shell := os.Getenv("SHELL")
	if shell == "" {
		shell = "/bin/sh"
	}
	cmd := exec.Command(shell, "-l")
	cmd.Env = append(os.Environ(), "TERM=xterm-256color")
	terminal, err := pty.StartWithSize(cmd, &pty.Winsize{Rows: 24, Cols: 80})
	if err != nil {
		fmt.Fprintln(os.Stderr, "start pty:", err)
		os.Exit(1)
	}
	defer terminal.Close()

	go func() {
		_, _ = io.Copy(os.Stdout, terminal)
	}()
	go func() {
		_ = cmd.Wait()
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
}
