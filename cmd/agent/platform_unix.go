//go:build !windows

package main

import (
	"encoding/binary"
	"io"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"syscall"
)

// stagedBinarySuffix is appended to the staging file name so the staged binary
// can be executed for the --version probe. Unix executes any file with an
// execute bit.
const stagedBinarySuffix = ""

// defaultServiceRestartCmd restarts only the agent service; the init script
// shipped for OpenWrt manages the nginx-ui agent, never nginx itself
// (resources/services/nginx-ui.openwrt).
const defaultServiceRestartCmd = "/etc/init.d/nginx-ui restart"

// diskFreeBytes reports the bytes available to the current user on the
// filesystem that holds path.
func diskFreeBytes(path string) (uint64, error) {
	var stat syscall.Statfs_t
	if err := syscall.Statfs(path, &stat); err != nil {
		return 0, err
	}
	return stat.Bavail * uint64(stat.Bsize), nil
}

// filesystemStats reports the total and free bytes of the filesystem that
// holds path. free counts every free block, not only the blocks available to
// unprivileged users.
func filesystemStats(path string) (total, free uint64, err error) {
	var stat syscall.Statfs_t
	if err := syscall.Statfs(path, &stat); err != nil {
		return 0, 0, err
	}
	blockSize := uint64(stat.Bsize)
	return stat.Blocks * blockSize, stat.Bfree * blockSize, nil
}

// deviceID returns the filesystem device number that holds path. The bool is
// false when the device cannot be determined, in which case callers skip
// device based deduplication.
func deviceID(path string) (uint64, bool) {
	var info syscall.Stat_t
	if err := syscall.Stat(path, &info); err != nil {
		return 0, false
	}
	return uint64(info.Dev), true
}

// processAlive reports whether pid refers to a running process. It checks the
// /proc entry, matching how the agent detects a running nginx process.
func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	_, err := os.Stat("/proc/" + strconv.Itoa(pid))
	return err == nil
}

// findProcessIDs returns the PIDs of running processes whose /proc/<pid>/comm
// equals name. The kernel truncates comm to 15 characters.
func findProcessIDs(name string) []int {
	if name == "" {
		return nil
	}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	var pids []int
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid <= 0 {
			continue
		}
		raw, err := os.ReadFile("/proc/" + entry.Name() + "/comm")
		if err != nil {
			continue
		}
		if strings.TrimSpace(string(raw)) == name {
			pids = append(pids, pid)
		}
	}
	return pids
}

// detachCommand puts cmd in its own session so it survives the agent process
// being stopped or restarted by its service manager.
func detachCommand(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}

// shellCommand returns the command that runs command through the system shell.
func shellCommand(command string) *exec.Cmd {
	return exec.Command("/bin/sh", "-c", command)
}

// isExecutableFile reports whether path is an existing regular file the
// platform can execute directly.
func isExecutableFile(path string) bool {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return false
	}
	return info.Mode()&0o111 != 0
}

// backupRunningBinary stores a backup of target at backup. Unix prefers a hard
// link so the backup costs no disk space, and falls back to a copy on
// filesystems without hard links.
func backupRunningBinary(target, backup string) error {
	if err := os.Link(target, backup); err == nil {
		return nil
	}
	return copyFile(target, backup, 0o755)
}

// replaceRunningExecutable moves staged over target. Unix replaces the
// directory entry atomically; when that fails (for example across devices) it
// falls back to a copy. backup is only used on Windows.
func replaceRunningExecutable(target, staged, backup string) error {
	if err := os.Rename(staged, target); err != nil {
		if copyErr := copyFile(staged, target, 0o755); copyErr != nil {
			return copyErr
		}
		_ = os.Remove(staged)
	}
	return nil
}

// stagedVersionEnv returns the environment for the staged binary --version
// probe. Unix probes with a fixed PATH so a polluted environment cannot change
// which tools the probe sees.
func stagedVersionEnv() []string {
	return []string{"PATH=/usr/bin:/bin:/usr/sbin:/sbin"}
}

// verifyStagedExecutable checks that path is an ELF executable for the running
// OS and CPU architecture. A non-nil result is an *upgradeHTTPError classified
// for the upgrade API.
func verifyStagedExecutable(path string) error {
	file, err := os.Open(path)
	if err != nil {
		return upgradeError(http.StatusInternalServerError, errUpgradeInternal,
			"cannot read the staged binary: {0}", err.Error())
	}
	defer file.Close()

	header := make([]byte, 64)
	if _, err := io.ReadFull(file, header); err != nil {
		return upgradeError(http.StatusUnsupportedMediaType, errUpgradeBadBinary,
			"uploaded file is not an ELF binary")
	}
	if header[0] != 0x7f || header[1] != 'E' || header[2] != 'L' || header[3] != 'F' {
		return upgradeError(http.StatusUnsupportedMediaType, errUpgradeBadBinary,
			"uploaded file is not an ELF binary")
	}
	class := header[4]
	osabi := header[7]
	if osabi != 0 && osabi != 3 {
		return upgradeError(http.StatusPreconditionFailed, errUpgradePlatform,
			"uploaded binary targets an unsupported operating system")
	}
	machine := elfMachine(header)
	platform, known := elfPlatforms[runtime.GOARCH]
	if known {
		if class != platform.class || machine != platform.machine {
			return upgradeError(http.StatusPreconditionFailed, errUpgradePlatform,
				"uploaded binary does not match this agent platform")
		}
	}
	return nil
}

type elfPlatform struct {
	machine uint16
	class   byte
}

var elfPlatforms = map[string]elfPlatform{
	"amd64":    {62, 2},
	"arm64":    {183, 2},
	"386":      {3, 1},
	"arm":      {40, 1},
	"riscv64":  {243, 2},
	"ppc64":    {21, 2},
	"ppc64le":  {21, 2},
	"s390x":    {22, 2},
	"mips64":   {8, 2},
	"mips64le": {10, 2},
	"loong64":  {258, 2},
}

func elfMachine(header []byte) uint16 {
	switch header[5] {
	case 2: // ELFDATA2MSB
		return binary.BigEndian.Uint16(header[18:20])
	default:
		return binary.LittleEndian.Uint16(header[18:20])
	}
}
