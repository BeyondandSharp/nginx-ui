package agentnode

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/0xJacky/Nginx-UI/api/system"
	"github.com/0xJacky/Nginx-UI/internal/agentnode"
	"github.com/0xJacky/Nginx-UI/internal/agentupgrade"
	"github.com/0xJacky/Nginx-UI/internal/nodeauth"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/query"
	"github.com/0xJacky/Nginx-UI/settings"
	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

const (
	apiUpgradeFromVersion = "v3.0.5+agent.202611010900"
	apiUpgradeToVersion   = "v3.0.6+agent.202612051200"
)

// apiUpgradeFakeAgent serves the §4.3 upgrade contract of a standalone agent
// to the API tests. It records the calls and can fail a step on purpose.
type apiUpgradeFakeAgent struct {
	mu sync.Mutex

	fromVersion    string
	toVersion      string
	keepOldVersion bool

	healthVersion string
	healthStatus  int

	uploads     int
	uploadQuery string
	uploadBody  []byte

	confirmCalls int
	confirmQuery string
	nginxPID     int

	rollbacks int
	// state is the unfinished upgrade the fake preflight reports.
	state map[string]any
}

func newAPIUpgradeFakeAgent() *apiUpgradeFakeAgent {
	return &apiUpgradeFakeAgent{
		fromVersion:   apiUpgradeFromVersion,
		toVersion:     apiUpgradeToVersion,
		healthVersion: apiUpgradeFromVersion,
		nginxPID:      1200,
	}
}

func (f *apiUpgradeFakeAgent) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.URL.Path == "/api/node" && r.Method == http.MethodGet:
		writeUpgradeTestJSON(w, http.StatusOK, map[string]any{
			"node_runtime_info": map[string]any{
				"os":      "linux",
				"arch":    "arm64",
				"ex_path": "/usr/bin/nginx-ui-agent",
				"cur_version": map[string]any{
					"version": f.fromVersion, "build_id": 0, "total_build": 0, "short_hash": "abc12345",
				},
				"in_docker": false,
			},
			"version":        f.fromVersion,
			"agent_mode":     true,
			"agent_protocol": 2,
		})
	case r.URL.Path == "/api/agent/info" && r.Method == http.MethodGet:
		writeUpgradeTestJSON(w, http.StatusOK, map[string]any{
			"agent_mode":     true,
			"agent_protocol": 2,
			"capabilities": []string{
				"analytic", "nginx", "config", "self_check", "sites", "files",
				"probe", "cert_sync", "logs", "upgrade",
			},
		})
	case r.URL.Path == "/api/agent/upgrade" && r.Method == http.MethodGet:
		writeUpgradeTestJSON(w, http.StatusOK, map[string]any{
			"version":               f.fromVersion,
			"ex_path":               "/usr/bin/nginx-ui-agent",
			"os":                    "linux",
			"arch":                  "arm64",
			"previous_version":      "v3.0.0+agent.202601010900",
			"previous_path":         "/usr/bin/nginx-ui-agent.previous",
			"rollback_available":    true,
			"watchdog_supported":    true,
			"service_restart_cmd":   "/etc/init.d/nginx-ui restart",
			"restart_cmd_available": true,
			"paired_only":           true,
			"legacy_allowed":        false,
			"busy":                  false,
			"disk_free_bytes":       64 << 20,
			"nginx":                 map[string]any{"running": true, "pid": 1200},
			"state":                 f.state,
		})
	case r.URL.Path == "/api/agent/upgrade" && r.Method == http.MethodPut:
		f.mu.Lock()
		f.uploads++
		f.uploadQuery = r.URL.RawQuery
		f.mu.Unlock()
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		f.mu.Lock()
		f.uploadBody = body
		if !f.keepOldVersion {
			f.healthVersion = f.toVersion
		}
		f.mu.Unlock()
		writeUpgradeTestJSON(w, http.StatusAccepted, map[string]any{
			"message":         "ok",
			"upgrade_id":      r.URL.Query().Get("upgrade_id"),
			"from_version":    f.fromVersion,
			"to_version":      f.toVersion,
			"staged_sha256":   r.URL.Query().Get("sha256"),
			"previous_path":   "/usr/bin/nginx-ui-agent.previous",
			"restart_pending": true,
		})
	case r.URL.Path == "/healthz" && r.Method == http.MethodGet:
		f.mu.Lock()
		status, version := f.healthStatus, f.healthVersion
		f.mu.Unlock()
		if status != 0 {
			w.WriteHeader(status)
			return
		}
		writeUpgradeTestJSON(w, http.StatusOK, map[string]any{
			"status": "ok", "version": version, "instance_id": "boot-instance",
		})
	case r.URL.Path == "/api/agent/upgrade/confirm" && r.Method == http.MethodPost:
		f.mu.Lock()
		f.confirmCalls++
		f.confirmQuery = r.URL.RawQuery
		pid := f.nginxPID
		f.mu.Unlock()
		writeUpgradeTestJSON(w, http.StatusOK, map[string]any{
			"message": "ok",
			"state":   "confirmed",
			"nginx":   map[string]any{"running": true, "pid": pid},
		})
	case r.URL.Path == "/api/agent/upgrade/rollback" && r.Method == http.MethodPost:
		f.mu.Lock()
		f.rollbacks++
		f.mu.Unlock()
		writeUpgradeTestJSON(w, http.StatusAccepted, map[string]any{"rolling_back": true})
	default:
		http.NotFound(w, r)
	}
}

func writeUpgradeTestJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

// withUpgradeAPISettings isolates the settings and the info cache of the
// dispatch classification.
func withUpgradeAPISettings(t *testing.T) {
	t.Helper()
	originalCrypto := settings.CryptoSettings.Secret
	originalInstanceID := settings.NodeSettings.InstanceID
	originalLegacy := settings.NodeSettings.AgentUpgradeAllowLegacy
	originalDir := settings.NodeSettings.AgentReleaseDir
	originalInterval := agentupgrade.HealthCheckInterval
	originalTimeout := agentupgrade.HealthCheckTimeout

	settings.CryptoSettings.Secret = "agentnode-upgrade-root"
	settings.NodeSettings.InstanceID = "44444444-4444-4444-8444-444444444444"
	settings.NodeSettings.AgentUpgradeAllowLegacy = false
	agentupgrade.HealthCheckInterval = 5 * time.Millisecond
	agentupgrade.HealthCheckTimeout = 2 * time.Second
	agentnode.ResetInfoCache()

	t.Cleanup(func() {
		settings.CryptoSettings.Secret = originalCrypto
		settings.NodeSettings.InstanceID = originalInstanceID
		settings.NodeSettings.AgentUpgradeAllowLegacy = originalLegacy
		settings.NodeSettings.AgentReleaseDir = originalDir
		agentupgrade.HealthCheckInterval = originalInterval
		agentupgrade.HealthCheckTimeout = originalTimeout
		agentnode.ResetInfoCache()
		model.Use(nil)
	})
}

func newUpgradeAPIDB(t *testing.T) *gorm.DB {
	t.Helper()
	gin.SetMode(gin.TestMode)
	database, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "upgrade-api.db")), &gorm.Config{
		Logger: gormlogger.Default.LogMode(gormlogger.Silent),
	})
	require.NoError(t, err)
	require.NoError(t, database.AutoMigrate(&model.Node{}, &model.NodeCredential{}))
	model.Use(database)
	query.SetDefault(database)
	return database
}

func newPairedAPINode(t *testing.T, database *gorm.DB, targetURL string) *model.Node {
	t.Helper()
	node := &model.Node{
		Name:             "router",
		URL:              targetURL,
		Enabled:          true,
		AuthMethod:       model.NodeAuthMethodPaired,
		CredentialStatus: model.NodeCredentialStatusActive,
	}
	require.NoError(t, database.Create(node).Error)
	publicKey, privateKey, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	credentialID := fmt.Sprintf("api-credential-%d", node.ID)
	encrypted, err := nodeauth.EncryptPrivateCredential(
		nodeauth.SigningCredentialPurpose(credentialID), privateKey)
	require.NoError(t, err)
	require.NoError(t, database.Create(&model.NodeCredential{
		NodeID:              node.ID,
		CredentialID:        credentialID,
		TargetInstanceID:    "api-target-instance",
		PublicKey:           publicKey,
		EncryptedPrivateKey: encrypted,
		Status:              model.NodeCredentialStatusActive,
	}).Error)
	require.NoError(t, database.First(node, node.ID).Error)
	return node
}

