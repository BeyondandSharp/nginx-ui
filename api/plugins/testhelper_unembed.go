//go:build unembed

package plugins

import (
	"context"
	"fmt"
	"path/filepath"
)

// UninstallArtifactModuleForTest removes one locally installed module and
// returns the modules removed, matching the authenticated
// DELETE /api/plugins/<name> route without its HTTP guards. The router artifact
// fixture uses it to cover remove, reinstatement and the post-removal 404
// without reaching into package internals.
//
// The file is build-tagged so the exported helper exists only in test builds.
func UninstallArtifactModuleForTest(name string) ([]string, error) {
	h, err := getHost()
	if err != nil {
		return nil, err
	}
	return h.Uninstall(name, false)
}

// EnsureLocalModuleForTest installs one bundled module through the same
// ensureLocalModule path a request uses, so a router test can exercise a node
// module's real handlers without reaching into package internals. The artifact
// must already be published under NGINX_UI_MODULES_DIR; the router artifact
// fixture builds it first. The host is built on first use, which is why the
// caller sets the module and data directories before calling this helper.
func EnsureLocalModuleForTest(name string) error {
	return ensureLocalModule(context.Background(), name)
}

// LocalModuleArtifactPathForTest returns the installed entry path of one local
// module, whether it is enabled or not. The router fixture uses it to prove a
// disable keeps the artifact while an uninstall removes it.
func LocalModuleArtifactPathForTest(name string) (string, error) {
	h, err := getHost()
	if err != nil {
		return "", err
	}
	state, ok := h.Status(name)
	if !ok {
		return "", fmt.Errorf("module %q is not installed", name)
	}
	return filepath.Join(h.Root(), state.Name, state.Version, filepath.Base(state.Entry)), nil
}

// ResetHostForTest stops every worker and daemon of the process-wide local
// module host, then drops it. The router artifact fixture uses it after a test
// bound the builtin storage providers to a throwaway database, so the next test
// rebuilds the host against its own database and settings instead of inheriting
// the previous test's handles. Stopping first keeps a resident daemon from
// outliving the test that started it.
func ResetHostForTest() {
	CloseHostForTest()
}

// CloseHostForTest stops every daemon and worker the process-wide host started
// and then drops it. A test binary that installed a resident artifact calls it
// from TestMain so no child process outlives the test run.
func CloseHostForTest() {
	if host != nil {
		_ = host.Close()
	}
	resetHostForTest()
}
