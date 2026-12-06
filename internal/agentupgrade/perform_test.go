package agentupgrade

import (
	"context"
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
	"sync"
	"testing"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/nodeauth"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/query"
	"github.com/0xJacky/Nginx-UI/settings"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

const (
	testFromVersion = "v3.0.5+agent.202611010900"
	testToVersion   = "v3.0.6+agent.202612051200"
)

// fakeUpgradeAgent serves the §4.3 endpoints of a standalone agent. It does
// not verify the controller signature (that is nodeauth's own concern); it
// records what the controller sent and can fail every step on purpose.
type fakeUpgradeAgent struct {
	mu sync.Mutex

	requests int

	fromVersion string
	toVersion   string
	osName      string
	arch        string
	exPath      string

	preflightStatus   int
	preflightBody     string
	preflightBusy     bool
	preflightState    map[string]any
	diskFreeBytes     int64
	preflightNginxPID int

	agentMode    bool
	protocol     int
	capabilities []string

	healthStatus   int
	healthVersion  string
	keepOldVersion bool

	uploads       int
	uploadQueries []url.Values
	uploadBodies  [][]byte
	events        []string
	uploadStatus  int
	uploadBody    string
	uploadDelay   time.Duration
	uploadStarted chan struct{}

	confirmCalls    int
	confirmQuery    url.Values
	confirmQueries  []url.Values
	confirmStatus   int
	confirmBody     string
	confirmNginxPID int

	rollbackCalls int
	rollbackQuery url.Values
}

func newFakeUpgradeAgent() *fakeUpgradeAgent {
	return &fakeUpgradeAgent{
		fromVersion:       testFromVersion,
		toVersion:         testToVersion,
		osName:            "linux",
		arch:              "arm64",
		exPath:            "/usr/bin/nginx-ui-agent",
		diskFreeBytes:     64 << 20,
		preflightNginxPID: 1200,
		agentMode:         true,
		protocol:          2,
		capabilities: []string{
			"analytic", "nginx", "config", "self_check", "sites", "files",
			"probe", "cert_sync", "logs", "upgrade",
		},
		healthVersion:   testFromVersion,
		confirmNginxPID: 1200,
	}
}

func (f *fakeUpgradeAgent) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.requests++
	f.mu.Unlock()

	switch {
	case r.URL.Path == "/api/node" && r.Method == http.MethodGet:
		f.serveNodeFacts(w)
	case r.URL.Path == "/api/agent/info" && r.Method == http.MethodGet:
		f.serveInfo(w)
	case r.URL.Path == "/api/agent/upgrade" && r.Method == http.MethodGet:
		f.servePreflight(w)
	case r.URL.Path == "/api/agent/upgrade" && r.Method == http.MethodPut:
		f.serveUpload(w, r)
	case r.URL.Path == "/healthz" && r.Method == http.MethodGet:
		f.serveHealth(w)
	case r.URL.Path == "/api/agent/upgrade/confirm" && r.Method == http.MethodPost:
		f.serveConfirm(w, r)
	case r.URL.Path == "/api/agent/upgrade/rollback" && r.Method == http.MethodPost:
		f.mu.Lock()
		f.rollbackCalls++
		f.rollbackQuery = r.URL.Query()
		f.mu.Unlock()
		writeAgentJSON(w, http.StatusAccepted, map[string]any{"rolling_back": true})
	default:
		http.NotFound(w, r)
	}
}

func (f *fakeUpgradeAgent) serveNodeFacts(w http.ResponseWriter) {
	f.mu.Lock()
	payload := map[string]any{
		"node_runtime_info": map[string]any{
			"os":      f.osName,
			"arch":    f.arch,
			"ex_path": f.exPath,
			"cur_version": map[string]any{
				"version":     f.fromVersion,
				"build_id":    0,
				"total_build": 0,
				"short_hash":  "abc12345",
			},
			"in_docker": false,
		},
		"version":        f.fromVersion,
		"agent_mode":     true,
		"agent_protocol": f.protocol,
	}
	f.mu.Unlock()
	writeAgentJSON(w, http.StatusOK, payload)
}

func (f *fakeUpgradeAgent) serveInfo(w http.ResponseWriter) {
	f.mu.Lock()
	payload := map[string]any{
		"agent_mode":     f.agentMode,
		"agent_protocol": f.protocol,
		"capabilities":   f.capabilities,
		"conf_dir":       "/etc/nginx",
	}
	f.mu.Unlock()
	writeAgentJSON(w, http.StatusOK, payload)
}