func newLegacyAPINode(t *testing.T, database *gorm.DB, targetURL string) *model.Node {
	t.Helper()
	node := &model.Node{
		Name:             "legacy-router",
		URL:              targetURL,
		Enabled:          true,
		AuthMethod:       model.NodeAuthMethodLegacy,
		CredentialStatus: model.NodeCredentialStatusActive,
	}
	require.NoError(t, database.Create(node).Error)
	encrypted, err := nodeauth.EncryptPrivateCredential(
		nodeauth.LegacyCredentialPurpose(node.ID), []byte("api-upgrade-legacy-secret"))
	require.NoError(t, err)
	require.NoError(t, database.Model(node).Update("encrypted_legacy_secret", encrypted).Error)
	require.NoError(t, database.First(node, node.ID).Error)
	return node
}

// writeAPIRelease writes one linux/arm64 release and its notes into dir and
// returns the binary digest.
func writeAPIRelease(t *testing.T, dir, version string) string {
	t.Helper()
	binary := make([]byte, agentupgrade.MinReleaseSize)
	for index := range binary {
		binary[index] = byte(index % 251)
	}
	require.NoError(t, os.WriteFile(filepath.Join(dir, "nginx-ui-agent-linux-arm64"), binary, 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "notes"), 0o755))
	require.NoError(t, os.WriteFile(
		filepath.Join(dir, "notes", "release.md"), []byte("## Agent release notes\n"), 0o644))
	digest := sha256.Sum256(binary)
	writeAPIManifest(t, dir, version, hex.EncodeToString(digest[:]), int64(len(binary)))
	return hex.EncodeToString(digest[:])
}

func writeAPIManifest(t *testing.T, dir, version, digest string, size int64) {
	t.Helper()
	manifest := map[string]any{
		"schema":       agentupgrade.ManifestSchema,
		"generated_at": "2026-12-05T12:00:00Z",
		"releases": []map[string]any{{
			"version":    version,
			"channel":    agentupgrade.ChannelStable,
			"os":         "linux",
			"arch":       "arm64",
			"variant":    "",
			"file":       "nginx-ui-agent-linux-arm64",
			"size":       size,
			"sha256":     digest,
			"built_at":   "2026-12-05T11:58:00Z",
			"commit":     "acc78497",
			"notes_file": "notes/release.md",
		}},
	}
	data, err := json.MarshalIndent(manifest, "", "  ")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(
		filepath.Join(dir, agentupgrade.ManifestFileName), data, 0o644))
}

// setupUpgradeAPI wires a database, a paired node, a fake agent and a release
// directory. The fake agent is seeded as the node classification, so the
// dispatch guard does not have to call /api/agent/info itself.
func setupUpgradeAPI(t *testing.T) (*model.Node, *apiUpgradeFakeAgent, string) {
	t.Helper()
	withUpgradeAPISettings(t)
	database := newUpgradeAPIDB(t)
	agent := newAPIUpgradeFakeAgent()
	server := httptest.NewServer(agent)
	t.Cleanup(server.Close)
	node := newPairedAPINode(t, database, server.URL)
	agentnode.RememberInfo(node, &agentnode.Info{
		AgentMode:     true,
		AgentProtocol: 2,
		Capabilities: []string{
			"analytic", "nginx", "config", "self_check", "sites", "files",
			"probe", "cert_sync", "logs", "upgrade",
		},
	})
	dir := t.TempDir()
	writeAPIRelease(t, dir, apiUpgradeToVersion)
	settings.NodeSettings.AgentReleaseDir = dir
	return node, agent, dir
}

