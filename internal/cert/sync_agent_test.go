package cert

import (
	"context"
	cryptosha256 "crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/nodeauth"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/go-acme/lego/v5/certcrypto"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func sha256Hex(value string) string {
	sum := cryptosha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

// newCertSyncFixture creates a synchronized certificate with a controller copy
// on disk that the tests can compare against.
func newCertSyncFixture(t *testing.T) (*model.Cert, string, string) {
	t.Helper()
	confDir := withSyncConfDir(t, map[string]string{
		"ssl/example.com_EC256/fullchain.cer": "controller cert",
		"ssl/example.com_EC256/private.key":   "controller key",
	})
	certModel := &model.Cert{
		Name:                  "example.com",
		Domains:               []string{"example.com"},
		KeyType:               certcrypto.EC256,
		SSLCertificatePath:    filepath.Join(confDir, "ssl/example.com_EC256/fullchain.cer"),
		SSLCertificateKeyPath: filepath.Join(confDir, "ssl/example.com_EC256/private.key"),
		SyncNodeIds:           []uint64{1},
	}
	return certModel,
		filepath.Join(confDir, "ssl/example.com_EC256/fullchain.cer"),
		filepath.Join(confDir, "ssl/example.com_EC256/private.key")
}

func agentRecordFor(certPath, keyPath, certDigest, keyDigest string, certExists, keyExists bool) AgentCertRecord {
	return AgentCertRecord{
		ID:                    3,
		Name:                  "example.com",
		KeyType:               "EC256",
		SSLCertificatePath:    certPath,
		SSLCertificateKeyPath: keyPath,
		CertSHA256:            certDigest,
		KeySHA256:             keyDigest,
		CertExists:            certExists,
		KeyExists:             keyExists,
	}
}

func TestCertSyncStatusForStates(t *testing.T) {
	db := withDelegationDB(t)
	certModel, certPath, keyPath := newCertSyncFixture(t)
	require.NoError(t, db.Create(certModel).Error)

	digest := sha256Hex("controller cert")
	keyDigest := sha256Hex("controller key")

	t.Run("synced", func(t *testing.T) {
		status := CertSyncStatusFor(certModel, 1, []AgentCertRecord{
			agentRecordFor(certPath, keyPath, digest, keyDigest, true, true),
		})
		assert.Equal(t, CertSyncStateSynced, status.State)
		require.NotNil(t, status.Controller)
		assert.Equal(t, digest, status.Controller.CertSHA256)
		require.NotNil(t, status.Agent)
		assert.Equal(t, uint64(3), status.Agent.RecordID)
		assert.Zero(t, status.UnmanagedCount)
	})

	t.Run("drift", func(t *testing.T) {
		status := CertSyncStatusFor(certModel, 1, []AgentCertRecord{
			agentRecordFor(certPath, keyPath, sha256Hex("other cert"), keyDigest, true, true),
		})
		assert.Equal(t, CertSyncStateDrift, status.State)
	})

	t.Run("missing file on the node", func(t *testing.T) {
		status := CertSyncStatusFor(certModel, 1, []AgentCertRecord{
			agentRecordFor(certPath, keyPath, "", "", false, true),
		})
		assert.Equal(t, CertSyncStateMissing, status.State)
	})

	t.Run("missing record on the node", func(t *testing.T) {
		status := CertSyncStatusFor(certModel, 1, nil)
		assert.Equal(t, CertSyncStateMissing, status.State)
		assert.Nil(t, status.Agent)
	})

	t.Run("missing controller copy", func(t *testing.T) {
		missingModel := &model.Cert{
			Name:                  "missing",
			SSLCertificatePath:    filepath.Join(t.TempDir(), "absent.cer"),
			SSLCertificateKeyPath: filepath.Join(t.TempDir(), "absent.key"),
			SyncNodeIds:           []uint64{1},
		}
		require.NoError(t, db.Create(missingModel).Error)
		status := CertSyncStatusFor(missingModel, 1, []AgentCertRecord{
			agentRecordFor(certPath, keyPath, digest, keyDigest, true, true),
		})
		assert.Equal(t, CertSyncStateMissing, status.State)
	})

	t.Run("unmanaged for another node", func(t *testing.T) {
		status := CertSyncStatusFor(certModel, 2, []AgentCertRecord{
			agentRecordFor(certPath, keyPath, digest, keyDigest, true, true),
		})
		assert.Equal(t, CertSyncStateUnmanaged, status.State)
		assert.Equal(t, 1, status.UnmanagedCount)
	})

	t.Run("unmanaged records are counted", func(t *testing.T) {
		status := CertSyncStatusFor(certModel, 1, []AgentCertRecord{
			agentRecordFor(certPath, keyPath, digest, keyDigest, true, true),
			agentRecordFor("/srv/nginx/ssl/hand-placed/fullchain.cer", "/srv/nginx/ssl/hand-placed/private.key", "x", "y", true, true),
		})
		assert.Equal(t, CertSyncStateSynced, status.State)
		assert.Equal(t, 1, status.UnmanagedCount)
	})
}

func TestAgentCertificateRecordsRejectsUnreachableNode(t *testing.T) {
	withDelegationDB(t)
	confDir := withSyncConfDir(t, nil)
	certModel := &model.Cert{
		Name:                  "example.com",
		SSLCertificatePath:    filepath.Join(confDir, "fullchain.cer"),
		SSLCertificateKeyPath: filepath.Join(confDir, "private.key"),
		SyncNodeIds:           []uint64{1},
	}

	unreachable := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	unreachable.Close()
	db := model.UseDB()
	_, node := newFakeNode(t, db, nil)
	node.URL = unreachable.URL
	require.NoError(t, db.Model(node).Update("url", unreachable.URL).Error)

	status, err := CertificateSyncStatus(context.Background(), certModel, node)
	require.Error(t, err)
	require.NotNil(t, status)
	assert.Equal(t, CertSyncStateOffline, status.State)
	assert.NotEmpty(t, status.Message)
}

func TestPushCertificateToNodeRetriesTransientFailures(t *testing.T) {
	db := withDelegationDB(t)
	certModel, _, _ := newCertSyncFixture(t)
	require.NoError(t, db.Create(certModel).Error)

	var attempts atomic.Int32
	_, node := newFakeNode(t, db, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == certSyncPathsEndpoint {
			writeCertPathsAnswer(w, certModel.SSLCertificatePath, certModel.SSLCertificateKeyPath)
			return
		}
		attempt := attempts.Add(1)
		if attempt < 3 {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"message":"busy"}`))
			return
		}
		writeCertSyncOKAnswer(w, 17)
	})

	originalDelays := certSyncRetryDelays
	certSyncRetryDelays = []time.Duration{0, 0, 0}
	t.Cleanup(func() { certSyncRetryDelays = originalDelays })

	remoteID, err := PushCertificateToNode(context.Background(), node, certModel)
	require.NoError(t, err)
	assert.Equal(t, uint64(17), remoteID)
	assert.Equal(t, int32(3), attempts.Load(), "a transient failure is retried")
}

func TestPushCertificateToNodeDoesNotRetryADeterministicFailure(t *testing.T) {
	db := withDelegationDB(t)
	certModel, _, _ := newCertSyncFixture(t)
	require.NoError(t, db.Create(certModel).Error)

	var attempts atomic.Int32
	_, node := newFakeNode(t, db, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == certSyncPathsEndpoint {
			writeCertPathsAnswer(w, certModel.SSLCertificatePath, certModel.SSLCertificateKeyPath)
			return
		}
		attempts.Add(1)
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"message":"certificate and private key do not match"}`))
	})

	originalDelays := certSyncRetryDelays
	certSyncRetryDelays = []time.Duration{0, 0, 0}
	t.Cleanup(func() { certSyncRetryDelays = originalDelays })

	_, err := PushCertificateToNode(context.Background(), node, certModel)
	require.Error(t, err)
	assert.Equal(t, int32(1), attempts.Load())

	var requestErr *AgentRequestError
	require.True(t, errors.As(err, &requestErr))
	assert.Equal(t, http.StatusBadRequest, requestErr.Status)
	assert.Contains(t, requestErr.Message, "do not match")
}