func (f *fakeUpgradeAgent) servePreflight(w http.ResponseWriter) {
	f.mu.Lock()
	status, body := f.preflightStatus, f.preflightBody
	payload := map[string]any{
		"version":               f.fromVersion,
		"ex_path":               f.exPath,
		"os":                    f.osName,
		"arch":                  f.arch,
		"previous_version":      "v3.0.0+agent.202601010900",
		"previous_path":         f.exPath + ".previous",
		"rollback_available":    true,
		"watchdog_supported":    true,
		"service_restart_cmd":   "/etc/init.d/nginx-ui restart",
		"restart_cmd_available": true,
		"paired_only":           true,
		"legacy_allowed":        false,
		"busy":                  f.preflightBusy,
		"disk_free_bytes":       f.diskFreeBytes,
		"nginx":                 map[string]any{"running": true, "pid": f.preflightNginxPID},
		"state":                 f.preflightState,
	}
	f.mu.Unlock()
	if status != 0 {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
		return
	}
	writeAgentJSON(w, http.StatusOK, payload)
}

func (f *fakeUpgradeAgent) serveHealth(w http.ResponseWriter) {
	f.mu.Lock()
	status, version := f.healthStatus, f.healthVersion
	f.mu.Unlock()
	if status != 0 {
		w.WriteHeader(status)
		return
	}
	writeAgentJSON(w, http.StatusOK, map[string]any{
		"status":      "ok",
		"version":     version,
		"instance_id": "boot-instance",
	})
}

func (f *fakeUpgradeAgent) serveUpload(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.uploads++
	f.uploadQueries = append(f.uploadQueries, r.URL.Query())
	f.events = append(f.events, "upload")
	status, body, delay, started := f.uploadStatus, f.uploadBody, f.uploadDelay, f.uploadStarted
	f.mu.Unlock()

	if started != nil {
		select {
		case started <- struct{}{}:
		default:
		}
	}

	binary, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if delay > 0 {
		time.Sleep(delay)
	}

	f.mu.Lock()
	f.uploadBodies = append(f.uploadBodies, binary)
	if status == 0 && !f.keepOldVersion {
		// The accepted binary restarts the agent, which then reports the new
		// version on /healthz.
		f.healthVersion = f.toVersion
	}
	upgradeID := r.URL.Query().Get("upgrade_id")
	f.mu.Unlock()

	if status != 0 {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
		return
	}
	writeAgentJSON(w, http.StatusAccepted, map[string]any{
		"message":         "ok",
		"upgrade_id":      upgradeID,
		"from_version":    f.fromVersion,
		"to_version":      f.toVersion,
		"staged_sha256":   r.URL.Query().Get("sha256"),
		"previous_path":   f.exPath + ".previous",
		"restart_pending": true,
	})
}

func (f *fakeUpgradeAgent) serveConfirm(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.confirmCalls++
	f.confirmQuery = r.URL.Query()
	f.confirmQueries = append(f.confirmQueries, r.URL.Query())
	f.events = append(f.events, "confirm")
	status, body, pid := f.confirmStatus, f.confirmBody, f.confirmNginxPID
	target := f.toVersion
	previousTarget := ""
	if f.preflightState != nil {
		if to, ok := f.preflightState["to_version"].(string); ok {
			previousTarget = to
		}
	}
	f.mu.Unlock()

	if status != 0 {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
		return
	}
	observed := r.URL.Query().Get("observed_version")
	if observed != target && (previousTarget == "" || observed != previousTarget) {
		writeAgentJSON(w, http.StatusConflict, map[string]any{
			"message":  "version mismatch",
			"rollback": "scheduled",
		})
		return
	}
	writeAgentJSON(w, http.StatusOK, map[string]any{
		"message": "ok",
		"state":   "confirmed",
		"nginx":   map[string]any{"running": true, "pid": pid},
	})
}

func writeAgentJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