// upgradeAPIEngine mounts the proxied upgrade routes behind a middleware that
// mimics the node proxy: the node is put in the context and the dispatch
// registry answers the request locally.
func upgradeAPIEngine(t *testing.T, node *model.Node) *gin.Engine {
	t.Helper()
	registerUpgradeRoutes()

	engine := gin.New()
	engine.Use(func(c *gin.Context) {
		c.Set(agentnode.NodeContextKey, node)
		if agentnode.Dispatch(c) {
			c.Abort()
			return
		}
		c.Next()
	})
	g := engine.Group("/api")
	system.InitPrivateRouter(g)
	w := engine.Group("/api")
	system.InitWebSocketRouter(w)
	return engine
}

func doUpgradeAPIRequest(t *testing.T, engine *gin.Engine, method, target string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(method, target, nil)
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, request)
	return recorder
}

func TestAgentReleaseResponse(t *testing.T) {
	node, _, dir := setupUpgradeAPI(t)
	engine := upgradeAPIEngine(t, node)

	recorder := doUpgradeAPIRequest(t, engine, http.MethodGet, "/api/upgrade/release?channel=stable")
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	var body map[string]any
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &body))
	assert.Equal(t, apiUpgradeToVersion, body["tag_name"])
	assert.Equal(t, apiUpgradeToVersion, body["name"])
	assert.Equal(t, "linux", body["os"])
	assert.Equal(t, "arm64", body["arch"])
	assert.Equal(t, "/usr/bin/nginx-ui-agent", body["ex_path"])
	assert.Equal(t, "", body["html_url"], "a local release has no public page")
	assert.Equal(t, "stable", body["type"])
	assert.Equal(t, false, body["prerelease"])
	assert.Equal(t, "## Agent release notes\n", body["body"])
	assert.Equal(t, true, body["upgrade_allowed"], "a paired node may be upgraded")
	curVersion, ok := body["cur_version"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, apiUpgradeFromVersion, curVersion["version"])
	assert.Equal(t, "abc12345", curVersion["short_hash"])
	assert.FileExists(t, filepath.Join(dir, "nginx-ui-agent-linux-arm64"))
}

func TestAgentReleaseUpgradeAllowedForLegacyNode(t *testing.T) {
	withUpgradeAPISettings(t)
	database := newUpgradeAPIDB(t)
	agent := newAPIUpgradeFakeAgent()
	server := httptest.NewServer(agent)
	t.Cleanup(server.Close)
	node := newLegacyAPINode(t, database, server.URL)
	agentnode.RememberInfo(node, &agentnode.Info{
		AgentMode:     true,
		AgentProtocol: 2,
		Capabilities:  []string{"upgrade"},
	})
	dir := t.TempDir()
	writeAPIRelease(t, dir, apiUpgradeToVersion)
	settings.NodeSettings.AgentReleaseDir = dir
	engine := upgradeAPIEngine(t, node)

	recorder := doUpgradeAPIRequest(t, engine, http.MethodGet, "/api/upgrade/release")
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	var body map[string]any
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &body))
	assert.Equal(t, false, body["upgrade_allowed"], "a legacy node is refused by default")

	settings.NodeSettings.AgentUpgradeAllowLegacy = true
	recorder = doUpgradeAPIRequest(t, engine, http.MethodGet, "/api/upgrade/release")
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &body))
	assert.Equal(t, true, body["upgrade_allowed"], "the legacy switch is exposed to the page")
}

func TestAgentReleaseMissingManifestIsAnError(t *testing.T) {
	node, _, _ := setupUpgradeAPI(t)
	settings.NodeSettings.AgentReleaseDir = t.TempDir()
	engine := upgradeAPIEngine(t, node)

	recorder := doUpgradeAPIRequest(t, engine, http.MethodGet, "/api/upgrade/release")
	assert.NotEqual(t, http.StatusOK, recorder.Code)

	var body map[string]any
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &body))
	assert.Contains(t, body["message"], "manifest is missing")
}

