//go:build unembed

package router

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/cache"
	backupstore "github.com/0xJacky/Nginx-UI/internal/modules/backup/store"
	"github.com/0xJacky/Nginx-UI/internal/nodecontext"
	internaluser "github.com/0xJacky/Nginx-UI/internal/user"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/query"
	"github.com/0xJacky/Nginx-UI/settings"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/uozi-tech/cosy"
	cosyRouter "github.com/uozi-tech/cosy/router"
	cSettings "github.com/uozi-tech/cosy/settings"
	"gorm.io/driver/sqlite"
)

// backupCryptoSecret is the crypto secret the fixture uses when it writes the
// S3 credentials. app.ini carries the same value, so the artifact process can
// decrypt them through the auto-backup provider.
const backupCryptoSecret = "4a82fe17c5aab629007462b303c367d2863b7db28b95c8f869f2f815672d41d8"

// backupTestEnvironment bundles the file-backed controller database, the
// app.ini the artifact reads and the seeded auto-backup jobs.
type backupTestEnvironment struct {
	user     *model.User
	otpUser  *model.User
	token    string
	otpToken string
	confPath string
	job      *model.AutoBackup
}

// setupBackupExternalization prepares a file-backed database because the
// artifact opens the controller database from its own process; the shared
// in-memory test database is not visible across processes. app.ini carries the
// same database name, crypto secret, nginx directory and granted backup paths,
// so the artifact resolves them the way the kernel does.
func setupBackupExternalization(t *testing.T) *backupTestEnvironment {
	t.Helper()
	gin.SetMode(gin.TestMode)
	cache.InitInMemoryCache()

	originalJWTSecret := cSettings.AppSettings.JwtSecret
	originalConfPath := cSettings.ConfPath
	originalDemo := settings.NodeSettings.Demo
	originalCrypto := settings.CryptoSettings.Secret
	t.Cleanup(func() {
		cache.Shutdown()
		backupstore.Disable()
		cSettings.AppSettings.JwtSecret = originalJWTSecret
		cSettings.ConfPath = originalConfPath
		settings.NodeSettings.Demo = originalDemo
		settings.CryptoSettings.Secret = originalCrypto
		model.Use(nil)
	})
	cSettings.AppSettings.JwtSecret = "backup-router-test-secret"
	settings.NodeSettings.Demo = false
	settings.CryptoSettings.Secret = backupCryptoSecret

	dir := t.TempDir()
	nginxDir := filepath.Join(dir, "nginx")
	storageDir := filepath.Join(dir, "backups")
	require.NoError(t, os.MkdirAll(nginxDir, 0o755))
	require.NoError(t, os.MkdirAll(storageDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(nginxDir, "nginx.conf"), []byte("events {}\nhttp {}\n"), 0o644))

	confPath := filepath.Join(dir, "app.ini")
	require.NoError(t, os.WriteFile(confPath, []byte(`[app]
PageSize  = 10
JwtSecret = backup-router-test-secret

[server]
Host    = 127.0.0.1
Port    = 9000
RunMode = release

[database]
Name = backuprouter

[crypto]
Secret = `+backupCryptoSecret+`

[nginx]
ConfigDir     = `+nginxDir+`
AccessLogPath = `+filepath.Join(nginxDir, "access.log")+`
ErrorLogPath  = `+filepath.Join(nginxDir, "error.log")+`
PIDPath       = `+filepath.Join(dir, "nginx.pid")+`

[backup]
GrantedAccessPath = `+dir+`

[node]
Name = backup-router-test
Demo = false
`), 0o644))

	// The core handler the runtime fallback calls uses the process-wide database
	// cosy.InitDB installs. Register the core models first so the tables exist,
	// exactly like the kernel does.
	cosy.RegisterModels(model.GenerateAllModel()...)
	database := cosy.InitDB(sqlite.Open(filepath.Join(dir, "backuprouter.db")))
	model.Use(database)
	query.Init(database)
	require.NoError(t, backupstore.Bootstrap())

	currentUser := &model.User{
		Model:  model.Model{ID: 1},
		Name:   "admin",
		Status: true,
	}
	require.NoError(t, database.Create(currentUser).Error)
	otpUser := &model.User{
		Model:     model.Model{ID: 2},
		Name:      "otp-backup",
		Status:    true,
		Language:  "en",
		OTPSecret: []byte("otp-enabled"),
	}
	require.NoError(t, database.Create(otpUser).Error)
	job := &model.AutoBackup{
		Name: "router-archive", BackupType: model.BackupTypeNginxAndNginxUI,
		StorageType: model.StorageTypeLocal, StoragePath: storageDir,
		CronExpression: "0 0 * * *", Enabled: true,
	}
	require.NoError(t, database.Create(job).Error)

	cSettings.ConfPath = confPath
	payload, err := internaluser.GenerateJWT(currentUser)
	require.NoError(t, err)
	otpPayload, err := internaluser.GenerateJWT(otpUser)
	require.NoError(t, err)
	InstallArtifactModule(t, "backup")
	return &backupTestEnvironment{
		user: currentUser, otpUser: otpUser, token: payload.Token, otpToken: otpPayload.Token,
		confPath: confPath, job: job,
	}
}

