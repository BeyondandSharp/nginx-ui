package nginxc

import (
	"context"
	"path/filepath"
	"regexp"
	"strings"
)

// Conventional fallbacks used when neither Config nor `nginx -V` names a path.
const (
	defaultConfigDir     = "/etc/nginx"
	defaultConfigPath    = "/etc/nginx/nginx.conf"
	defaultPIDPath       = "/etc/nginx/nginx.pid"
	defaultAccessLogPath = "/var/log/nginx/access.log"
	defaultErrorLogPath  = "/var/log/nginx/error.log"
)

// versionTokenRe finds the nginx core version token in `nginx -V` output.
// Distributions such as Tengine and OpenResty name the core version after
// "nginx/" or "openresty/".
var versionTokenRe = regexp.MustCompile(`(?:nginx|openresty)/([0-9][0-9A-Za-z._-]*)`)

// addModuleVersionRe strips a trailing version from an --add-module path, for
// example "ngx_devel_kit-0.3.3" -> "ngx_devel_kit".
var addModuleVersionRe = regexp.MustCompile(`-[0-9][0-9.]*$`)

// discover resolves the configured paths. When ConfigDir is empty it runs
// `nginx -V` once and derives the paths from the configure arguments. The
// result is cached even when the command fails, so a broken installation does
// not spawn a new probe on every call; the documented fallbacks are used
// instead.
func (c *Controller) discover(ctx context.Context) Info {
	c.discoveryMu.Lock()
	defer c.discoveryMu.Unlock()

	if c.discovered {
		return c.info
	}

	info := Info{SbinPath: c.sbin}

	// `nginx -V` is only required for path discovery when ConfigDir is
	// unknown. Version and module reporting loads it lazily in version.
	var configureOutput string
	if c.cfg.ConfigDir == "" {
		if c.versionLoaded {
			configureOutput = c.versionOutput
		} else {
			c.versionLoaded = true
			output, _, err := c.run(ctx, c.sbin, "-V")
			if err == nil {
				c.versionOutput = output
				configureOutput = output
			}
		}
	}

	var (
		confPath     string
		prefixPath   string
		pidPath      string
		accessLog    string
		errorLogPath string
	)
	if configureOutput != "" {
		confPath = extractConfigureArg(configureOutput, "--conf-path")
		prefixPath = extractConfigureArg(configureOutput, "--prefix")
		pidPath = extractConfigureArg(configureOutput, "--pid-path")
		accessLog = extractConfigureArg(configureOutput, "--http-log-path")
		errorLogPath = extractConfigureArg(configureOutput, "--error-log-path")
	}

	configDir := c.cfg.ConfigDir
	if configDir == "" {
		switch {
		case confPath != "":
			configDir = filepath.Dir(confPath)
		case c.cfg.ConfigPath != "":
			configDir = filepath.Dir(c.cfg.ConfigPath)
		case prefixPath != "":
			configDir = prefixPath
		default:
			configDir = defaultConfigDir
		}
	}
	info.ConfigDir = configDir

	info.ConfigPath = c.cfg.ConfigPath
	if info.ConfigPath == "" {
		if confPath != "" {
			info.ConfigPath = confPath
		} else {
			info.ConfigPath = filepath.Join(configDir, "nginx.conf")
		}
	}

	info.PIDPath = c.cfg.PIDPath
	if info.PIDPath == "" {
		if pidPath != "" {
			info.PIDPath = pidPath
		} else {
			info.PIDPath = defaultPIDPath
		}
	}

	info.AccessLogPath = c.cfg.AccessLogPath
	if info.AccessLogPath == "" {
		if accessLog != "" {
			info.AccessLogPath = accessLog
		} else {
			info.AccessLogPath = defaultAccessLogPath
		}
	}

	info.ErrorLogPath = c.cfg.ErrorLogPath
	if info.ErrorLogPath == "" {
		if errorLogPath != "" {
			info.ErrorLogPath = errorLogPath
		} else {
			info.ErrorLogPath = defaultErrorLogPath
		}
	}

	c.info = info
	c.discovered = true
	return c.info
}