// withUpgradeSettings isolates the global settings and the health polling
// knobs the tests shorten.
func withUpgradeSettings(t *testing.T) {
	t.Helper()
	originalCrypto := settings.CryptoSettings.Secret
	originalInstanceID := settings.NodeSettings.InstanceID
	originalLegacy := settings.NodeSettings.AgentUpgradeAllowLegacy
	originalInterval := HealthCheckInterval
	originalTimeout := HealthCheckTimeout

	settings.CryptoSettings.Secret = "agentupgrade-test-root"
	settings.NodeSettings.InstanceID = "33333333-3333-4333-8333-333333333333"
	settings.NodeSettings.AgentUpgradeAllowLegacy = false
	HealthCheckInterval = 5 * time.Millisecond
	HealthCheckTimeout = 2 * time.Second

	t.Cleanup(func() {
		settings.CryptoSettings.Secret = originalCrypto
		settings.NodeSettings.InstanceID = originalInstanceID
		settings.NodeSettings.AgentUpgradeAllowLegacy = originalLegacy
		HealthCheckInterval = originalInterval
		HealthCheckTimeout = originalTimeout
		model.Use(nil)
	})
}

func newUpgradeTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	database, err := gorm.Open(sqlite.Open(t.TempDir()+"/upgrade.db"), &gorm.Config{
		Logger: gormlogger.Default.LogMode(gormlogger.Silent),
	})
	require.NoError(t, err)
	require.NoError(t, database.AutoMigrate(&model.Node{}, &model.NodeCredential{}))
	model.Use(database)
	query.SetDefault(database)
	return database
}

func newPairedUpgradeNode(t *testing.T, database *gorm.DB, name, targetURL string) *model.Node {
	t.Helper()
	node := &model.Node{
		Name:             name,
		URL:              targetURL,
		Enabled:          true,
		AuthMethod:       model.NodeAuthMethodPaired,
		CredentialStatus: model.NodeCredentialStatusActive,
	}
	require.NoError(t, database.Create(node).Error)

	publicKey, privateKey, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	credentialID := fmt.Sprintf("test-credential-%d", node.ID)
	encrypted, err := nodeauth.EncryptPrivateCredential(
		nodeauth.SigningCredentialPurpose(credentialID), privateKey)
	require.NoError(t, err)
	require.NoError(t, database.Create(&model.NodeCredential{
		NodeID:              node.ID,
		CredentialID:        credentialID,
		TargetInstanceID:    "test-target-instance",
		PublicKey:           publicKey,
		EncryptedPrivateKey: encrypted,
		Status:              model.NodeCredentialStatusActive,
	}).Error)
	require.NoError(t, database.First(node, node.ID).Error)
	return node
}

func newLegacyUpgradeNode(t *testing.T, database *gorm.DB, name, targetURL string) *model.Node {
	t.Helper()
	node := &model.Node{
		Name:             name,
		URL:              targetURL,
		Enabled:          true,
		AuthMethod:       model.NodeAuthMethodLegacy,
		CredentialStatus: model.NodeCredentialStatusActive,
	}
	require.NoError(t, database.Create(node).Error)
	encrypted, err := nodeauth.EncryptPrivateCredential(
		nodeauth.LegacyCredentialPurpose(node.ID), []byte("upgrade-test-legacy-secret"))
	require.NoError(t, err)
	require.NoError(t, database.Model(node).Update("encrypted_legacy_secret", encrypted).Error)
	require.NoError(t, database.First(node, node.ID).Error)
	return node
}

// writeTestRelease writes a valid release for linux/arm64 into dir.
func writeTestRelease(t *testing.T, dir, version string) []byte {
	t.Helper()
	binary := make([]byte, MinReleaseSize)
	for index := range binary {
		binary[index] = byte(index % 251)
	}
	require.NoError(t, os.WriteFile(filepath.Join(dir, "nginx-ui-agent-linux-arm64"), binary, 0o755))
	digest := sha256.Sum256(binary)
	writeManifestFile(t, dir, manifestMap(map[string]any{
		"version":    version,
		"channel":    ChannelStable,
		"os":         "linux",
		"arch":       "arm64",
		"variant":    "",
		"file":       "nginx-ui-agent-linux-arm64",
		"size":       len(binary),
		"sha256":     hex.EncodeToString(digest[:]),
		"built_at":   "2026-12-05T11:58:00Z",
		"commit":     "acc78497",
		"notes_file": "notes/release.md",
	}))
	return binary
}

