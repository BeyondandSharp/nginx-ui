//go:build windows

package main

import (
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

const (
	serviceName        = "nginx-ui-agent"
	serviceDisplayName = "Nginx UI Agent"
)

// runServiceCommand handles "service install --config <path>" and
// "service uninstall".
func runServiceCommand(args []string, stdout, stderr io.Writer) int {
	command, err := parseServiceCommand(args)
	if err != nil {
		fmt.Fprintf(stderr, "service: %v\n", err)
		fmt.Fprintln(stderr, "usage: nginx-ui-agent service install --config <path>")
		fmt.Fprintln(stderr, "       nginx-ui-agent service uninstall")
		return 2
	}
	switch command.Action {
	case serviceActionInstall:
		if err := installWindowsService(command.ConfigPath); err != nil {
			fmt.Fprintf(stderr, "service install: %v\n", err)
			return 1
		}
		fmt.Fprintf(stdout, "service %s installed\n", serviceName)
		return 0
	case serviceActionUninstall:
		if err := uninstallWindowsService(); err != nil {
			fmt.Fprintf(stderr, "service uninstall: %v\n", err)
			return 1
		}
		fmt.Fprintf(stdout, "service %s uninstalled\n", serviceName)
		return 0
	}
	return 2
}

// installWindowsService registers the agent as an automatic Windows service
// whose image path is this executable with "--config <path>", and configures
// recovery so the Service Control Manager restarts it after a failure.
func installWindowsService(configPath string) error {
	executable := executablePath()
	if executable == "" {
		return fmt.Errorf("cannot determine the agent executable path")
	}
	absoluteConfig, err := filepath.Abs(configPath)
	if err != nil {
		return fmt.Errorf("resolve --config path: %w", err)
	}
	manager, err := mgr.Connect()
	if err != nil {
		return err
	}
	defer manager.Disconnect()
	if existing, err := manager.OpenService(serviceName); err == nil {
		_ = existing.Close()
		return fmt.Errorf("service %s already exists", serviceName)
	}
	service, err := manager.CreateService(serviceName, executable, mgr.Config{
		DisplayName: serviceDisplayName,
		Description: "Nginx UI Agent",
		StartType:   mgr.StartAutomatic,
	}, windowsServiceArgs(absoluteConfig)...)
	if err != nil {
		return err
	}
	defer service.Close()
	if err := configureServiceRecovery(service.Handle); err != nil {
		_ = service.Delete()
		return fmt.Errorf("configure recovery: %w", err)
	}
	return nil
}

// configureServiceRecovery makes the Service Control Manager restart the agent
// after a failure, including the non-zero exit of the upgrade restart fallback.
// The reset period is 0, so failure actions never expire.
func configureServiceRecovery(handle windows.Handle) error {
	actions := []windows.SC_ACTION{{Type: windows.SC_ACTION_RESTART, Delay: 1000}}
	failureActions := windows.SERVICE_FAILURE_ACTIONS{
		ResetPeriod:  0,
		ActionsCount: uint32(len(actions)),
		Actions:      &actions[0],
	}
	if err := windows.ChangeServiceConfig2(handle, windows.SERVICE_CONFIG_FAILURE_ACTIONS, (*byte)(unsafe.Pointer(&failureActions))); err != nil {
		return err
	}
	failureFlag := windows.SERVICE_FAILURE_ACTIONS_FLAG{FailureActionsOnNonCrashFailures: 1}
	if err := windows.ChangeServiceConfig2(handle, windows.SERVICE_CONFIG_FAILURE_ACTIONS_FLAG, (*byte)(unsafe.Pointer(&failureFlag))); err != nil {
		return err
	}
	runtime.KeepAlive(actions)
	return nil
}

// uninstallWindowsService stops and removes the agent service.
func uninstallWindowsService() error {
	manager, err := mgr.Connect()
	if err != nil {
		return err
	}
	defer manager.Disconnect()
	service, err := manager.OpenService(serviceName)
	if err != nil {
		return fmt.Errorf("service %s is not installed: %w", serviceName, err)
	}
	defer service.Close()
	if status, err := service.Control(svc.Stop); err == nil && status.State != svc.Stopped {
		deadline := time.Now().Add(15 * time.Second)
		for time.Now().Before(deadline) {
			status, err = service.Query()
			if err != nil || status.State == svc.Stopped {
				break
			}
			time.Sleep(200 * time.Millisecond)
		}
	}
	return service.Delete()
}

// isWindowsService reports whether the process was started by the Service
// Control Manager.
func isWindowsService() bool {
	isService, err := svc.IsWindowsService()
	return err == nil && isService
}

// newServiceLogger opens <data dir>\nginx-ui-agent.log in append mode for
// service mode. It returns nil when the file cannot be opened, so the caller
// falls back to stderr. The standard logger is redirected to the same file so
// every agent logger writes there.
func newServiceLogger(confPath string) (*log.Logger, func()) {
	absolute, err := filepath.Abs(confPath)
	if err != nil {
		return nil, func() {}
	}
	path := serviceLogPath(filepath.Dir(absolute))
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil, func() {}
	}
	log.SetOutput(file)
	return log.New(file, "agent: ", log.LstdFlags), func() { _ = file.Close() }
}

// runAgentAsService runs the already started agent under the Service Control
// Manager until the service is stopped.
func runAgentAsService(agent *agentRuntime) error {
	return svc.Run(serviceName, &agentServiceHandler{agent: agent})
}

type agentServiceHandler struct {
	agent *agentRuntime
}

// Execute reports Running once the agent is serving and maps Stop and Shutdown
// to the same graceful shutdown SIGTERM triggers in console mode.
func (h *agentServiceHandler) Execute(_ []string, requests <-chan svc.ChangeRequest, changes chan<- svc.Status) (bool, uint32) {
	const accepted = svc.AcceptStop | svc.AcceptShutdown
	changes <- svc.Status{State: svc.StartPending}
	changes <- svc.Status{State: svc.Running, Accepts: accepted}
	for request := range requests {
		switch request.Cmd {
		case svc.Interrogate:
			changes <- request.CurrentStatus
		case svc.Stop, svc.Shutdown:
			changes <- svc.Status{State: svc.StopPending}
			h.agent.stop()
			return false, 0
		}
	}
	return false, 0
}