// version returns the cached `nginx -V` output, running the command on first
// use. A failed run is cached as an empty output.
func (c *Controller) version(ctx context.Context) string {
	c.discoveryMu.Lock()
	defer c.discoveryMu.Unlock()

	if c.versionLoaded {
		return c.versionOutput
	}
	c.versionLoaded = true

	output, _, err := c.run(ctx, c.sbin, "-V")
	if err != nil {
		return ""
	}
	c.versionOutput = output
	return output
}

// extractConfigureArg returns the value of a `--flag=value` entry from
// `nginx -V` output. The flag may be given with or without its leading dashes.
// Quoted values are unwrapped; unquoted values end at the next ` --` or line
// break. It returns "" when the flag is absent or has no value.
func extractConfigureArg(output, flag string) string {
	if output == "" || flag == "" {
		return ""
	}
	if !strings.HasPrefix(flag, "--") {
		flag = "--" + flag
	}

	needle := flag + "="
	index := strings.Index(output, needle)
	if index == -1 {
		return ""
	}

	value := strings.TrimLeft(output[index+len(needle):], " \t")
	if value == "" {
		return ""
	}

	if value[0] == '"' || value[0] == '\'' {
		quote := value[0]
		rest := value[1:]
		if end := strings.IndexByte(rest, quote); end >= 0 {
			return strings.TrimSpace(rest[:end])
		}
		return strings.TrimSpace(rest)
	}

	end := len(value)
	if index := strings.Index(value, " --"); index != -1 && index < end {
		end = index
	}
	if index := strings.IndexAny(value, "\r\n"); index != -1 && index < end {
		end = index
	}
	return strings.TrimSpace(value[:end])
}

// parseVersion extracts the version from `nginx -V` output. It prefers the
// nginx/openresty token and falls back to the first non-empty line.
func parseVersion(output string) string {
	if match := versionTokenRe.FindStringSubmatch(output); match != nil {
		return match[1]
	}
	for _, line := range strings.Split(output, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			return line
		}
	}
	return ""
}

// parseModules derives readable module names from `nginx -V` configure
// arguments, preserving output order and dropping duplicates.
//
//   - --with-NAME[_module][=VALUE] becomes NAME, for example
//     --with-http_ssl_module becomes "http_ssl".
//   - --add-module=PATH and --add-dynamic-module=PATH become the base name of
//     PATH with a trailing version removed, for example
//     /build/ngx_brotli-1.0.0 becomes "ngx_brotli".
func parseModules(output string) []string {
	if output == "" {
		return nil
	}

	modules := make([]string, 0)
	seen := make(map[string]struct{})
	add := func(name string) {
		name = strings.TrimSpace(name)
		if name == "" {
			return
		}
		if _, ok := seen[name]; ok {
			return
		}
		seen[name] = struct{}{}
		modules = append(modules, name)
	}

	for _, token := range strings.Fields(output) {
		switch {
		case strings.HasPrefix(token, "--with-"):
			name := strings.TrimPrefix(token, "--with-")
			if index := strings.IndexByte(name, '='); index >= 0 {
				name = name[:index]
			}
			name = strings.Trim(name, `"'`)
			name = strings.TrimSuffix(name, "_module")
			add(name)
		case strings.HasPrefix(token, "--add-module="):
			add(moduleNameFromPath(strings.TrimPrefix(token, "--add-module=")))
		case strings.HasPrefix(token, "--add-dynamic-module="):
			add(moduleNameFromPath(strings.TrimPrefix(token, "--add-dynamic-module=")))
		}
	}

	if len(modules) == 0 {
		return nil
	}
	return modules
}

// moduleNameFromPath reduces an --add-module value to a readable base name.
func moduleNameFromPath(path string) string {
	path = strings.Trim(path, `"'`)
	if path == "" {
		return ""
	}
	name := filepath.Base(path)
	return addModuleVersionRe.ReplaceAllString(name, "")
}