// setupUpgradePerform wires a controller test database and a fake agent.
func setupUpgradePerform(t *testing.T, agent *fakeUpgradeAgent) (*model.Node, string) {
	t.Helper()
	withUpgradeSettings(t)
	database := newUpgradeTestDB(t)
	server := httptest.NewServer(agent)
	t.Cleanup(server.Close)
	node := newPairedUpgradeNode(t, database, "router", server.URL)
	dir := t.TempDir()
	writeTestRelease(t, dir, testToVersion)
	return node, dir
}

func collectPerform(t *testing.T, node *model.Node, dir string, options Options) (*Result, error, []string) {
	t.Helper()
	var infos []string
	options.OnInfo = func(message string) { infos = append(infos, message) }
	result, err := Perform(context.Background(), node, NewCatalog(dir), options)
	return result, err, infos
}

func TestUpgradeAllowed(t *testing.T) {
	original := settings.NodeSettings.AgentUpgradeAllowLegacy
	t.Cleanup(func() { settings.NodeSettings.AgentUpgradeAllowLegacy = original })

	paired := &model.Node{AuthMethod: model.NodeAuthMethodPaired, CredentialStatus: model.NodeCredentialStatusActive}
	unpaired := &model.Node{AuthMethod: model.NodeAuthMethodPaired, CredentialStatus: model.NodeCredentialStatusUnpaired}
	legacy := &model.Node{AuthMethod: model.NodeAuthMethodLegacy, EncryptedLegacySecret: []byte{0x01}}
	legacyNoSecret := &model.Node{AuthMethod: model.NodeAuthMethodLegacy}

	settings.NodeSettings.AgentUpgradeAllowLegacy = false
	assert.True(t, UpgradeAllowed(paired), "a paired node with an active credential may be upgraded")
	assert.False(t, UpgradeAllowed(unpaired), "an unpaired node must not be upgraded")
	assert.False(t, UpgradeAllowed(legacy), "a legacy node must not be upgraded by default")
	assert.False(t, UpgradeAllowed(legacyNoSecret))
	assert.False(t, UpgradeAllowed(nil))

	settings.NodeSettings.AgentUpgradeAllowLegacy = true
	assert.True(t, UpgradeAllowed(legacy), "the legacy switch exists for local development")
	assert.True(t, UpgradeAllowed(paired))
	assert.False(t, UpgradeAllowed(unpaired), "the switch must not unlock an unpaired credential")
}

func TestUnfinishedUpgradePhases(t *testing.T) {
	assert.False(t, unfinishedUpgrade(nil))
	for _, phase := range []string{"staged", "replaced", "boot_ok"} {
		assert.True(t, unfinishedUpgrade(&UpgradeState{Phase: phase}), phase)
	}
	for _, phase := range []string{"", "confirmed", "rolled_back"} {
		assert.False(t, unfinishedUpgrade(&UpgradeState{Phase: phase}), phase)
	}
}

func TestPerformSuccess(t *testing.T) {
	agent := newFakeUpgradeAgent()
	node, dir := setupUpgradePerform(t, agent)

	var progresses []float64
	var warnings []string
	result, err, infos := collectPerform(t, node, dir, Options{
		Channel:    ChannelStable,
		OnProgress: func(percent float64) { progresses = append(progresses, percent) },
		OnWarning:  func(message string) { warnings = append(warnings, message) },
	})
	require.NoError(t, err)
	require.NotNil(t, result)

	assert.Equal(t, []string{
		"Initialing core upgrader",
		"Uploading agent binary",
		"Performing core upgrade",
		"Upgrade completed",
	}, infos)
	assert.Equal(t, testFromVersion, result.FromVersion)
	assert.Equal(t, testToVersion, result.ToVersion)
	assert.Equal(t, 1200, result.NginxPIDBefore)
	assert.Equal(t, 1200, result.NginxPIDAfter)
	assert.False(t, result.NginxRestarted)
	assert.Empty(t, warnings)
	assert.Empty(t, result.Warnings)
	assert.NotEmpty(t, result.UpgradeID)

	// The upload carried the signed query values and the exact binary.
	require.Len(t, agent.uploadQueries, 1)
	query := agent.uploadQueries[0]
	assert.Equal(t, testToVersion, query.Get("version"))
	assert.Equal(t, result.SHA256, query.Get("sha256"))
	assert.Equal(t, result.UpgradeID, query.Get("upgrade_id"))
	require.Len(t, agent.uploadBodies, 1)
	assert.Len(t, agent.uploadBodies[0], int(MinReleaseSize))

	require.NotEmpty(t, progresses)
	assert.InDelta(t, 100, progresses[len(progresses)-1], 0.001)

	assert.Equal(t, 1, agent.confirmCalls)
	assert.Equal(t, result.UpgradeID, agent.confirmQuery.Get("upgrade_id"))
	assert.Equal(t, testToVersion, agent.confirmQuery.Get("observed_version"))
	assert.Zero(t, agent.rollbackCalls)
}

