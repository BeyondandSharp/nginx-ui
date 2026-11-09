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
		// The cert-store, acme-controller, nginx-management, log-store, backup,
		// users-ext, dns-controller and nodes artifacts open the core SQLite
		// database from their own process, so gorm's CGO-backed SQLite driver
		// must be linked. Every other artifact stays on the CGO-free build.
		cgo := "0"
		if dir == "cert-store" || dir == "acme-controller" || dir == "nginx-management" || dir == "log-store" || dir == "backup" || dir == "users-ext" || dir == "dns-controller" || dir == "nodes" {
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

// UninstallArtifactModule removes a module installed by InstallArtifactModule.
// Calling InstallArtifactModule again reinstalls it, so a test can cover
// remove, reinstatement and the post-removal 404.
func UninstallArtifactModule(t *testing.T, name string) {
	t.Helper()
	_, err := plugins.UninstallArtifactModuleForTest(name)
	require.NoError(t, err)
}

// TestMain stops every resident artifact the package started. The controller
// artifacts are request-scoped workers, but the log-store module is a daemon:
// without this close its process would outlive the test binary.
func TestMain(m *testing.M) {
	code := m.Run()
	plugins.CloseHostForTest()
	os.Exit(code)
}
