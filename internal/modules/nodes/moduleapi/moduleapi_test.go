package moduleapi

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/analytic"
	"github.com/0xJacky/Nginx-UI/internal/nodeauth"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/settings"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

const (
	nodesTestCryptoSecret = "4a82fe17c5aab629007462b303c367d2863b7db28b95c8f869f2f815672d41d8"
	nodesTestInstanceID   = "6f1c8a44-6a0c-4d8b-9d97-2b0a1f6f6f11"
	nodesTestNodeSecret   = "nodes-moduleapi-shared-secret"
	nodesTestLegacySecret = "nodes-moduleapi-legacy-secret"
)

// nodesFixture is the controller database and the records the artifact opens
// from its own connection.
type nodesFixture struct {
	db              *gorm.DB
	node            *model.Node
	runtime         *model.Node
	localNamespace  *model.Namespace
	remoteNamespace *model.Namespace
}

// newNodesFixture creates a file-backed database and app.ini, because the
// artifact opens the controller database itself instead of sharing the test
// process's in-memory connection. The crypto secret and instance id are set
// before the records are written so nodeauth encrypts the stored legacy secret
// the way the kernel does.
func newNodesFixture(t *testing.T) (*nodesFixture, string) {
	t.Helper()
	previousSecret := settings.CryptoSettings.Secret
	previousInstanceID := settings.NodeSettings.InstanceID
	previousNodeSecret := settings.NodeSettings.Secret
	settings.CryptoSettings.Secret = nodesTestCryptoSecret
	settings.NodeSettings.InstanceID = nodesTestInstanceID
	settings.NodeSettings.Secret = nodesTestNodeSecret
	t.Cleanup(func() {
		settings.CryptoSettings.Secret = previousSecret
		settings.NodeSettings.InstanceID = previousInstanceID
		settings.NodeSettings.Secret = previousNodeSecret
	})

	dir := t.TempDir()
	confPath := filepath.Join(dir, "app.ini")
	require.NoError(t, os.WriteFile(confPath, []byte(`[app]
PageSize  = 10
JwtSecret = nodes-moduleapi-test-secret

[server]
Host    = 127.0.0.1
Port    = 9000
RunMode = release

[database]
Name = nodesartifact

[crypto]
Secret = `+nodesTestCryptoSecret+`

[node]
Name       = nodes-moduleapi-test
Secret     = `+nodesTestNodeSecret+`
InstanceID = `+nodesTestInstanceID+`
Demo       = false
`), 0o644))

	db, err := gorm.Open(sqlite.Open(filepath.Join(dir, "nodesartifact.db")), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(
		&model.Node{}, &model.NodeCredential{}, &model.NodeControllerCredential{}, &model.Namespace{},
	))

	node := &model.Node{
		Name: "full-peer", URL: "http://127.0.0.1:9001", Kind: model.NodeKindFull,
		Enabled: true, AuthMethod: model.NodeAuthMethodLegacy,
		CredentialStatus: model.NodeCredentialStatusActive,
	}
	require.NoError(t, db.Create(node).Error)
	encrypted, err := nodeauth.EncryptPrivateCredential(
		nodeauth.LegacyCredentialPurpose(node.ID), []byte(nodesTestLegacySecret))
	require.NoError(t, err)
	require.NoError(t, db.Model(node).Update("encrypted_legacy_secret", encrypted).Error)
	node.EncryptedLegacySecret = encrypted

	runtime := &model.Node{
		Name: "runtime-agent", URL: "http://127.0.0.1:1", Kind: model.NodeKindRuntime,
		Enabled: true, AuthMethod: model.NodeAuthMethodPaired,
		CredentialStatus: model.NodeCredentialStatusUnpaired,
	}
	require.NoError(t, db.Create(runtime).Error)

	localNamespace := &model.Namespace{
		Name: "moduleapi-local", DeployMode: model.DeployModeLocal,
		PostSyncAction: model.PostSyncActionNone, UpstreamTestType: model.UpstreamTestLocal,
		SyncStrategy: model.SyncStrategyManual,
	}
	require.NoError(t, db.Create(localNamespace).Error)
	remoteNamespace := &model.Namespace{
		Name: "moduleapi-remote", DeployMode: model.DeployModeRemote,
		SyncNodeIds: []uint64{runtime.ID}, PostSyncAction: model.PostSyncActionNone,
		UpstreamTestType: model.UpstreamTestLocal, SyncStrategy: model.SyncStrategyManual,
	}
	require.NoError(t, db.Create(remoteNamespace).Error)

	return &nodesFixture{
		db: db, node: node, runtime: runtime,
		localNamespace: localNamespace, remoteNamespace: remoteNamespace,
	}, confPath
}