func TestPerformSHA256Recorded(t *testing.T) {
	agent := newFakeUpgradeAgent()
	node, dir := setupUpgradePerform(t, agent)
	binary, err := os.ReadFile(filepath.Join(dir, "nginx-ui-agent-linux-arm64"))
	require.NoError(t, err)
	result, err, _ := collectPerform(t, node, dir, Options{})
	require.NoError(t, err)
	digest := sha256.Sum256(binary)
	assert.Equal(t, hex.EncodeToString(digest[:]), result.SHA256)
}

func TestPerformDryRunDoesNotUpload(t *testing.T) {
	agent := newFakeUpgradeAgent()
	node, dir := setupUpgradePerform(t, agent)

	var progresses []float64
	result, err, infos := collectPerform(t, node, dir, Options{
		DryRun:     true,
		OnProgress: func(percent float64) { progresses = append(progresses, percent) },
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.True(t, result.DryRun)
	assert.Equal(t, []string{"Initialing core upgrader", "Dry run completed"}, infos)
	assert.Zero(t, agent.uploads)
	assert.Zero(t, agent.confirmCalls)
	assert.Empty(t, progresses)
	assert.Equal(t, testFromVersion, result.FromVersion)
	assert.Equal(t, testToVersion, result.ToVersion)
}

func TestPerformHealthTimeoutRolledBack(t *testing.T) {
	agent := newFakeUpgradeAgent()
	agent.keepOldVersion = true
	node, dir := setupUpgradePerform(t, agent)
	HealthCheckTimeout = 120 * time.Millisecond
	HealthCheckInterval = 10 * time.Millisecond

	_, err, infos := collectPerform(t, node, dir, Options{})
	require.Error(t, err)
	message := UserMessage(err)
	assert.Contains(t, message, "rolled back to the previous version")
	assert.Contains(t, message, "check it manually")
	assert.Equal(t, []string{
		"Initialing core upgrader",
		"Uploading agent binary",
		"Performing core upgrade",
	}, infos)
	assert.Zero(t, agent.confirmCalls)
}

func TestPerformHealthTimeoutOffline(t *testing.T) {
	agent := newFakeUpgradeAgent()
	agent.healthStatus = http.StatusServiceUnavailable
	node, dir := setupUpgradePerform(t, agent)
	HealthCheckTimeout = 120 * time.Millisecond
	HealthCheckInterval = 10 * time.Millisecond

	_, err, _ := collectPerform(t, node, dir, Options{})
	require.Error(t, err)
	message := UserMessage(err)
	assert.Contains(t, message, "may be offline")
	assert.Contains(t, message, "check it manually")
}

func TestPerformConfirmVersionMismatch(t *testing.T) {
	agent := newFakeUpgradeAgent()
	agent.confirmStatus = http.StatusConflict
	agent.confirmBody = `{"message":"version mismatch","rollback":"scheduled"}`
	node, dir := setupUpgradePerform(t, agent)

	_, err, _ := collectPerform(t, node, dir, Options{})
	require.Error(t, err)
	assert.Contains(t, UserMessage(err), "rollback was scheduled")
	assert.Equal(t, 1, agent.confirmCalls)
}

func TestPerformNginxPIDChangedWarns(t *testing.T) {
	agent := newFakeUpgradeAgent()
	agent.confirmNginxPID = 4321
	node, dir := setupUpgradePerform(t, agent)

	var warnings []string
	result, err, _ := collectPerform(t, node, dir, Options{
		OnWarning: func(message string) { warnings = append(warnings, message) },
	})
	require.NoError(t, err)
	assert.True(t, result.NginxRestarted)
	require.Len(t, warnings, 1)
	assert.Contains(t, warnings[0], "changed from 1200 to 4321")
	require.Len(t, result.Warnings, 1)
	assert.Equal(t, 4321, result.NginxPIDAfter)
	assert.Equal(t, 1200, result.NginxPIDBefore)
}

func TestPerformUploadFailureIsRelayed(t *testing.T) {
	agent := newFakeUpgradeAgent()
	agent.uploadStatus = http.StatusInsufficientStorage
	agent.uploadBody = `{"message":"not enough disk space on the node"}`
	node, dir := setupUpgradePerform(t, agent)

	_, err, infos := collectPerform(t, node, dir, Options{})
	require.Error(t, err)
	var remote *RemoteError
	require.ErrorAs(t, err, &remote)
	assert.Equal(t, http.StatusInsufficientStorage, remote.Status)
	assert.Equal(t, "not enough disk space on the node", remote.Message)
	assert.Equal(t, []string{"Initialing core upgrader", "Uploading agent binary"}, infos)
	assert.Zero(t, agent.confirmCalls)
}

func TestPerformPreflightFailures(t *testing.T) {
	t.Run("busy node", func(t *testing.T) {
		agent := newFakeUpgradeAgent()
		agent.preflightBusy = true
		node, dir := setupUpgradePerform(t, agent)

		_, err, _ := collectPerform(t, node, dir, Options{})
		require.Error(t, err)
		assert.Contains(t, UserMessage(err), "busy with an nginx control operation")
		assert.Zero(t, agent.uploads)
	})

	t.Run("staged upgrade is in progress", func(t *testing.T) {
		agent := newFakeUpgradeAgent()
		agent.preflightState = map[string]any{
			"upgrade_id": "0f2f0f2f-1111-4111-8111-111111111111",
			"phase":      "staged",
		}
		node, dir := setupUpgradePerform(t, agent)

		_, err, _ := collectPerform(t, node, dir, Options{})
		require.Error(t, err)
		assert.Contains(t, UserMessage(err), "upgrade in progress")
		assert.Contains(t, UserMessage(err), "watchdog")
		assert.Zero(t, agent.uploads)
		assert.Zero(t, agent.confirmCalls)
	})

	// replaced/boot_ok with a version different from the recorded target is a
	// manual-intervention case: confirming it would lie about the node state.
	for _, phase := range []string{"replaced", "boot_ok"} {
		t.Run("unconfirmed upgrade with a different version "+phase, func(t *testing.T) {
			agent := newFakeUpgradeAgent()
			agent.preflightState = map[string]any{
				"upgrade_id":   "0f2f0f2f-1111-4111-8111-111111111111",
				"phase":        phase,
				"from_version": "v3.0.9+agent.202611200900",
				"to_version":   "v3.0.7+agent.202612100900",
			}
			node, dir := setupUpgradePerform(t, agent)

			_, err, _ := collectPerform(t, node, dir, Options{})
			require.Error(t, err)
			assert.Contains(t, UserMessage(err), "unconfirmed upgrade")
			assert.Contains(t, UserMessage(err), "check the node manually")
			assert.Zero(t, agent.uploads)
			assert.Zero(t, agent.confirmCalls)
		})
	}

	t.Run("boot_ok with the running version is confirmed before the new upgrade", func(t *testing.T) {
		agent := newFakeUpgradeAgent()
		previousUpgradeID := "0f2f0f2f-1111-4111-8111-111111111111"
		// The replaced binary booted the version recorded as the target but
		// was never confirmed.
		agent.preflightState = map[string]any{
			"upgrade_id":   previousUpgradeID,
			"phase":        "boot_ok",
			"from_version": "v3.0.9+agent.202611200900",
			"to_version":   testFromVersion,
		}
		node, dir := setupUpgradePerform(t, agent)

		result, err, infos := collectPerform(t, node, dir, Options{})
		require.NoError(t, err)
		require.NotNil(t, result)

		require.Equal(t, 2, agent.confirmCalls, "the previous upgrade and the new one are confirmed")
		assert.Equal(t, previousUpgradeID, agent.confirmQueries[0].Get("upgrade_id"))
		assert.Equal(t, testFromVersion, agent.confirmQueries[0].Get("observed_version"))
		assert.Equal(t, result.UpgradeID, agent.confirmQueries[1].Get("upgrade_id"))
		assert.Equal(t, testToVersion, agent.confirmQueries[1].Get("observed_version"))

		// The previous confirmation happens before the new binary is uploaded.
		require.NotEmpty(t, agent.events)
		firstUpload := -1
		for index, event := range agent.events {
			if event == "upload" {
				firstUpload = index
				break
			}
		}
		require.NotEqual(t, -1, firstUpload)
		assert.Equal(t, "confirm", agent.events[0])
		assert.Less(t, 0, firstUpload)

		require.NotEmpty(t, infos)
		assert.Equal(t, "Initialing core upgrader", infos[0])
		require.GreaterOrEqual(t, len(infos), 2)
		assert.Contains(t, infos[1], "Confirmed the previous unfinished upgrade to "+testFromVersion)
		assert.Equal(t, []string{
			"Initialing core upgrader",
			"Confirmed the previous unfinished upgrade to " + testFromVersion,
			"Uploading agent binary",
			"Performing core upgrade",
			"Upgrade completed",
		}, infos)
		assert.Equal(t, 1, agent.uploads)
	})

	t.Run("a failing confirmation of the previous upgrade stops the new one", func(t *testing.T) {
		agent := newFakeUpgradeAgent()
		agent.preflightState = map[string]any{
			"upgrade_id":   "0f2f0f2f-1111-4111-8111-111111111111",
			"phase":        "boot_ok",
			"from_version": "v3.0.9+agent.202611200900",
			"to_version":   testFromVersion,
		}
		agent.confirmStatus = http.StatusConflict
		agent.confirmBody = `{"message":"version mismatch","rollback":"scheduled"}`
		node, dir := setupUpgradePerform(t, agent)

		_, err, infos := collectPerform(t, node, dir, Options{})
		require.Error(t, err)
		assert.Contains(t, UserMessage(err), "failed to confirm the previous unfinished upgrade")
		assert.Zero(t, agent.uploads)
		assert.Equal(t, 1, agent.confirmCalls, "only the previous confirmation was attempted")
		assert.Equal(t, []string{"Initialing core upgrader"}, infos)
	})

	t.Run("a dry run does not confirm the previous upgrade", func(t *testing.T) {
		agent := newFakeUpgradeAgent()
		agent.preflightState = map[string]any{
			"upgrade_id": "0f2f0f2f-1111-4111-8111-111111111111",
			"phase":      "boot_ok",
			"to_version": testFromVersion,
		}
		node, dir := setupUpgradePerform(t, agent)

		result, err, infos := collectPerform(t, node, dir, Options{DryRun: true})
		require.NoError(t, err)
		require.True(t, result.DryRun)
		assert.Zero(t, agent.confirmCalls, "a dry run must not write the agent state")
		assert.Equal(t, []string{"Initialing core upgrader", "Dry run completed"}, infos)
	})

	t.Run("a rolled back upgrade does not block", func(t *testing.T) {
		agent := newFakeUpgradeAgent()
		agent.preflightState = map[string]any{
			"upgrade_id":   "0f2f0f2f-1111-4111-8111-111111111111",
			"phase":        "rolled_back",
			"from_version": "v3.0.9+agent.202611200900",
			"to_version":   testToVersion,
		}
		node, dir := setupUpgradePerform(t, agent)

		result, err, _ := collectPerform(t, node, dir, Options{})
		require.NoError(t, err)
		require.NotNil(t, result)
		assert.Equal(t, 1, agent.uploads, "a finished rollback allows a new upgrade")
	})

	t.Run("not enough disk space", func(t *testing.T) {
		agent := newFakeUpgradeAgent()
		agent.diskFreeBytes = MinReleaseSize + 1024
		node, dir := setupUpgradePerform(t, agent)

		_, err, _ := collectPerform(t, node, dir, Options{})
		require.Error(t, err)
		assert.Contains(t, UserMessage(err), "not enough")
		assert.Zero(t, agent.uploads)
	})

	t.Run("offline agent", func(t *testing.T) {
		agent := newFakeUpgradeAgent()
		withUpgradeSettings(t)
		database := newUpgradeTestDB(t)
		server := httptest.NewServer(agent)
		node := newPairedUpgradeNode(t, database, "router", server.URL)
		server.Close()
		dir := t.TempDir()
		writeTestRelease(t, dir, testToVersion)

		_, err, infos := collectPerform(t, node, dir, Options{})
		require.Error(t, err)
		assert.Contains(t, UserMessage(err), "unreachable")
		assert.Equal(t, []string{"Initialing core upgrader"}, infos)
		assert.Zero(t, agent.uploads)
	})
}

func TestPerformCapabilityMissing(t *testing.T) {
	agent := newFakeUpgradeAgent()
	agent.capabilities = []string{"analytic", "nginx"}
	node, dir := setupUpgradePerform(t, agent)

	_, err, _ := collectPerform(t, node, dir, Options{})
	require.Error(t, err)
	assert.Contains(t, UserMessage(err), "does not serve the agent upgrade endpoints")
	assert.Zero(t, agent.uploads)
}

func TestPerformProtocolOneRefused(t *testing.T) {
	agent := newFakeUpgradeAgent()
	agent.protocol = 1
	node, dir := setupUpgradePerform(t, agent)

	_, err, _ := collectPerform(t, node, dir, Options{})
	require.Error(t, err)
	assert.Contains(t, UserMessage(err), "does not run the standalone agent protocol")
	assert.Zero(t, agent.uploads)
}

func TestPerformLocalDigestMismatchStopsBeforeUpload(t *testing.T) {
	agent := newFakeUpgradeAgent()
	node, dir := setupUpgradePerform(t, agent)
	// Replace the binary with one that no longer matches the manifest.
	require.NoError(t, os.WriteFile(
		filepath.Join(dir, "nginx-ui-agent-linux-arm64"), make([]byte, MinReleaseSize), 0o755))

	_, err, infos := collectPerform(t, node, dir, Options{})
	require.Error(t, err)
	assert.Contains(t, UserMessage(err), "does not match the manifest")
	assert.Zero(t, agent.uploads)
	assert.Equal(t, []string{"Initialing core upgrader"}, infos)
}

func TestPerformRequiresPairedNode(t *testing.T) {
	agent := newFakeUpgradeAgent()
	withUpgradeSettings(t)
	database := newUpgradeTestDB(t)
	server := httptest.NewServer(agent)
	t.Cleanup(server.Close)
	node := newLegacyUpgradeNode(t, database, "legacy-router", server.URL)
	dir := t.TempDir()
	writeTestRelease(t, dir, testToVersion)

	settings.NodeSettings.AgentUpgradeAllowLegacy = false
	_, err, infos := collectPerform(t, node, dir, Options{})
	require.Error(t, err)
	assert.Contains(t, UserMessage(err), "must be paired")
	assert.Empty(t, infos, "the pairing check runs before any request or message")
	assert.Zero(t, agent.requests)
}

func TestPerformLegacySwitchAllowsTheUpgrade(t *testing.T) {
	agent := newFakeUpgradeAgent()
	withUpgradeSettings(t)
	database := newUpgradeTestDB(t)
	server := httptest.NewServer(agent)
	t.Cleanup(server.Close)
	node := newLegacyUpgradeNode(t, database, "legacy-router", server.URL)
	dir := t.TempDir()
	writeTestRelease(t, dir, testToVersion)

	settings.NodeSettings.AgentUpgradeAllowLegacy = true
	result, err, infos := collectPerform(t, node, dir, Options{})
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.Equal(t, []string{
		"Initialing core upgrader",
		"Uploading agent binary",
		"Performing core upgrade",
		"Upgrade completed",
	}, infos)
}

func TestPerformOneUpgradePerNode(t *testing.T) {
	agent := newFakeUpgradeAgent()
	agent.uploadDelay = 150 * time.Millisecond
	agent.uploadStarted = make(chan struct{}, 1)
	node, dir := setupUpgradePerform(t, agent)

	type outcome struct {
		result *Result
		err    error
	}
	firstDone := make(chan outcome, 1)
	go func() {
		result, err, _ := collectPerform(t, node, dir, Options{})
		firstDone <- outcome{result: result, err: err}
	}()

	select {
	case <-agent.uploadStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("the first upgrade never reached the upload")
	}

	_, err, _ := collectPerform(t, node, dir, Options{})
	require.Error(t, err)
	assert.Contains(t, UserMessage(err), "another upgrade is already running")

	first := <-firstDone
	require.NoError(t, first.err)
	require.NotNil(t, first.result)
	assert.Equal(t, 1, agent.uploads)
}
