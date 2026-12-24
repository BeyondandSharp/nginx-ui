//go:build windows

package main

import (
	"debug/pe"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// stagedBinarySuffix is appended to the staging file name: Windows only
// executes files with an .exe extension.
const stagedBinarySuffix = ".exe"

// defaultServiceRestartCmd restarts only the agent service. The agent's
// Windows service is named nginx-ui-agent; the command runs detached so the
// PowerShell helper survives the agent being stopped.
const defaultServiceRestartCmd = `C:\Windows\System32\WindowsPowerShell\v1.0\powershell.exe -NoProfile -NonInteractive -Command Restart-Service -Name nginx-ui-agent -Force`

// diskFreeBytes reports the bytes available to the current user on the volume
// that holds path.
func diskFreeBytes(path string) (uint64, error) {
	directory, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, err
	}
	var available, total, totalFree uint64
	if err := windows.GetDiskFreeSpaceEx(directory, &available, &total, &totalFree); err != nil {
		return 0, err
	}
	return available, nil
}

// filesystemStats reports the total and free bytes of the volume that holds
// path. free counts every free byte on the volume.
func filesystemStats(path string) (total, free uint64, err error) {
	directory, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, 0, err
	}
	var available, totalBytes, totalFree uint64
	if err := windows.GetDiskFreeSpaceEx(directory, &available, &totalBytes, &totalFree); err != nil {
		return 0, 0, err
	}
	return totalBytes, totalFree, nil
}

// deviceID returns the filesystem device number that holds path. Windows has
// no cheap reliable equivalent of st_dev, so the bool is always false and
// callers skip device based deduplication.
func deviceID(path string) (uint64, bool) {
	return 0, false
}

// stillActiveExitCode is STILL_ACTIVE: GetExitCodeProcess reports it while the
// process has not exited.
const stillActiveExitCode = 259

// processAlive reports whether pid refers to a running process.
func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	handle, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return false
	}
	defer windows.CloseHandle(handle)
	var code uint32
	if err := windows.GetExitCodeProcess(handle, &code); err != nil {
		return false
	}
	return code == stillActiveExitCode
}

// findProcessIDs returns the PIDs of running processes whose image name
// matches name, compared case-insensitively (for example "nginx.exe").
func findProcessIDs(name string) []int {
	if name == "" {
		return nil
	}
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil
	}
	defer windows.CloseHandle(snapshot)

	var entry windows.ProcessEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	if err := windows.Process32First(snapshot, &entry); err != nil {
		return nil
	}
	var pids []int
	for {
		if entry.ProcessID != 0 && strings.EqualFold(windows.UTF16ToString(entry.ExeFile[:]), name) {
			pids = append(pids, int(entry.ProcessID))
		}
		if err := windows.Process32Next(snapshot, &entry); err != nil {
			break
		}
	}
	return pids
}

// detachCommand puts cmd in a new process group without a console window so it
// survives the agent process being stopped or restarted by its service manager.
func detachCommand(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: windows.CREATE_NEW_PROCESS_GROUP | windows.CREATE_NO_WINDOW,
	}
}

// shellCommand returns the command that runs command through the system shell.
func shellCommand(command string) *exec.Cmd {
	return exec.Command("cmd.exe", "/c", command)
}

// isExecutableFile reports whether path is an existing file with a Windows
// executable extension (.exe, .cmd, .bat, .ps1): a plausible command entry
// point on this platform. Only .exe files are started directly by
// CreateProcess; .cmd, .bat and .ps1 rely on their shell association.
func isExecutableFile(path string) bool {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return false
	}
	switch strings.ToLower(filepath.Ext(path)) {
	case ".exe", ".cmd", ".bat", ".ps1":
		return true
	}
	return false
}

// backupRunningBinary copies the running agent executable. Windows hard links
// only exist on NTFS, and a copy is required before the running executable is
// renamed aside.
func backupRunningBinary(target, backup string) error {
	return copyFile(target, backup, 0o755)
}

// replaceRunningExecutable moves staged over target. A running executable
// cannot be overwritten on Windows but can be renamed, so the current target
// is first moved to backup and staged is then renamed to target. If the second
// rename fails the backup is moved back so the agent stays runnable.
func replaceRunningExecutable(target, staged, backup string) error {
	if err := os.Rename(target, backup); err != nil {
		return err
	}
	if err := os.Rename(staged, target); err != nil {
		if restoreErr := os.Rename(backup, target); restoreErr != nil {
			return fmt.Errorf("%w (restoring the previous executable failed: %v)", err, restoreErr)
		}
		return err
	}
	return nil
}

// stagedVersionEnv returns the environment for the staged binary --version
// probe. Windows executables need the inherited environment (SystemRoot and
// friends) to start, but NGINX_UI_AGENT_VERSION is removed so the probe
// reports the staged binary's stamped version rather than an override from
// this process.
func stagedVersionEnv() []string {
	environment := os.Environ()
	filtered := make([]string, 0, len(environment))
	for _, entry := range environment {
		name, _, _ := strings.Cut(entry, "=")
		if strings.EqualFold(name, "NGINX_UI_AGENT_VERSION") {
			continue
		}
		filtered = append(filtered, entry)
	}
	return filtered
}

// verifyStagedExecutable checks that path is a Windows PE executable matching
// the running CPU architecture. A non-nil result is an *upgradeHTTPError
// classified for the upgrade API.
func verifyStagedExecutable(path string) error {
	handle, err := os.Open(path)
	if err != nil {
		return upgradeError(http.StatusInternalServerError, errUpgradeInternal,
			"cannot read the staged binary: {0}", err.Error())
	}
	_ = handle.Close()

	file, err := pe.Open(path)
	if err != nil {
		return upgradeError(http.StatusUnsupportedMediaType, errUpgradeBadBinary,
			"uploaded file is not a Windows PE binary")
	}
	defer file.Close()

	if file.Machine == pe.IMAGE_FILE_MACHINE_UNKNOWN || file.OptionalHeader == nil ||
		file.Characteristics&pe.IMAGE_FILE_EXECUTABLE_IMAGE == 0 {
		return upgradeError(http.StatusUnsupportedMediaType, errUpgradeBadBinary,
			"uploaded file is not a Windows PE executable")
	}
	platform, known := pePlatforms[runtime.GOARCH]
	if !known {
		return nil
	}
	_, pe32Plus := file.OptionalHeader.(*pe.OptionalHeader64)
	if file.Machine != platform.machine || pe32Plus != platform.pe32Plus {
		return upgradeError(http.StatusPreconditionFailed, errUpgradePlatform,
			"uploaded binary does not match this agent platform")
	}
	return nil
}

type pePlatform struct {
	machine  uint16
	pe32Plus bool
}

var pePlatforms = map[string]pePlatform{
	"amd64": {pe.IMAGE_FILE_MACHINE_AMD64, true},
	"arm64": {pe.IMAGE_FILE_MACHINE_ARM64, true},
	"386":   {pe.IMAGE_FILE_MACHINE_I386, false},
	"arm":   {pe.IMAGE_FILE_MACHINE_ARMNT, false},
}
