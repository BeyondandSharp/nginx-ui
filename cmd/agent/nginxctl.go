package main

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// nginxCommandTimeout bounds every nginx control command and the Windows
// startup probe.
const nginxCommandTimeout = 60 * time.Second

// serviceSubcommand is the hidden Windows service entry point. It is handled
// before flag parsing, like upgradeWatchdogSubcommand.
const serviceSubcommand = "service"

const (
	serviceActionInstall   = "install"
	serviceActionUninstall = "uninstall"
)

// serviceCommand is the parsed form of the "service" subcommand.
type serviceCommand struct {
	Action     string
	ConfigPath string
}

// parseServiceCommand parses the arguments after the "service" subcommand:
//
//	install --config <path>
//	uninstall
//
// It is pure so the parsing can be tested on every build host.
func parseServiceCommand(args []string) (serviceCommand, error) {
	if len(args) == 0 {
		return serviceCommand{}, errors.New("missing action (expected install or uninstall)")
	}
	command := serviceCommand{Action: args[0]}
	rest := args[1:]
	switch command.Action {
	case serviceActionInstall:
		for i := 0; i < len(rest); i++ {
			arg := rest[i]
			switch {
			case arg == "--config" || arg == "-config":
				if i+1 >= len(rest) {
					return serviceCommand{}, errors.New("--config requires a path")
				}
				i++
				if command.ConfigPath != "" {
					return serviceCommand{}, errors.New("--config may only be given once")
				}
				command.ConfigPath = rest[i]
			case strings.HasPrefix(arg, "--config="):
				if command.ConfigPath != "" {
					return serviceCommand{}, errors.New("--config may only be given once")
				}
				command.ConfigPath = strings.TrimPrefix(arg, "--config=")
			case strings.HasPrefix(arg, "-config="):
				if command.ConfigPath != "" {
					return serviceCommand{}, errors.New("--config may only be given once")
				}
				command.ConfigPath = strings.TrimPrefix(arg, "-config=")
			default:
				return serviceCommand{}, fmt.Errorf("unexpected argument %q", arg)
			}
		}
		if strings.TrimSpace(command.ConfigPath) == "" {
			return serviceCommand{}, errors.New("--config is required")
		}
	case serviceActionUninstall:
		if len(rest) > 0 {
			return serviceCommand{}, fmt.Errorf("unexpected argument %q", rest[0])
		}
	default:
		return serviceCommand{}, fmt.Errorf("unknown action %q (expected install or uninstall)", command.Action)
	}
	return command, nil
}

// windowsServiceArgs returns the arguments stored in the Windows service image
// path after the executable path. mgr.CreateService escapes each argument.
func windowsServiceArgs(configPath string) []string {
	return []string{"--config", configPath}
}

// taskkillArgs returns the taskkill arguments that terminate pid and its child
// processes.
func taskkillArgs(pid int) []string {
	return []string{"/PID", strconv.Itoa(pid), "/T", "/F"}
}

// serviceLogFileName is the agent log written while running as a Windows
// service, at <data dir>\nginx-ui-agent.log.
const serviceLogFileName = "nginx-ui-agent.log"

func serviceLogPath(dataDir string) string {
	return filepath.Join(dataDir, serviceLogFileName)
}

// shellCommandContext returns the platform shell command for command with a
// context attached, so the caller's timeout can cancel it. The shell itself
// comes from the platform primitive shellCommand.
func shellCommandContext(ctx context.Context, command string) *exec.Cmd {
	shell := shellCommand(command)
	cmd := exec.CommandContext(ctx, shell.Path, shell.Args[1:]...)
	cmd.Env = shell.Env
	cmd.Dir = shell.Dir
	return cmd
}

// parseNginxConfigureArguments extracts the --flag=value configure arguments
// from `nginx -V` output. It mirrors ExtractConfigureArg of the controller's
// internal/nginx/resolve_path.go: a quoted value keeps its spaces, an empty
// value stays empty (as in the --prefix= of the official Windows build), and a
// flag without "=" is ignored. Keys are returned without the leading "--".
func parseNginxConfigureArguments(output string) map[string]string {
	args := make(map[string]string)
	isSpace := func(b byte) bool {
		return b == ' ' || b == '\t' || b == '\r' || b == '\n'
	}
	i := 0
	for i < len(output) {
		idx := strings.Index(output[i:], "--")
		if idx < 0 {
			break
		}
		start := i + idx
		if start > 0 && !isSpace(output[start-1]) {
			i = start + 2
			continue
		}
		i = start + 2
		keyStart := i
		for i < len(output) && output[i] != '=' && !isSpace(output[i]) {
			i++
		}
		key := output[keyStart:i]
		if key == "" || i >= len(output) || output[i] != '=' {
			continue
		}
		i++ // skip '='
		if i < len(output) && (output[i] == '"' || output[i] == '\'') {
			quote := output[i]
			i++
			valueStart := i
			for i < len(output) && output[i] != quote {
				i++
			}
			args[key] = output[valueStart:i]
			if i < len(output) {
				i++
			}
			continue
		}
		valueStart := i
		for i < len(output) && !isSpace(output[i]) {
			i++
		}
		args[key] = output[valueStart:i]
	}
	return args
}