func TestPushCertificateToNodeReportsAMissingControllerCopy(t *testing.T) {
	db := withDelegationDB(t)
	confDir := withSyncConfDir(t, nil)
	certModel := &model.Cert{
		Name:                  "missing",
		SSLCertificatePath:    filepath.Join(confDir, "absent.cer"),
		SSLCertificateKeyPath: filepath.Join(confDir, "absent.key"),
	}
	require.NoError(t, db.Create(certModel).Error)
	_, node := newFakeNode(t, db, nil)

	_, err := PushCertificateToNode(context.Background(), node, certModel)
	require.Error(t, err)
	var requestErr *AgentRequestError
	require.True(t, errors.As(err, &requestErr))
	assert.Equal(t, http.StatusConflict, requestErr.Status)
}

func TestPushCertificateToNodeReportsAnOfflineNodeAfterRetrying(t *testing.T) {
	db := withDelegationDB(t)
	certModel, _, _ := newCertSyncFixture(t)
	require.NoError(t, db.Create(certModel).Error)

	unreachable := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	unreachable.Close()
	_, node := newFakeNode(t, db, nil)
	node.URL = unreachable.URL
	require.NoError(t, db.Model(node).Update("url", unreachable.URL).Error)

	originalDelays := certSyncRetryDelays
	certSyncRetryDelays = []time.Duration{0, 0, 0}
	t.Cleanup(func() { certSyncRetryDelays = originalDelays })

	remoteID, err := PushCertificateToNode(context.Background(), node, certModel)
	require.Error(t, err)
	assert.Zero(t, remoteID)

	var requestErr *AgentRequestError
	require.True(t, errors.As(err, &requestErr))
	assert.Equal(t, http.StatusGatewayTimeout, requestErr.Status)
	assert.True(t, requestErr.Transport, "the outcome of a write to an unreachable node is unknown")
}