// schemaSnapshot returns the schema rows of the fixture database. The artifact
// must leave them untouched: it opens the existing database and never runs a
// migration.
func schemaSnapshot(t *testing.T, db *gorm.DB) []string {
	t.Helper()
	var rows []struct {
		Type string
		Name string
		SQL  string
	}
	require.NoError(t, db.Raw("SELECT type, name, sql FROM sqlite_master ORDER BY type, name").Scan(&rows).Error)
	snapshot := make([]string, 0, len(rows))
	for _, row := range rows {
		snapshot = append(snapshot, row.Type+" "+row.Name+" "+row.SQL)
	}
	return snapshot
}

func TestNewRequiresAReadableConfiguration(t *testing.T) {
	_, err := New("")
	require.Error(t, err)
	require.Contains(t, err.Error(), ConfigPathEnv)

	_, err = New(filepath.Join(t.TempDir(), "missing.ini"))
	require.Error(t, err)
}

// TestServerServesTheMigratedNodesAPI proves the artifact process can answer the
// moved node and namespace handlers from a copy of the controller database and
// app.ini.
func TestServerServesTheMigratedNodesAPI(t *testing.T) {
	fixture, confPath := newNodesFixture(t)
	before := schemaSnapshot(t, fixture.db)
	t.Cleanup(func() { analytic.ReplaceNodeMap(nil) })

	server, err := New(confPath)
	require.NoError(t, err)

	// The list merges the caller-supplied live status snapshot, because the
	// analytic poller belongs to the core process.
	snapshot := analytic.TNodeMap{
		fixture.node.ID: {
			Node:     fixture.node,
			NodeStat: analytic.NodeStat{Status: true},
		},
	}
	statusJSON, err := json.Marshal(snapshot)
	require.NoError(t, err)

	list := server.Serve(context.Background(), Params{
		Method: http.MethodGet, Path: "/api/nodes", NodeStatus: statusJSON,
	})
	require.Equal(t, http.StatusOK, list.Status, string(list.Body))
	var nodeList struct {
		Data []struct {
			ID     uint64 `json:"id"`
			Name   string `json:"name"`
			Kind   string `json:"kind"`
			Status bool   `json:"status"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(list.Body, &nodeList))
	require.Len(t, nodeList.Data, 2)
	var foundFull bool
	for _, node := range nodeList.Data {
		if node.ID == fixture.node.ID {
			foundFull = true
			require.Equal(t, fixture.node.Name, node.Name)
			require.Equal(t, model.NodeKindFull, node.Kind)
			require.True(t, node.Status, "the forwarded node status snapshot was not restored")
		}
	}
	require.True(t, foundFull)

	detail := server.Serve(context.Background(), Params{
		Method: http.MethodGet, Path: "/api/nodes/" + strconv.FormatUint(fixture.node.ID, 10),
	})
	require.Equal(t, http.StatusOK, detail.Status, string(detail.Body))
	require.Contains(t, string(detail.Body), fixture.node.Name)

	inventory := server.Serve(context.Background(), Params{
		Method: http.MethodGet, Path: "/api/node_inventory_summary",
	})
	require.Equal(t, http.StatusOK, inventory.Status, string(inventory.Body))

	// Node CRUD works against the existing database.
	create := server.Serve(context.Background(), Params{
		Method: http.MethodPost, Path: "/api/nodes",
		Body: `{"name":"artifact-node","url":"http://127.0.0.1:9002","enabled":false}`,
	})
	require.Equal(t, http.StatusCreated, create.Status, string(create.Body))
	// The add handler marks the request body sensitive; the marker has to travel
	// back with the answer so the core audit middleware redacts it.
	require.True(t, create.SensitiveRequest)
	var created model.Node
	require.NoError(t, json.Unmarshal(create.Body, &created))
	require.NotZero(t, created.ID)
	var stored model.Node
	require.NoError(t, fixture.db.Where("id = ?", created.ID).First(&stored).Error)

	edit := server.Serve(context.Background(), Params{
		Method: http.MethodPost, Path: "/api/nodes/" + strconv.FormatUint(created.ID, 10),
		Body: `{"name":"artifact-node-edited","url":"http://127.0.0.1:9002","enabled":false}`,
	})
	require.Equal(t, http.StatusOK, edit.Status, string(edit.Body))
	require.NoError(t, fixture.db.Where("id = ?", created.ID).First(&stored).Error)
	require.Equal(t, "artifact-node-edited", stored.Name)

	deleted := server.Serve(context.Background(), Params{
		Method: http.MethodDelete, Path: "/api/nodes/" + strconv.FormatUint(created.ID, 10),
	})
	require.Equal(t, http.StatusNoContent, deleted.Status, string(deleted.Body))
	var count int64
	require.NoError(t, fixture.db.Model(&model.Node{}).Where("id = ?", created.ID).Count(&count).Error)
	require.Zero(t, count)

	recovered := server.Serve(context.Background(), Params{
		Method: http.MethodPatch, Path: "/api/nodes/" + strconv.FormatUint(created.ID, 10),
	})
	require.Equal(t, http.StatusNoContent, recovered.Status, string(recovered.Body))
	require.NoError(t, fixture.db.Model(&model.Node{}).Where("id = ?", created.ID).Count(&count).Error)
	require.EqualValues(t, 1, count)

	// A legacy secret submitted through the artifact is encrypted with the same
	// core crypto state the kernel uses.
	legacy := server.Serve(context.Background(), Params{
		Method: http.MethodPost, Path: "/api/nodes",
		Body: `{"name":"legacy-node","url":"http://127.0.0.1:9003","enabled":false,"legacy_secret":"` + nodesTestLegacySecret + `"}`,
	})
	require.Equal(t, http.StatusCreated, legacy.Status, string(legacy.Body))
	var legacyNode model.Node
	require.NoError(t, json.Unmarshal(legacy.Body, &legacyNode))
	require.NoError(t, fixture.db.Where("id = ?", legacyNode.ID).First(&legacyNode).Error)
	require.NotEmpty(t, legacyNode.EncryptedLegacySecret)

	// The secret reveal needs the verified two-factor marker the core gate set
	// and marks the response sensitive.
	nodeID := strconv.FormatUint(fixture.node.ID, 10)
	unverified := server.Serve(context.Background(), Params{
		Method: http.MethodGet, Path: "/api/nodes/" + nodeID + "/secret",
	})
	require.Equal(t, http.StatusUnauthorized, unverified.Status, string(unverified.Body))
	revealed := server.Serve(context.Background(), Params{
		Method: http.MethodGet, Path: "/api/nodes/" + nodeID + "/secret", VerifiedTwoFactor: true,
	})
	require.Equal(t, http.StatusOK, revealed.Status, string(revealed.Body))
	require.Contains(t, string(revealed.Body), nodesTestLegacySecret)
	require.True(t, revealed.SensitiveResponse)

	// The namespace list keeps both views: the local one excludes a
	// remote-deploy namespace, while a selected runtime node keeps only the
	// namespaces deployed to it.
	localView := server.Serve(context.Background(), Params{Method: http.MethodGet, Path: "/api/namespaces"})
	require.Equal(t, http.StatusOK, localView.Status, string(localView.Body))
	require.Contains(t, string(localView.Body), fixture.localNamespace.Name)
	require.NotContains(t, string(localView.Body), fixture.remoteNamespace.Name)

	runtimeView := server.Serve(context.Background(), Params{
		Method: http.MethodGet, Path: "/api/namespaces", RuntimeNodeID: fixture.runtime.ID,
	})
	require.Equal(t, http.StatusOK, runtimeView.Status, string(runtimeView.Body))
	require.Contains(t, string(runtimeView.Body), fixture.remoteNamespace.Name)
	require.NotContains(t, string(runtimeView.Body), fixture.localNamespace.Name)

	// Namespace CRUD runs against the existing database.
	namespaceBody := `{"name":"moduleapi-created","sync_node_ids":[],"post_sync_action":"none",` +
		`"upstream_test_type":"local","deploy_mode":"local","sync_strategy":"manual","sync_interval_minutes":30}`
	namespaceCreated := server.Serve(context.Background(), Params{
		Method: http.MethodPost, Path: "/api/namespaces", Body: namespaceBody,
	})
	require.Equal(t, http.StatusOK, namespaceCreated.Status, string(namespaceCreated.Body))
	var namespace model.Namespace
	require.NoError(t, json.Unmarshal(namespaceCreated.Body, &namespace))
	require.NotZero(t, namespace.ID)

	namespaceUpdated := server.Serve(context.Background(), Params{
		Method: http.MethodPost, Path: "/api/namespaces/" + strconv.FormatUint(namespace.ID, 10),
		Body: `{"name":"moduleapi-renamed","sync_node_ids":[],"post_sync_action":"none",` +
			`"upstream_test_type":"local","deploy_mode":"local","sync_strategy":"manual","sync_interval_minutes":30}`,
	})
	require.Equal(t, http.StatusOK, namespaceUpdated.Status, string(namespaceUpdated.Body))
	var storedNamespace model.Namespace
	require.NoError(t, fixture.db.Where("id = ?", namespace.ID).First(&storedNamespace).Error)
	require.Equal(t, "moduleapi-renamed", storedNamespace.Name)

	namespaceDeleted := server.Serve(context.Background(), Params{
		Method: http.MethodDelete, Path: "/api/namespaces/" + strconv.FormatUint(namespace.ID, 10),
	})
	require.Equal(t, http.StatusNoContent, namespaceDeleted.Status, string(namespaceDeleted.Body))
	namespaceRecovered := server.Serve(context.Background(), Params{
		Method: http.MethodPost, Path: "/api/namespaces/" + strconv.FormatUint(namespace.ID, 10) + "/recover",
	})
	require.Contains(t, []int{http.StatusOK, http.StatusNoContent}, namespaceRecovered.Status,
		string(namespaceRecovered.Body))

	// The legacy pairing upgrade reads the node principal the core
	// authenticated and issues a controller credential.
	publicKey := make([]byte, 32)
	for index := range publicKey {
		publicKey[index] = byte(index + 1)
	}
	pairBody, err := json.Marshal(map[string]string{
		"controller_instance_id": uuid.NewString(),
		"public_key":             base64.RawURLEncoding.EncodeToString(publicKey),
	})
	require.NoError(t, err)
	unauthenticated := server.Serve(context.Background(), Params{
		Method: http.MethodPost, Path: "/api/node/pair/upgrade", Body: string(pairBody),
	})
	require.Equal(t, http.StatusForbidden, unauthenticated.Status, string(unauthenticated.Body))
	paired := server.Serve(context.Background(), Params{
		Method: http.MethodPost, Path: "/api/node/pair/upgrade", Body: string(pairBody),
		NodeAuthMethod:   model.NodeAuthMethodLegacy,
		NodeCredentialID: "legacy", NodeControllerInstanceID: "legacy",
	})
	require.Equal(t, http.StatusCreated, paired.Status, string(paired.Body))
	var pairing struct {
		CredentialID     string `json:"credential_id"`
		TargetInstanceID string `json:"target_instance_id"`
		Confirmation     string `json:"confirmation"`
	}
	require.NoError(t, json.Unmarshal(paired.Body, &pairing))
	require.NotEmpty(t, pairing.CredentialID)
	require.Equal(t, nodesTestInstanceID, pairing.TargetInstanceID)
	require.NotEmpty(t, pairing.Confirmation)
	var credential model.NodeControllerCredential
	require.NoError(t, fixture.db.Where("credential_id = ?", pairing.CredentialID).First(&credential).Error)

	// Controller credentials are listed through the artifact.
	credentialList := server.Serve(context.Background(), Params{
		Method: http.MethodGet, Path: "/api/node/credentials", VerifiedTwoFactor: true,
	})
	require.Equal(t, http.StatusOK, credentialList.Status, string(credentialList.Body))
	require.Contains(t, string(credentialList.Body), pairing.CredentialID)

	// The node has no paired credential yet, so the list is empty.
	nodeCredentialList := server.Serve(context.Background(), Params{
		Method: http.MethodGet, Path: "/api/nodes/" + nodeID + "/credentials", VerifiedTwoFactor: true,
	})
	require.Equal(t, http.StatusOK, nodeCredentialList.Status, string(nodeCredentialList.Body))
	require.JSONEq(t, `[]`, string(nodeCredentialList.Body))

	// The credential rotation handshake is authenticated by the node principal
	// and applied to the controller credential record.
	rotationKey := make([]byte, 32)
	for index := range rotationKey {
		rotationKey[index] = byte(index + 33)
	}
	rotationBody, err := json.Marshal(map[string]string{
		"public_key": base64.RawURLEncoding.EncodeToString(rotationKey),
	})
	require.NoError(t, err)
	rotatePath := "/api/node/credentials/" + pairing.CredentialID + "/rotation"
	beginRotation := server.Serve(context.Background(), Params{
		Method: http.MethodPost, Path: rotatePath, Body: string(rotationBody),
		NodeAuthMethod: model.NodeAuthMethodPaired, NodeCredentialID: pairing.CredentialID,
	})
	require.Equal(t, http.StatusNoContent, beginRotation.Status, string(beginRotation.Body))
	confirmRotation := server.Serve(context.Background(), Params{
		Method: http.MethodPost, Path: rotatePath + "/confirm",
		NodeAuthMethod: model.NodeAuthMethodPaired, NodeCredentialID: pairing.CredentialID,
	})
	require.Equal(t, http.StatusNoContent, confirmRotation.Status, string(confirmRotation.Body))
	var rotated model.NodeControllerCredential
	require.NoError(t, fixture.db.Where("credential_id = ?", pairing.CredentialID).First(&rotated).Error)
	require.Equal(t, model.NodeCredentialStatusActive, rotated.Status)
	require.Equal(t, rotationKey, rotated.PublicKey)

	// The artifact applied no schema migration while serving the requests.
	require.Equal(t, before, schemaSnapshot(t, fixture.db))
}

// TestServerRestoresTheReadOnlyServiceTokenRule proves the artifact's
// re-applied middleware answers a service token the way the in-core route did:
// an administrator route refuses an interactive operation, and a mutation
// refuses a read-only token.
func TestServerRestoresTheReadOnlyServiceTokenRule(t *testing.T) {
	_, confPath := newNodesFixture(t)
	server, err := New(confPath)
	require.NoError(t, err)

	admin := server.Serve(context.Background(), Params{
		Method: http.MethodPost, Path: "/api/nodes", Body: "{}", ReadOnlyToken: true,
	})
	require.Equal(t, http.StatusForbidden, admin.Status, string(admin.Body))
	require.Contains(t, string(admin.Body), "interactive administrator")

	mutation := server.Serve(context.Background(), Params{
		Method: http.MethodPost, Path: "/api/nodes/sync", Body: `{"node_ids":[]}`, ReadOnlyToken: true,
	})
	require.Equal(t, http.StatusForbidden, mutation.Status, string(mutation.Body))
	require.JSONEq(t, `{"message":"Service token write scope is required"}`, string(mutation.Body))

	read := server.Serve(context.Background(), Params{
		Method: http.MethodGet, Path: "/api/nodes", ReadOnlyToken: true,
	})
	require.Equal(t, http.StatusOK, read.Status, string(read.Body))
}

// TestServerDoesNotMountTheEnabledNodeWebSocket keeps the enabled-node stream
// core-owned: the artifact answers 404 instead of serving it.
func TestServerDoesNotMountTheEnabledNodeWebSocket(t *testing.T) {
	_, confPath := newNodesFixture(t)
	server, err := New(confPath)
	require.NoError(t, err)
	response := server.Serve(context.Background(), Params{
		Method: http.MethodGet, Path: "/api/nodes/enabled",
	})
	require.Equal(t, http.StatusNotFound, response.Status, string(response.Body))
}

// TestServerUnknownPathAnswersNotFound keeps a misrouted action from looking
// successful.
func TestServerUnknownPathAnswersNotFound(t *testing.T) {
	_, confPath := newNodesFixture(t)
	server, err := New(confPath)
	require.NoError(t, err)
	response := server.Serve(context.Background(), Params{
		Method: http.MethodGet, Path: "/api/nodes/unknown/extra",
	})
	require.Equal(t, http.StatusNotFound, response.Status, string(response.Body))
	require.False(t, strings.Contains(string(response.Body), "module route not found"))
}
