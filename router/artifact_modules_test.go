//go:build unembed

package router

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"testing"

	plugins "github.com/0xJacky/Nginx-UI/api/plugins"
	"github.com/stretchr/testify/require"
)

// The artifact fixture builds a controller module once per test package and
// installs it into the process-wide module host. Later notify, metrics-display,
// audit and ai router tests reuse it instead of duplicating the build and
// install wiring.
var (
	artifactModulesOnce sync.Once
	artifactModulesRoot string
	artifactModulesErr  error
	// artifactBuilds holds one sync.Once per cmd/plugins directory so a second
	// test reuses the binary built by the first one.
	artifactBuilds sync.Map
)

type artifactBuild struct {
	once sync.Once
	err  error
}

// artifactModuleName returns the file name the core expects for the controller
// module under cmd/plugins/<dir>. It mirrors .github/scripts/build-modules.sh
// and the installers in api/plugins/bundled_controller.go.
func artifactModuleName(dir string) string {
	return "nginx-" + dir + "-module"
}

// artifactModulesDir returns the shared artifact directory of the package and,
// on first use, points the module host at temporary roots. The environment is
// set with os.Setenv rather than t.Setenv because the directory and every built
// artifact must outlive one test.
func artifactModulesDir(t *testing.T) string {
	t.Helper()
	artifactModulesOnce.Do(func() {
		root, err := os.MkdirTemp("", "nginx-ui-artifact-modules-")
		if err != nil {
			artifactModulesErr = err
			return
		}
		artifactModulesRoot = root
		// Keep the built artifacts and the host state out of /etc/nginx-ui.
		_ = os.Setenv("NGINX_UI_MODULES_DIR", root)
		_ = os.Setenv("NGINX_UI_PLUGINS_DIR", filepath.Join(root, "plugins"))
		_ = os.Setenv("NGINX_UI_MODULE_DATA_ROOT", filepath.Join(root, "module-data"))
	})
	require.NoError(t, artifactModulesErr)
	return artifactModulesRoot
}

// InstallArtifactModule builds cmd/plugins/<dir> once per package, publishes it
// in the shared modules directory as nginx-<dir>-module and installs every
// bundled controller artifact that is present through
// plugins.EnsureBundledControllerModules. The module must already have an
// installer in api/plugins/bundled_controller.go.
func InstallArtifactModule(t *testing.T, dir string) {
	t.Helper()
	root := artifactModulesDir(t)
	value, _ := artifactBuilds.LoadOrStore(dir, &artifactBuild{})
	build := value.(*artifactBuild)
	build.once.Do(func() {
		target := filepath.Join(root, runtime.GOOS+"-"+runtime.GOARCH)
		if err := os.MkdirAll(target, 0o755); err != nil {
			build.err = err
			return
		}
		artifact := filepath.Join(target, artifactModuleName(dir))
		// Use the same tags as the release script so the fixture exercises the
		// artifact the image ships.
		cmd := exec.Command("go", "build", "-tags=unembed", "-o", artifact, "./cmd/plugins/"+dir)
		cmd.Dir = ".."
		// The cert-store, acme-controller, nginx-management, backup,
		// users-ext, dns-controller and nodes artifacts open the core SQLite
		// database from their own process, so gorm's CGO-backed SQLite driver
		// must be linked. Every other artifact stays on the CGO-free build.
		cgo := "0"
		if dir == "cert-store" || dir == "acme-controller" || dir == "nginx-management" || dir == "backup" || dir == "users-ext" || dir == "dns-controller" || dir == "nodes" {
			cgo = "1"
		}
		cmd.Env = append(os.Environ(), "CGO_ENABLED="+cgo, "GOWORK=off")
		if out, err := cmd.CombinedOutput(); err != nil {
			build.err = fmt.Errorf("build %s artifact: %w: %s", dir, err, out)
		}
	})
	require.NoError(t, build.err)
	require.NoError(t, plugins.EnsureBundledControllerModules())
}

// nginxManagementNodeModuleName is the module that owns the nginx-management
// record and file surface. The local full core is the local node (node key 0),
// so the controller host runs the same artifact a runtime agent installs.
const nginxManagementNodeModuleName = "nginx-management-node"

// nginxManagementNodeArtifact is the artifact file name the module manifest
// points at. It differs from the module name because the binary ships as
// nginx-management-node-module.
const nginxManagementNodeArtifact = "nginx-management-node-module"

// InstallNginxManagementNodeModule builds the nginx-management node module once
// per test binary and installs it into the process-wide local module host as
// the local node's module. It points the host at the shared artifact directory
// and a throwaway module data root before the host is built, so the node
// database (<NGINX_UI_MODULE_DATA_ROOT>/0/nginx-management.db) stays inside the
// test tree instead of /etc/nginx-ui.
//
// The artifact is CGO-free: the node module opens its SQLite database through
// the pure-Go driver, exactly like the binary the agent ships. The build is
// cached by artifact name so a second test reuses the binary. The package host
// is dropped first because an earlier test may have built it against another
// module data root.
func InstallNginxManagementNodeModule(t *testing.T) {
	t.Helper()
	root := artifactModulesDir(t)
	value, _ := artifactBuilds.LoadOrStore(nginxManagementNodeArtifact, &artifactBuild{})
	build := value.(*artifactBuild)
	build.once.Do(func() {
		target := filepath.Join(root, runtime.GOOS+"-"+runtime.GOARCH)
		if err := os.MkdirAll(target, 0o755); err != nil {
			build.err = err
			return
		}
		artifact := filepath.Join(target, nginxManagementNodeArtifact)
		cmd := exec.Command("go", "build", "-tags=unembed", "-o", artifact, "./cmd/nginx-management-node-module")
		cmd.Dir = ".."
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOWORK=off")
		if out, err := cmd.CombinedOutput(); err != nil {
			build.err = fmt.Errorf("build %s artifact: %w: %s", nginxManagementNodeArtifact, err, out)
		}
	})
	require.NoError(t, build.err)
	plugins.ResetHostForTest()
	// A previous test's install persisted the module manifest, including the
	// nginx directory environment of that test, in the host state file. Remove
	// it so the install below binds the worker to this test's settings, whose
	// temporary nginx tree is gone once the previous test ends.
	_, err := plugins.UninstallArtifactModuleForTest(nginxManagementNodeModuleName)
	require.NoError(t, err)
	require.NoError(t, plugins.EnsureLocalModuleForTest(nginxManagementNodeModuleName))
}

// nginxManagementNodeInstalledArtifact returns the installed entry of the node
// module. A disable keeps it while an uninstall removes it.
func nginxManagementNodeInstalledArtifact(t *testing.T) string {
	t.Helper()
	path, err := plugins.LocalModuleArtifactPathForTest(nginxManagementNodeModuleName)
	require.NoError(t, err)
	return path
}

// UninstallArtifactModule removes a module installed by InstallArtifactModule.
// Calling InstallArtifactModule again reinstalls it, so a test can cover
// remove, reinstatement and the post-removal 404.
func UninstallArtifactModule(t *testing.T, name string) {
	t.Helper()
	_, err := plugins.UninstallArtifactModuleForTest(name)
	require.NoError(t, err)
}

// TestMain stops every resident artifact the package started.
func TestMain(m *testing.M) {
	code := m.Run()
	plugins.CloseHostForTest()
	os.Exit(code)
}