func TestManualResyncDoesNotTripTheReplicationLoopGuard(t *testing.T) {
	db := withDelegationDB(t)
	certModel, _, _ := newCertSyncFixture(t)
	require.NoError(t, db.Create(certModel).Error)

	var pushes, lookups atomic.Int32
	_, node := newFakeNode(t, db, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == certSyncPathsEndpoint {
			lookups.Add(1)
			writeCertPathsAnswer(w, certModel.SSLCertificatePath, certModel.SSLCertificateKeyPath)
			return
		}
		pushes.Add(1)
		writeCertSyncOKAnswer(w, 17)
	})

	originalDelays := certSyncRetryDelays
	certSyncRetryDelays = []time.Duration{0, 0, 0}
	t.Cleanup(func() { certSyncRetryDelays = originalDelays })

	// The default loop guard of the signed node client drops the sixth
	// byte-identical write within a minute. A person clicking "Sync now" with an
	// unchanged certificate must not hit it, so eight sequential resyncs must
	// all reach the node.
	for attempt := 1; attempt <= 8; attempt++ {
		remoteID, err := PushCertificateToNode(context.Background(), node, certModel)
		require.NoError(t, err, "manual resync %d was dropped", attempt)
		assert.Equal(t, uint64(17), remoteID)
	}
	assert.Equal(t, int32(8), pushes.Load(), "every manual resync reached the node")
	assert.Equal(t, int32(8), lookups.Load(), "every operation resolves the node paths once")
}

func TestAutomaticPushKeepsTheReplicationLoopGuard(t *testing.T) {
	db := withDelegationDB(t)
	certModel, _, _ := newCertSyncFixture(t)
	require.NoError(t, db.Create(certModel).Error)
	_, node := newFakeNode(t, db, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == certSyncPathsEndpoint {
			writeCertPathsAnswer(w, certModel.SSLCertificatePath, certModel.SSLCertificateKeyPath)
			return
		}
		writeCertSyncOKAnswer(w, 1)
	})

	payload, err := syncPayloadForNode(context.Background(), node, certModel)
	require.NoError(t, err)
	body, err := json.Marshal(payload)
	require.NoError(t, err)

	// The automatic push of sync.go replicates certificates between nodes and
	// keeps the guarded client: the sixth identical write within the window is
	// refused as a replication loop.
	for attempt := 1; attempt <= 5; attempt++ {
		_, err := deployWithReply(node, certModel, body)
		require.NoError(t, err, "automatic push %d", attempt)
	}
	_, err = deployWithReply(node, certModel, body)
	require.Error(t, err)
	assert.True(t, errors.Is(err, nodeauth.ErrReplicationLoop),
		"the automatic push must keep the replication loop guard, got %v", err)
}

func TestSyncPayloadForDelegatedCertificateUsesRemotePaths(t *testing.T) {
	db := withDelegationDB(t)
	confDir := withSyncConfDir(t, map[string]string{
		"ssl/nodes/1/example.com_EC256/fullchain.cer": "cert",
		"ssl/nodes/1/example.com_EC256/private.key":   "key",
	})
	certModel := &model.Cert{
		Name:                        "example.com",
		KeyType:                     certcrypto.EC256,
		SSLCertificatePath:          filepath.Join(confDir, "ssl/nodes/1/example.com_EC256/fullchain.cer"),
		SSLCertificateKeyPath:       filepath.Join(confDir, "ssl/nodes/1/example.com_EC256/private.key"),
		DelegatedNodeID:             1,
		RemoteSSLCertificatePath:    "/srv/nginx/ssl/example.com/fullchain.cer",
		RemoteSSLCertificateKeyPath: "/srv/nginx/ssl/example.com/private.key",
	}
	require.NoError(t, db.Create(certModel).Error)
	fake, node := newFakeNode(t, db, nil)

	payload, err := syncPayloadForNode(context.Background(), node, certModel)
	require.NoError(t, err)
	assert.Equal(t, "/srv/nginx/ssl/example.com/fullchain.cer", payload.SSLCertificatePath)
	assert.Equal(t, "/srv/nginx/ssl/example.com/private.key", payload.SSLCertificateKeyPath)
	assert.True(t, payload.Delegated)
	assert.Equal(t, "cert", payload.SSLCertificate)
	assert.Equal(t, "key", payload.SSLCertificateKey)

	body, err := json.Marshal(payload)
	require.NoError(t, err)
	assert.Contains(t, string(body), `"delegated":true`)
	fake.mu.Lock()
	defer fake.mu.Unlock()
	assert.Empty(t, fake.requests, "a delegated certificate must not ask the node for its paths")
}
