//go:build !windows

package main

import (
	"context"
	"strings"

	"github.com/0xJacky/Nginx-UI/internal/upstream/probe"
)

// isRestoreRootPath reports whether confDir is a filesystem root the restore
// handler must never replace.
func isRestoreRootPath(confDir string) bool {
	return confDir == "" || confDir == "." || confDir == "/"
}

// acceptsProbeSocketPath reports whether path is a local socket path the probe
// accepts on this platform. On Unix that is an absolute path only.
func acceptsProbeSocketPath(path string) bool {
	return strings.HasPrefix(path, "/")
}

// probeSockets probes every normalized socket. TCP and Unix sockets use the
// shared probe package unchanged.
func probeSockets(ctx context.Context, sockets []string) map[string]*probe.Status {
	return probe.PlainContext(ctx, sockets)
}

// resolveNginxPath resolves a path reported by `nginx -V`. Unix builds report
// absolute paths, so the path is used as is.
func resolveNginxPath(_, reportedPath string) string {
	return reportedPath
}

// pathTextContains reports whether nginx configuration text contains fragment.
// Unix paths are case-sensitive.
func pathTextContains(content, fragment string) bool {
	return strings.Contains(content, fragment)
}