func TestAgentUpgradeChannelReusesTheControllerSetting(t *testing.T) {
	original := settings.NodeSettings.UpgradeChannel
	t.Cleanup(func() { settings.NodeSettings.UpgradeChannel = original })
	settings.NodeSettings.UpgradeChannel = "prerelease"

	node, _, _ := setupUpgradeAPI(t)
	engine := upgradeAPIEngine(t, node)

	recorder := doUpgradeAPIRequest(t, engine, http.MethodGet, "/api/upgrade/channel")
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	var body map[string]any
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &body))
	assert.Equal(t, "prerelease", body["channel"])
}

type upgradeFrame struct {
	Status   string  `json:"status"`
	Progress float64 `json:"progress"`
	Message  string  `json:"message"`
}

func dialUpgradePerform(t *testing.T, engine *gin.Engine) (*httptest.Server, *websocket.Conn) {
	t.Helper()
	server := httptest.NewServer(engine)
	t.Cleanup(server.Close)
	target := "ws" + strings.TrimPrefix(server.URL, "http") + "/api/upgrade/perform"
	header := http.Header{"Origin": []string{server.URL}}
	conn, _, err := websocket.DefaultDialer.Dial(target, header)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	return server, conn
}

func readUpgradeFrames(t *testing.T, conn *websocket.Conn) []upgradeFrame {
	t.Helper()
	require.NoError(t, conn.SetReadDeadline(time.Now().Add(10*time.Second)))
	var frames []upgradeFrame
	for {
		var frame upgradeFrame
		if err := conn.ReadJSON(&frame); err != nil {
			return frames
		}
		frames = append(frames, frame)
	}
}

func TestAgentPerformWebSocketMessageSequence(t *testing.T) {
	node, agent, _ := setupUpgradeAPI(t)
	engine := upgradeAPIEngine(t, node)
	_, conn := dialUpgradePerform(t, engine)

	require.NoError(t, conn.WriteJSON(map[string]any{
		"dry_run":                 false,
		"channel":                 "stable",
		"test_commit_and_restart": true,
	}))
	frames := readUpgradeFrames(t, conn)
	require.NotEmpty(t, frames)

	var infos []string
	var progresses []upgradeFrame
	for _, frame := range frames {
		switch frame.Status {
		case "info":
			infos = append(infos, frame.Message)
		case "progress":
			progresses = append(progresses, frame)
		case "error":
			t.Fatalf("unexpected error frame: %s", frame.Message)
		default:
			t.Fatalf("unexpected frame status %q", frame.Status)
		}
	}
	assert.Equal(t, []string{
		"Initialing core upgrader",
		"Uploading agent binary",
		"Performing core upgrade",
		"Upgrade completed",
	}, infos)
	assert.NotEmpty(t, progresses)
	assert.Equal(t, "Uploading agent binary", progresses[0].Message)

	// The literal frames must be the ones the frontend keys on.
	require.GreaterOrEqual(t, len(frames), 2)
	assert.Equal(t, "Upgrade completed", frames[len(frames)-1].Message)
	assert.Equal(t, 1, agent.uploads)
	assert.Equal(t, 1, agent.confirmCalls)
	assert.Contains(t, agent.uploadQuery, "version="+url.QueryEscape(apiUpgradeToVersion))
	assert.Contains(t, agent.confirmQuery, "observed_version="+url.QueryEscape(apiUpgradeToVersion))
}

func TestAgentPerformDryRunWebSocket(t *testing.T) {
	node, agent, _ := setupUpgradeAPI(t)
	engine := upgradeAPIEngine(t, node)
	_, conn := dialUpgradePerform(t, engine)

	require.NoError(t, conn.WriteJSON(map[string]any{"dry_run": true, "channel": "stable"}))
	frames := readUpgradeFrames(t, conn)

	var infos []string
	for _, frame := range frames {
		require.NotEqual(t, "error", frame.Status, frame.Message)
		if frame.Status == "info" {
			infos = append(infos, frame.Message)
		}
	}
	assert.Equal(t, []string{"Initialing core upgrader", "Dry run completed"}, infos)
	assert.Zero(t, agent.uploads)
	assert.Zero(t, agent.confirmCalls)
}