// backupRequest re-initializes the router for every call, like the other
// artifact matrices, so a pooled Gin context cannot be reused asynchronously.
func backupRequest(t *testing.T, method, path string, body []byte, token string) *httptest.ResponseRecorder {
	t.Helper()
	return backupNodeRequest(t, method, path, body, token, 0)
}

func backupNodeRequest(t *testing.T, method, path string, body []byte, token string, nodeID uint64) *httptest.ResponseRecorder {
	t.Helper()
	cosyRouter.Init()
	InitRouter()
	request := httptest.NewRequest(method, path, strings.NewReader(string(body)))
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	if nodeID != 0 {
		request.Header.Set("X-Node-ID", strconv.FormatUint(nodeID, 10))
	}
	response := httptest.NewRecorder()
	cosyRouter.GetEngine().ServeHTTP(response, request)
	return response
}

// backupRouteHandlerString returns the Gin handler name registered for a route.
func backupRouteHandlerString(t *testing.T, method, path string) string {
	t.Helper()
	cosyRouter.Init()
	InitRouter()
	for _, route := range cosyRouter.GetEngine().Routes() {
		if route.Method == method && route.Path == path {
			return route.Handler
		}
	}
	return ""
}

// backupInstalledArtifact returns the artifact file the host copied into its
// private plugin root. A remove must delete it, while a disable keeps it.
func backupInstalledArtifact(t *testing.T) string {
	t.Helper()
	root := os.Getenv("NGINX_UI_PLUGINS_DIR")
	require.NotEmpty(t, root, "the artifact fixture did not set the plugin root")
	return filepath.Join(root, "backup", "1.0.0", artifactModuleName("backup"))
}

type backupNavigationPageState struct {
	Path    string `json:"path"`
	Module  string `json:"module"`
	Enabled bool   `json:"enabled"`
}

func backupNavigationPage(t *testing.T, token string) (*backupNavigationPageState, bool) {
	t.Helper()
	response := backupRequest(t, http.MethodGet, "/api/modules/navigation", nil, token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	var payload struct {
		Pages []backupNavigationPageState `json:"pages"`
	}
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &payload))
	for index := range payload.Pages {
		if payload.Pages[index].Path == "/backup" {
			return &payload.Pages[index], true
		}
	}
	return nil, false
}