// resolveNginxPathFor resolves a path reported by nginx against the nginx
// prefix. It mirrors resolvePath of internal/nginx/resolve_path.go: only
// Windows resolves relative configure paths; Unix keeps them verbatim.
func resolveNginxPathFor(goos, prefix, path string) string {
	if path == "" {
		return ""
	}
	if goos != "windows" {
		return path
	}
	if windowsPathIsAbs(path) {
		return path
	}
	if prefix == "" {
		return path
	}
	return windowsPathJoin(prefix, path)
}

func resolveNginxPath(prefix, path string) string {
	return resolveNginxPathFor(runtime.GOOS, prefix, path)
}

// nginxPrefixFor chooses the prefix relative `nginx -V` paths resolve against:
// the configure-time --prefix when nginx reports one, otherwise the directory
// of the nginx executable, and finally a prefix hinted by [nginx] ConfigDir.
func nginxPrefixFor(goos, configuredPrefix, exeDir, hintedPrefix string) string {
	if goos != "windows" {
		if configuredPrefix != "" {
			return configuredPrefix
		}
		return exeDir
	}
	if configuredPrefix != "" {
		return resolveNginxPathFor(goos, exeDir, configuredPrefix)
	}
	if exeDir != "" && exeDir != "." {
		return exeDir
	}
	if hintedPrefix != "" {
		return hintedPrefix
	}
	if exeDir == "." {
		return "."
	}
	return ""
}