func TestAgentPerformFailureSendsOneErrorFrame(t *testing.T) {
	node, agent, _ := setupUpgradeAPI(t)
	agent.keepOldVersion = true
	agentupgrade.HealthCheckTimeout = 100 * time.Millisecond
	agentupgrade.HealthCheckInterval = 10 * time.Millisecond
	engine := upgradeAPIEngine(t, node)
	_, conn := dialUpgradePerform(t, engine)

	require.NoError(t, conn.WriteJSON(map[string]any{"dry_run": false, "channel": "stable"}))
	frames := readUpgradeFrames(t, conn)
	require.NotEmpty(t, frames)

	var errorFrames []upgradeFrame
	for _, frame := range frames {
		if frame.Status == "error" {
			errorFrames = append(errorFrames, frame)
		}
	}
	require.Len(t, errorFrames, 1)
	assert.Contains(t, errorFrames[0].Message, "rolled back to the previous version")
	assert.Contains(t, errorFrames[0].Message, "check it manually")
	assert.Equal(t, "error", frames[len(frames)-1].Status, "the error frame is the last one")
	assert.Zero(t, agent.confirmCalls)
}

// TestAgentPerformUnconfirmedUpgradeIsRefused reproduces the manual case: the
// agent reports an unconfirmed boot_ok upgrade to a version it does not run,
// so the next attempt is refused instead of pushing a second upgrade.
func TestAgentPerformUnconfirmedUpgradeIsRefused(t *testing.T) {
	node, agent, _ := setupUpgradeAPI(t)
	agent.state = map[string]any{
		"upgrade_id":   "0f2f0f2f-1111-4111-8111-111111111111",
		"phase":        "boot_ok",
		"from_version": apiUpgradeFromVersion,
		"to_version":   apiUpgradeToVersion,
	}
	engine := upgradeAPIEngine(t, node)
	_, conn := dialUpgradePerform(t, engine)

	require.NoError(t, conn.WriteJSON(map[string]any{"dry_run": false, "channel": "stable"}))
	frames := readUpgradeFrames(t, conn)
	require.NotEmpty(t, frames)

	var errorFrame *upgradeFrame
	for index := range frames {
		if frames[index].Status == "error" {
			errorFrame = &frames[index]
		}
	}
	require.NotNil(t, errorFrame)
	assert.Contains(t, errorFrame.Message, "unconfirmed upgrade")
	assert.Contains(t, errorFrame.Message, "check the node manually")
	assert.Zero(t, agent.uploads)
	assert.Zero(t, agent.confirmCalls)
}

// TestAgentPerformConfirmsPreviousUpgrade covers the recovery path end to end:
// the agent booted the target of a previous upgrade (boot_ok) but never got a
// confirmation, so the next upgrade confirms it before pushing the new binary.
func TestAgentPerformConfirmsPreviousUpgrade(t *testing.T) {
	node, agent, _ := setupUpgradeAPI(t)
	agent.state = map[string]any{
		"upgrade_id":   "0f2f0f2f-1111-4111-8111-111111111111",
		"phase":        "boot_ok",
		"from_version": "v3.0.4+agent.202610010900",
		"to_version":   apiUpgradeFromVersion,
	}
	engine := upgradeAPIEngine(t, node)
	_, conn := dialUpgradePerform(t, engine)

	require.NoError(t, conn.WriteJSON(map[string]any{"dry_run": false, "channel": "stable"}))
	frames := readUpgradeFrames(t, conn)

	var infos []string
	for _, frame := range frames {
		require.NotEqual(t, "error", frame.Status, frame.Message)
		if frame.Status == "info" {
			infos = append(infos, frame.Message)
		}
	}
	assert.Equal(t, []string{
		"Initialing core upgrader",
		"Confirmed the previous unfinished upgrade to " + apiUpgradeFromVersion,
		"Uploading agent binary",
		"Performing core upgrade",
		"Upgrade completed",
	}, infos)
	assert.Equal(t, 2, agent.confirmCalls, "the previous upgrade and the new one are confirmed")
	assert.Equal(t, 1, agent.uploads)
}