// TestBackupArtifactServesTheMovedAPI proves the migrated archive download and
// auto-backup API are answered by the artifact process.
func TestBackupArtifactServesTheMovedAPI(t *testing.T) {
	env := setupBackupExternalization(t)

	list := backupRequest(t, http.MethodGet, "/api/auto_backup", nil, env.token)
	require.Equal(t, http.StatusOK, list.Code, list.Body.String())
	var payload struct {
		Data []struct {
			ID   uint64 `json:"id"`
			Name string `json:"name"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(list.Body.Bytes(), &payload))
	require.Len(t, payload.Data, 1)
	require.Equal(t, env.job.Name, payload.Data[0].Name)

	detail := backupRequest(t, http.MethodGet,
		"/api/auto_backup/"+strconv.FormatUint(env.job.ID, 10), nil, env.token)
	require.Equal(t, http.StatusOK, detail.Code, detail.Body.String())
	require.Contains(t, detail.Body.String(), env.job.Name)

	dir := filepath.Dir(env.confPath)
	body := []byte(`{"name":"artifact-created","backup_type":"nginx_and_nginx_ui",` +
		`"storage_type":"local","storage_path":` + strconv.Quote(filepath.Join(dir, "backups")) + `,` +
		`"cron_expression":"0 3 * * *","enabled":false}`)
	created := backupRequest(t, http.MethodPost, "/api/auto_backup", body, env.token)
	require.Equal(t, http.StatusOK, created.Code, created.Body.String())
	require.Contains(t, created.Body.String(), "artifact-created")
	var row model.AutoBackup
	require.NoError(t, model.UseDB().Where("name = ?", "artifact-created").First(&row).Error)
	require.Equal(t, uint64(1), row.Version)

	archive := backupRequest(t, http.MethodGet, "/api/backup", nil, env.token)
	require.Equal(t, http.StatusOK, archive.Code, archive.Body.String())
	require.Contains(t, archive.Header().Get("Content-Type"), "application/zip")
	require.Contains(t, archive.Header().Get("Content-Disposition"), "attachment")
	require.NotEmpty(t, archive.Header().Get("X-Backup-Security"))
	require.True(t, strings.HasPrefix(archive.Body.String(), "PK"),
		"the artifact must relay the ZIP body")
}

// TestBackupRoutesRejectAnonymousAndInvalidTokens keeps the authentication
// boundary of the migrated backup prefix.
func TestBackupRoutesRejectAnonymousAndInvalidTokens(t *testing.T) {
	setupBackupExternalization(t)
	for _, token := range []string{"", "not-a-valid-credential"} {
		for _, target := range []struct {
			method string
			path   string
		}{
			{http.MethodGet, "/api/auto_backup"},
			{http.MethodGet, "/api/auto_backup/1"},
			{http.MethodPost, "/api/auto_backup"},
			{http.MethodDelete, "/api/auto_backup/1"},
			{http.MethodGet, "/api/backup"},
		} {
			response := backupRequest(t, target.method, target.path, nil, token)
			require.Equal(t, http.StatusForbidden, response.Code,
				"%s %s: %s", target.method, target.path, response.Body.String())
			require.JSONEq(t, `{"message":"Authorization failed"}`, response.Body.String())
		}
	}
}

// TestBackupSecureSessionGatesStayAheadOfTheArtifact keeps the step-up gate on
// the moved routes: an OTP user without a secure session is refused before the
// dispatch, even after the artifact is uninstalled.
func TestBackupSecureSessionGatesStayAheadOfTheArtifact(t *testing.T) {
	env := setupBackupExternalization(t)
	requireGate := func() {
		for _, target := range []struct {
			method string
			path   string
		}{
			{http.MethodGet, "/api/backup"},
			{http.MethodPost, "/api/auto_backup"},
			{http.MethodPost, "/api/auto_backup/1/run"},
			{http.MethodPost, "/api/auto_backup/test_s3"},
			{http.MethodPatch, "/api/auto_backup/1"},
		} {
			response := backupRequest(t, target.method, target.path, nil, env.otpToken)
			require.Equal(t, http.StatusUnauthorized, response.Code,
				"%s %s: %s", target.method, target.path, response.Body.String())
			require.Contains(t, response.Body.String(), "Secure Session ID is empty")
		}
	}
	requireGate()

	UninstallArtifactModule(t, "backup")
	requireGate()
	InstallArtifactModule(t, "backup")
}

// TestBackupRouteHandlerSelectsWhoServes pins the wrapper selection: only a
// runtime node uses the core handler, while a local full core dispatches to the
// artifact.
func TestBackupRouteHandlerSelectsWhoServes(t *testing.T) {
	gin.SetMode(gin.TestMode)
	tests := []struct {
		name        string
		node        *model.Node
		wantRuntime bool
	}{
		{name: "local full core", node: nil, wantRuntime: false},
		{name: "runtime node", node: &model.Node{Kind: model.NodeKindRuntime}, wantRuntime: true},
		{name: "full node", node: &model.Node{Kind: model.NodeKindFull}, wantRuntime: false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			runtimeServed, artifactServed := false, false
			handler := backupRouteHandler(
				func(*gin.Context) { runtimeServed = true },
				func(*gin.Context) { artifactServed = true },
			)
			context, _ := gin.CreateTestContext(httptest.NewRecorder())
			context.Request = httptest.NewRequest(http.MethodGet, "/api/auto_backup", nil)
			if test.node != nil {
				nodecontext.Set(context, test.node)
			}
			handler(context)
			require.Equal(t, test.wantRuntime, runtimeServed)
			require.Equal(t, !test.wantRuntime, artifactServed)
		})
	}
}

// TestBackupRuntimeNodeUsesTheCoreHandler proves a runtime node keeps the
// controller-served auto-backup list even after the artifact is removed, while
// the local full core answers 404.
func TestBackupRuntimeNodeUsesTheCoreHandler(t *testing.T) {
	env := setupBackupExternalization(t)
	node := &model.Node{
		Name:    "backup-runtime-agent",
		URL:     "http://127.0.0.1:1",
		Kind:    model.NodeKindRuntime,
		Enabled: true,
	}
	require.NoError(t, model.UseDB().Create(node).Error)

	response := backupNodeRequest(t, http.MethodGet, "/api/auto_backup", nil, env.token, node.ID)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Contains(t, response.Body.String(), env.job.Name)

	UninstallArtifactModule(t, "backup")
	local := backupRequest(t, http.MethodGet, "/api/auto_backup", nil, env.token)
	require.Equal(t, http.StatusNotFound, local.Code, local.Body.String())
	runtimeServed := backupNodeRequest(t, http.MethodGet, "/api/auto_backup", nil, env.token, node.ID)
	require.Equal(t, http.StatusOK, runtimeServed.Code, runtimeServed.Body.String())
	require.Contains(t, runtimeServed.Body.String(), env.job.Name)

	InstallArtifactModule(t, "backup")
}

// TestBackupRestoreRoutesStayCoreOwned pins the ownership boundary: the restore
// routes are registered by router/routers.go with their original gates and they
// survive an artifact uninstall, while the manifest never claims them.
func TestBackupRestoreRoutesStayCoreOwned(t *testing.T) {
	env := setupBackupExternalization(t)
	assertCoreOwned := func() {
		restore := backupRouteHandlerString(t, http.MethodPost, "/api/restore")
		require.Contains(t, restore, "RestoreBackup")
		require.NotContains(t, restore, "DispatchLegacy",
			"the restore route must stay core-owned, not dispatched to the artifact")
		setupRestore := backupRouteHandlerString(t, http.MethodPost, "/api/setup/restore")
		require.Contains(t, setupRestore, "RestoreBackup")
		require.NotContains(t, setupRestore, "DispatchLegacy",
			"setup restore must stay core-owned, not dispatched to the artifact")
	}
	assertCoreOwned()

	manifestResponse := backupRequest(t, http.MethodGet, "/api/plugins/backup", nil, env.token)
	require.Equal(t, http.StatusOK, manifestResponse.Code, manifestResponse.Body.String())
	var plugin struct {
		Manifest struct {
			LegacyRoutes []struct {
				Prefix string `json:"prefix"`
			} `json:"legacy_routes"`
		} `json:"manifest"`
	}
	require.NoError(t, json.Unmarshal(manifestResponse.Body.Bytes(), &plugin))
	for _, route := range plugin.Manifest.LegacyRoutes {
		require.NotEqual(t, "/api/restore", route.Prefix)
		require.NotEqual(t, "/api/setup/restore", route.Prefix)
	}

	UninstallArtifactModule(t, "backup")
	assertCoreOwned()
	InstallArtifactModule(t, "backup")
	assertCoreOwned()
}

// TestBackupModuleIsListedAsAnExternalModule checks the manifest, the page
// attribution and that no compiled backup builtin remains.
func TestBackupModuleIsListedAsAnExternalModule(t *testing.T) {
	env := setupBackupExternalization(t)

	response := backupRequest(t, http.MethodGet, "/api/plugins", nil, env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	var payload struct {
		Plugins []struct {
			Manifest struct {
				Name             string            `json:"name"`
				Builtin          bool              `json:"builtin"`
				Permissions      []string          `json:"permissions"`
				Provides         []string          `json:"provides"`
				Capabilities     []string          `json:"capabilities"`
				Pages            []string          `json:"pages"`
				CapabilityScopes map[string]string `json:"capability_scopes"`
				LegacyRoutes     []struct {
					Prefix string `json:"prefix"`
				} `json:"legacy_routes"`
				Env map[string]string `json:"env"`
			} `json:"manifest"`
		} `json:"plugins"`
	}
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &payload))
	var found bool
	for _, plugin := range payload.Plugins {
		if plugin.Manifest.Name != "backup" {
			continue
		}
		found = true
		require.False(t, plugin.Manifest.Builtin, "backup is still a builtin")
		require.Contains(t, plugin.Manifest.Permissions, "http")
		require.Contains(t, plugin.Manifest.Permissions, "secrets")
		require.Equal(t, []string{"backup"}, plugin.Manifest.Provides)
		require.Equal(t, []string{"files"}, plugin.Manifest.Capabilities)
		require.Equal(t, "local", plugin.Manifest.CapabilityScopes["files"])
		require.Equal(t, []string{"/backup"}, plugin.Manifest.Pages)
		require.Equal(t, env.confPath, plugin.Manifest.Env["NGINX_UI_CONFIG_PATH"])
		prefixes := make([]string, 0, len(plugin.Manifest.LegacyRoutes))
		for _, route := range plugin.Manifest.LegacyRoutes {
			prefixes = append(prefixes, route.Prefix)
		}
		require.ElementsMatch(t, []string{"/api/backup", "/api/auto_backup"}, prefixes,
			"the artifact must claim only the moved routes")
	}
	require.True(t, found, "the backup artifact is not registered")

	page, found := backupNavigationPage(t, env.token)
	require.True(t, found, "the backup page is not attributed to the backup artifact")
	require.Equal(t, "backup", page.Module)
	require.True(t, page.Enabled)
}

// TestBackupModuleLifecycle covers disable, enable, remove, purge and reinstall.
// The artifact serves the moved API; a missing artifact is a 404 rather than a
// fallback to a compiled handler.
func TestBackupModuleLifecycle(t *testing.T) {
	env := setupBackupExternalization(t)
	status := func() int {
		return backupRequest(t, http.MethodGet, "/api/auto_backup", nil, env.token).Code
	}
	require.Equal(t, http.StatusOK, status())
	require.FileExists(t, backupInstalledArtifact(t))

	response := backupRequest(t, http.MethodPost, "/api/plugins/backup/disable", nil, env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, http.StatusNotFound, status())
	require.FileExists(t, backupInstalledArtifact(t), "disabling a module must keep its artifact")
	page, found := backupNavigationPage(t, env.token)
	require.True(t, found, "a disabled module keeps its page in the navigation")
	require.False(t, page.Enabled, "a disabled backup module must hide the page")
	// The core restore route survives a disable.
	require.Contains(t, backupRouteHandlerString(t, http.MethodPost, "/api/restore"), "RestoreBackup")

	response = backupRequest(t, http.MethodPost, "/api/plugins/backup/enable", nil, env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, http.StatusOK, status())

	response = backupRequest(t, http.MethodDelete, "/api/plugins/backup", nil, env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, http.StatusNotFound, status())
	require.NoFileExists(t, backupInstalledArtifact(t), "uninstalling a module must remove its artifact")
	_, found = backupNavigationPage(t, env.token)
	require.False(t, found, "removing the backup module must hide the page")
	require.Contains(t, backupRouteHandlerString(t, http.MethodPost, "/api/restore"), "RestoreBackup")

	InstallArtifactModule(t, "backup")
	require.Equal(t, http.StatusOK, status())
	require.FileExists(t, backupInstalledArtifact(t))
	page, found = backupNavigationPage(t, env.token)
	require.True(t, found)
	require.True(t, page.Enabled)

	response = backupRequest(t, http.MethodDelete, "/api/plugins/backup?purge=true", nil, env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, http.StatusNotFound, status())
	require.NoFileExists(t, backupInstalledArtifact(t), "purging a module must remove its artifact")

	InstallArtifactModule(t, "backup")
	require.Equal(t, http.StatusOK, status())
	require.FileExists(t, backupInstalledArtifact(t))
}