// configuredNginxPrefix derives a prefix hint from [nginx] ConfigDir. On a
// standard Windows install ConfigDir is <prefix>\conf, so its parent is the
// prefix.
func configuredNginxPrefix(configDir string) string {
	configDir = strings.TrimSpace(configDir)
	if configDir == "" {
		return ""
	}
	cleaned := windowsPathClean(configDir)
	if !strings.EqualFold(windowsPathBase(cleaned), "conf") {
		return ""
	}
	prefix := windowsPathDir(cleaned)
	if prefix == "." || prefix == `\` {
		return ""
	}
	return prefix
}

// nginxConfDirFor returns the nginx configuration directory: the resolved
// conf-path's directory, or the platform default (/etc/nginx on Unix,
// <prefix>\conf on Windows).
func nginxConfDirFor(goos, confPath, prefix string) string {
	if resolved := resolveNginxPathFor(goos, prefix, confPath); resolved != "" {
		if goos == "windows" {
			return windowsPathDir(resolved)
		}
		return filepath.Dir(resolved)
	}
	if goos == "windows" {
		if prefix != "" {
			return windowsPathJoin(prefix, "conf")
		}
		return "."
	}
	return "/etc/nginx"
}

// nginxConfEntryFor returns the main nginx configuration file. On Windows the
// file name comes from the resolved conf-path's base name, joined to the
// configuration directory (which may be overridden by [nginx] ConfigDir).
func nginxConfEntryFor(goos, confPath, prefix, confDir string) string {
	resolved := resolveNginxPathFor(goos, prefix, confPath)
	if resolved != "" {
		if goos == "windows" {
			return windowsPathJoin(confDir, windowsPathBase(resolved))
		}
		return resolved
	}
	if goos == "windows" {
		return windowsPathJoin(confDir, "nginx.conf")
	}
	return filepath.Join(confDir, "nginx.conf")
}

// nginxPIDPathFor returns the nginx PID file path. Windows has no candidate
// list: the path comes from the resolved pid-path only. Unix keeps the
// historical probing order.
func nginxPIDPathFor(goos, pidPath, prefix string, statExists func(string) bool) string {
	if resolved := resolveNginxPathFor(goos, prefix, pidPath); resolved != "" {
		return resolved
	}
	if goos == "windows" {
		return ""
	}
	for _, candidate := range nginxPIDPathCandidates() {
		if statExists != nil && statExists(candidate) {
			return candidate
		}
	}
	return ""
}

func nginxPIDPathCandidates() []string {
	return []string{"/var/run/nginx.pid", "/run/nginx.pid", "/tmp/nginx.pid"}
}

// nginxBinaryFallbackCandidates returns the extra nginx.exe paths to try on
// Windows when NginxSbinPath is empty and nginx is not on PATH: nginx.exe under
// the prefix hinted by [nginx] ConfigDir. Other platforms have no fallback.
func nginxBinaryFallbackCandidates(goos, configDir string) []string {
	if goos != "windows" {
		return nil
	}
	prefix := configuredNginxPrefix(configDir)
	if prefix == "" {
		return nil
	}
	return []string{windowsPathJoin(prefix, "nginx.exe")}
}

// nginxModulesPathCandidates returns candidate modules directories in order.
// On Windows relative --modules-path values resolve against the prefix and the
// default is <prefix>\modules; Unix keeps its absolute paths.
func nginxModulesPathCandidates(goos, modulesPath, prefix string) []string {
	candidates := make([]string, 0, 2)
	if modulesPath = strings.TrimSpace(modulesPath); modulesPath != "" {
		candidates = append(candidates, resolveNginxPathFor(goos, prefix, modulesPath))
	}
	if goos == "windows" {
		if prefix != "" {
			candidates = append(candidates, windowsPathJoin(prefix, "modules"))
		}
		return candidates
	}
	candidates = append(candidates, "/usr/lib/nginx/modules")
	return candidates
}

// isWindowsPathSeparator and isWindowsDriveLetter support the pure Windows
// path helpers below, which keep path resolution testable from Linux.
func isWindowsPathSeparator(b byte) bool {
	return b == '\\' || b == '/'
}

func isWindowsDriveLetter(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

// windowsPathIsAbs reports whether path is absolute in Windows terms: a
// drive-qualified path ("C:\...") or a UNC path ("\\server\share\...").
func windowsPathIsAbs(path string) bool {
	if path == "" {
		return false
	}
	if len(path) >= 2 && isWindowsDriveLetter(path[0]) && path[1] == ':' {
		return len(path) >= 3 && isWindowsPathSeparator(path[2])
	}
	if len(path) >= 2 && isWindowsPathSeparator(path[0]) && isWindowsPathSeparator(path[1]) {
		return true
	}
	return false
}

// windowsPathClean cleans a Windows path: forward slashes become backslashes,
// "." and empty segments are dropped, and ".." segments are resolved.
func windowsPathClean(path string) string {
	if path == "" {
		return "."
	}
	path = strings.ReplaceAll(path, "/", `\`)
	prefix := ""
	rest := path
	switch {
	case len(path) >= 2 && isWindowsDriveLetter(path[0]) && path[1] == ':':
		prefix = path[:2]
		rest = path[2:]
	case strings.HasPrefix(path, `\\`):
		trimmed := strings.TrimPrefix(path, `\\`)
		parts := strings.SplitN(trimmed, `\`, 3)
		switch {
		case len(parts) == 0 || parts[0] == "":
			rest = trimmed
		case len(parts) == 1:
			prefix = `\\` + parts[0]
			rest = ""
		case len(parts) == 2:
			prefix = `\\` + parts[0] + `\` + parts[1]
			rest = ""
		default:
			prefix = `\\` + parts[0] + `\` + parts[1]
			rest = parts[2]
		}
	}
	abs := strings.HasPrefix(rest, `\`)
	segments := strings.Split(rest, `\`)
	cleaned := make([]string, 0, len(segments))
	for _, segment := range segments {
		switch segment {
		case "", ".":
			continue
		case "..":
			if len(cleaned) > 0 && cleaned[len(cleaned)-1] != ".." {
				cleaned = cleaned[:len(cleaned)-1]
			} else if !abs && prefix == "" {
				cleaned = append(cleaned, "..")
			}
		default:
			cleaned = append(cleaned, segment)
		}
	}
	result := prefix
	if abs {
		result += `\`
	}
	result += strings.Join(cleaned, `\`)
	if result == "" {
		return "."
	}
	return result
}

func windowsPathJoin(elem ...string) string {
	parts := make([]string, 0, len(elem))
	for _, item := range elem {
		if item == "" {
			continue
		}
		parts = append(parts, strings.ReplaceAll(item, "/", `\`))
	}
	if len(parts) == 0 {
		return ""
	}
	return windowsPathClean(strings.Join(parts, `\`))
}

func windowsPathDir(path string) string {
	cleaned := windowsPathClean(path)
	idx := strings.LastIndex(cleaned, `\`)
	if idx < 0 {
		return "."
	}
	if idx == 0 {
		return `\`
	}
	if idx == 2 && len(cleaned) > 2 && isWindowsDriveLetter(cleaned[0]) && cleaned[1] == ':' {
		return cleaned[:3]
	}
	return cleaned[:idx]
}

func windowsPathBase(path string) string {
	cleaned := windowsPathClean(path)
	if cleaned == "" {
		return "."
	}
	idx := strings.LastIndex(cleaned, `\`)
	if idx < 0 {
		return cleaned
	}
	if idx == len(cleaned)-1 {
		return `\`
	}
	return cleaned[idx+1:]
}
