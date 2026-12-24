package cert

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/nodeauth"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/go-acme/lego/v5/certcrypto"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	windowsCertPath = `C:\nginx\conf\ssl\win-test.local_EC256\fullchain.cer`
	windowsKeyPath  = `C:\nginx\conf\ssl\win-test.local_EC256\private.key`
)

func writeCertPathsAnswer(w http.ResponseWriter, certPath, keyPath string) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(SyncPaths{
		SSLCertificatePath:    certPath,
		SSLCertificateKeyPath: keyPath,
	})
}

func writeCertSyncOKAnswer(w http.ResponseWriter, id uint64) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = fmt.Fprintf(w, `{"message":"ok","id":%d}`, id)
}

// writeControllerCertFiles puts a certificate pair in a temporary controller
// conf dir and returns the paths and the conf dir.
func writeControllerCertFiles(t *testing.T, name string, keyType certcrypto.KeyType) (confDir, certPath, keyPath string) {
	t.Helper()
	dir := filepath.Join("ssl", name+"_"+string(keyType))
	confDir = withSyncConfDir(t, map[string]string{
		filepath.Join(dir, "fullchain.cer"): "controller cert",
		filepath.Join(dir, "private.key"):   "controller key",
	})
	certPath = filepath.Join(confDir, dir, "fullchain.cer")
	keyPath = filepath.Join(confDir, dir, "private.key")
	return confDir, certPath, keyPath
}

func newSyncCertModel(name string, certPath, keyPath string) *model.Cert {
	return &model.Cert{
		Name:                  name,
		Domains:               []string{name},
		KeyType:               certcrypto.EC256,
		SSLCertificatePath:    certPath,
		SSLCertificateKeyPath: keyPath,
	}
}

// hijackAndClose drops the connection without an answer, which makes the
// controller see a transport failure.
func hijackAndClose(w http.ResponseWriter) {
	hijacker, ok := w.(http.Hijacker)
	if !ok {
		return
	}
	conn, _, err := hijacker.Hijack()
	if err == nil {
		_ = conn.Close()
	}
}

func waitForClose(t *testing.T, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the node did not receive the expected certificate request")
	}
}

func TestSyncToRemoteServerKeepsControllerPathsForLinuxNode(t *testing.T) {
	db := withDelegationDB(t)
	confDir, certPath, keyPath := writeControllerCertFiles(t, "example.com", certcrypto.EC256)
	_ = confDir

	done := make(chan struct{})
	var once sync.Once
	finish := func() { once.Do(func() { close(done) }) }

	fake, node := newFakeNode(t, db, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == certSyncPathsEndpoint:
			writeCertPathsAnswer(w, certPath, keyPath)
		case r.Method == http.MethodPut && r.URL.Path == certSyncEndpoint:
			writeCertSyncOKAnswer(w, 1)
			finish()
		default:
			http.NotFound(w, r)
		}
	})
	certModel := newSyncCertModel("example.com", certPath, keyPath)
	certModel.SyncNodeIds = []uint64{node.ID}
	require.NoError(t, db.Create(certModel).Error)

	require.NoError(t, SyncToRemoteServer(certModel))
	waitForClose(t, done)

	fake.mu.Lock()
	defer fake.mu.Unlock()
	require.Len(t, fake.requests, 2)
	assert.Equal(t, http.MethodPost, fake.requests[0].Method)
	assert.Equal(t, certSyncPathsEndpoint, fake.requests[0].URL.Path)
	assert.JSONEq(t, `{"name":"example.com","server_name":["example.com"],"key_type":"EC256"}`,
		string(fake.bodies[0]))
	assert.Equal(t, http.MethodPut, fake.requests[1].Method)
	assert.Equal(t, certSyncEndpoint, fake.requests[1].URL.Path)

	// A Linux node with the same conf dir must get exactly the body of today.
	expected, err := newSyncPayload(certModel.Name, certPath, keyPath, certModel.GetKeyType())
	require.NoError(t, err)
	expectedBody, err := json.Marshal(expected)
	require.NoError(t, err)
	assert.Equal(t, string(expectedBody), string(fake.bodies[1]))
}

func TestCertificateSyncUsesWindowsNodePaths(t *testing.T) {
	t.Run("sync", func(t *testing.T) {
		db := withDelegationDB(t)
		_, certPath, keyPath := writeControllerCertFiles(t, "win-test.local", certcrypto.EC256)

		done := make(chan struct{})
		var once sync.Once
		finish := func() { once.Do(func() { close(done) }) }
		fake, node := newFakeNode(t, db, func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodPost && r.URL.Path == certSyncPathsEndpoint:
				writeCertPathsAnswer(w, windowsCertPath, windowsKeyPath)
			case r.Method == http.MethodPut && r.URL.Path == certSyncEndpoint:
				writeCertSyncOKAnswer(w, 5)
				finish()
			default:
				http.NotFound(w, r)
			}
		})
		certModel := newSyncCertModel("win-test.local", certPath, keyPath)
		certModel.SyncNodeIds = []uint64{node.ID}
		require.NoError(t, db.Create(certModel).Error)

		require.NoError(t, SyncToRemoteServer(certModel))
		waitForClose(t, done)

		fake.mu.Lock()
		defer fake.mu.Unlock()
		require.Len(t, fake.requests, 2)
		assert.Equal(t, certSyncPathsEndpoint, fake.requests[0].URL.Path)
		var payload SyncCertificatePayload
		require.NoError(t, json.Unmarshal(fake.bodies[1], &payload))
		assert.Equal(t, windowsCertPath, payload.SSLCertificatePath)
		assert.Equal(t, windowsKeyPath, payload.SSLCertificateKeyPath)
		assert.Equal(t, "controller cert", payload.SSLCertificate)
		assert.Equal(t, "controller key", payload.SSLCertificateKey)
		assert.Equal(t, certcrypto.EC256, payload.KeyType)
		assert.False(t, payload.Delegated)
	})

	t.Run("push", func(t *testing.T) {
		db := withDelegationDB(t)
		_, certPath, keyPath := writeControllerCertFiles(t, "win-test.local", certcrypto.EC256)
		fake, node := newFakeNode(t, db, func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodPost && r.URL.Path == certSyncPathsEndpoint:
				writeCertPathsAnswer(w, windowsCertPath, windowsKeyPath)
			case r.Method == http.MethodPut && r.URL.Path == certSyncEndpoint:
				writeCertSyncOKAnswer(w, 17)
			default:
				http.NotFound(w, r)
			}
		})
		certModel := newSyncCertModel("win-test.local", certPath, keyPath)
		certModel.SyncNodeIds = []uint64{node.ID}
		require.NoError(t, db.Create(certModel).Error)

		remoteID, err := PushCertificateToNode(context.Background(), node, certModel)
		require.NoError(t, err)
		assert.Equal(t, uint64(17), remoteID)

		fake.mu.Lock()
		defer fake.mu.Unlock()
		require.Len(t, fake.requests, 2)
		assert.Equal(t, http.MethodPost, fake.requests[0].Method)
		assert.Equal(t, certSyncPathsEndpoint, fake.requests[0].URL.Path)
		assert.Equal(t, http.MethodPut, fake.requests[1].Method)
		var payload SyncCertificatePayload
		require.NoError(t, json.Unmarshal(fake.bodies[1], &payload))
		assert.Equal(t, windowsCertPath, payload.SSLCertificatePath)
		assert.Equal(t, windowsKeyPath, payload.SSLCertificateKeyPath)
		assert.Equal(t, "controller cert", payload.SSLCertificate)
		assert.Equal(t, "controller key", payload.SSLCertificateKey)
	})

	t.Run("remove", func(t *testing.T) {
		db := withDelegationDB(t)
		_, certPath, keyPath := writeControllerCertFiles(t, "win-test.local", certcrypto.EC256)
		fake, node := newFakeNode(t, db, func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodPost && r.URL.Path == certSyncPathsEndpoint:
				writeCertPathsAnswer(w, windowsCertPath, windowsKeyPath)
			case r.Method == http.MethodDelete && r.URL.Path == certSyncEndpoint:
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"message":"ok"}`))
			default:
				http.NotFound(w, r)
			}
		})
		certModel := newSyncCertModel("win-test.local", certPath, keyPath)
		certModel.SyncNodeIds = []uint64{node.ID}
		require.NoError(t, db.Create(certModel).Error)

		require.NoError(t, RemoveCertificateFromNode(context.Background(), node, certModel))

		fake.mu.Lock()
		defer fake.mu.Unlock()
		require.Len(t, fake.requests, 2)
		assert.Equal(t, certSyncPathsEndpoint, fake.requests[0].URL.Path)
		assert.Equal(t, http.MethodDelete, fake.requests[1].Method)
		var paths SyncPaths
		require.NoError(t, json.Unmarshal(fake.bodies[1], &paths))
		assert.Equal(t, windowsCertPath, paths.SSLCertificatePath)
		assert.Equal(t, windowsKeyPath, paths.SSLCertificateKeyPath)
	})
}

func TestCertificateSyncKeepsControllerPathsWhenPathsEndpointIsMissing(t *testing.T) {
	for _, status := range []int{
		http.StatusNotFound,
		http.StatusMethodNotAllowed,
		http.StatusNotAcceptable,
		http.StatusNotImplemented,
	} {
		t.Run(fmt.Sprintf("push %d", status), func(t *testing.T) {
			db := withDelegationDB(t)
			_, certPath, keyPath := writeControllerCertFiles(t, "example.com", certcrypto.EC256)
			fake, node := newFakeNode(t, db, func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.URL.Path == certSyncPathsEndpoint:
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(status)
					_, _ = w.Write([]byte(`{"message":"not found"}`))
				case r.Method == http.MethodPut && r.URL.Path == certSyncEndpoint:
					writeCertSyncOKAnswer(w, 9)
				default:
					http.NotFound(w, r)
				}
			})
			certModel := newSyncCertModel("example.com", certPath, keyPath)
			certModel.SyncNodeIds = []uint64{node.ID}
			require.NoError(t, db.Create(certModel).Error)

			remoteID, err := PushCertificateToNode(context.Background(), node, certModel)
			require.NoError(t, err)
			assert.Equal(t, uint64(9), remoteID)

			fake.mu.Lock()
			defer fake.mu.Unlock()
			require.Len(t, fake.requests, 2)
			var payload SyncCertificatePayload
			require.NoError(t, json.Unmarshal(fake.bodies[1], &payload))
			assert.Equal(t, certPath, payload.SSLCertificatePath)
			assert.Equal(t, keyPath, payload.SSLCertificateKeyPath)
		})
	}

	t.Run("remove", func(t *testing.T) {
		db := withDelegationDB(t)
		_, certPath, keyPath := writeControllerCertFiles(t, "example.com", certcrypto.EC256)
		fake, node := newFakeNode(t, db, func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.URL.Path == certSyncPathsEndpoint:
				http.NotFound(w, r)
			case r.Method == http.MethodDelete && r.URL.Path == certSyncEndpoint:
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"message":"ok"}`))
			default:
				http.NotFound(w, r)
			}
		})
		certModel := newSyncCertModel("example.com", certPath, keyPath)
		certModel.SyncNodeIds = []uint64{node.ID}
		require.NoError(t, db.Create(certModel).Error)

		require.NoError(t, RemoveCertificateFromNode(context.Background(), node, certModel))

		fake.mu.Lock()
		defer fake.mu.Unlock()
		require.Len(t, fake.requests, 2)
		var paths SyncPaths
		require.NoError(t, json.Unmarshal(fake.bodies[1], &paths))
		assert.Equal(t, certPath, paths.SSLCertificatePath)
		assert.Equal(t, keyPath, paths.SSLCertificateKeyPath)
	})

	t.Run("sync", func(t *testing.T) {
		db := withDelegationDB(t)
		_, certPath, keyPath := writeControllerCertFiles(t, "example.com", certcrypto.EC256)

		done := make(chan struct{})
		var once sync.Once
		finish := func() { once.Do(func() { close(done) }) }
		fake, node := newFakeNode(t, db, func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.URL.Path == certSyncPathsEndpoint:
				http.NotFound(w, r)
			case r.Method == http.MethodPut && r.URL.Path == certSyncEndpoint:
				writeCertSyncOKAnswer(w, 3)
				finish()
			default:
				http.NotFound(w, r)
			}
		})
		certModel := newSyncCertModel("example.com", certPath, keyPath)
		certModel.SyncNodeIds = []uint64{node.ID}
		require.NoError(t, db.Create(certModel).Error)

		require.NoError(t, SyncToRemoteServer(certModel))
		waitForClose(t, done)

		fake.mu.Lock()
		defer fake.mu.Unlock()
		require.Len(t, fake.requests, 2)
		var payload SyncCertificatePayload
		require.NoError(t, json.Unmarshal(fake.bodies[1], &payload))
		assert.Equal(t, certPath, payload.SSLCertificatePath)
		assert.Equal(t, keyPath, payload.SSLCertificateKeyPath)
	})
}

func TestCertificateSyncPathLookupTransportErrorSurfaces(t *testing.T) {
	t.Run("push", func(t *testing.T) {
		db := withDelegationDB(t)
		_, certPath, keyPath := writeControllerCertFiles(t, "example.com", certcrypto.EC256)
		fake, node := newFakeNode(t, db, func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.URL.Path == certSyncPathsEndpoint:
				hijackAndClose(w)
			case r.Method == http.MethodPut && r.URL.Path == certSyncEndpoint:
				writeCertSyncOKAnswer(w, 1)
			default:
				http.NotFound(w, r)
			}
		})
		certModel := newSyncCertModel("example.com", certPath, keyPath)
		certModel.SyncNodeIds = []uint64{node.ID}
		require.NoError(t, db.Create(certModel).Error)

		remoteID, err := PushCertificateToNode(context.Background(), node, certModel)
		require.Error(t, err)
		assert.Zero(t, remoteID)
		var requestErr *AgentRequestError
		require.ErrorAs(t, err, &requestErr)
		assert.Equal(t, http.StatusGatewayTimeout, requestErr.Status)
		assert.True(t, requestErr.Transport)

		fake.mu.Lock()
		defer fake.mu.Unlock()
		require.Len(t, fake.requests, 1, "a transport error must not fall back to the controller paths")
		assert.Equal(t, certSyncPathsEndpoint, fake.requests[0].URL.Path)
	})

	t.Run("remove", func(t *testing.T) {
		db := withDelegationDB(t)
		_, certPath, keyPath := writeControllerCertFiles(t, "example.com", certcrypto.EC256)
		fake, node := newFakeNode(t, db, func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.URL.Path == certSyncPathsEndpoint:
				hijackAndClose(w)
			case r.Method == http.MethodDelete && r.URL.Path == certSyncEndpoint:
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"message":"ok"}`))
			default:
				http.NotFound(w, r)
			}
		})
		certModel := newSyncCertModel("example.com", certPath, keyPath)
		certModel.SyncNodeIds = []uint64{node.ID}
		require.NoError(t, db.Create(certModel).Error)

		err := RemoveCertificateFromNode(context.Background(), node, certModel)
		require.Error(t, err)
		assert.Equal(t, int32(50073), cosyCode(t, err))

		fake.mu.Lock()
		defer fake.mu.Unlock()
		require.Len(t, fake.requests, 1, "a transport error must not fall back to the controller paths")
		assert.Equal(t, certSyncPathsEndpoint, fake.requests[0].URL.Path)
	})
}

func TestResolveNodeCertificatePayloadUsesNodePathsAndKeepsInput(t *testing.T) {
	t.Run("node paths", func(t *testing.T) {
		db := withDelegationDB(t)
		_, certPath, keyPath := writeControllerCertFiles(t, "win-test.local", certcrypto.EC256)
		fake, node := newFakeNode(t, db, func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost && r.URL.Path == certSyncPathsEndpoint {
				writeCertPathsAnswer(w, windowsCertPath, windowsKeyPath)
				return
			}
			http.NotFound(w, r)
		})
		payload := &SyncCertificatePayload{
			Name:                  "win-test.local",
			Domains:               []string{"win-test.local"},
			KeyType:               certcrypto.EC256,
			SSLCertificatePath:    certPath,
			SSLCertificateKeyPath: keyPath,
			SSLCertificate:        "controller cert",
			SSLCertificateKey:     "controller key",
		}
		client, err := nodeauth.NewUserHTTPClient(node, 0)
		require.NoError(t, err)

		resolved, err := ResolveNodeCertificatePayload(context.Background(), client, node, payload)
		require.NoError(t, err)
		require.NotNil(t, resolved)
		assert.Equal(t, windowsCertPath, resolved.SSLCertificatePath)
		assert.Equal(t, windowsKeyPath, resolved.SSLCertificateKeyPath)
		assert.Equal(t, "controller cert", resolved.SSLCertificate)
		assert.Equal(t, "controller key", resolved.SSLCertificateKey)
		assert.Equal(t, "win-test.local", resolved.Name)
		assert.Equal(t, certPath, payload.SSLCertificatePath, "the input payload must not be mutated")
		assert.Equal(t, keyPath, payload.SSLCertificateKeyPath)

		fake.mu.Lock()
		defer fake.mu.Unlock()
		require.Len(t, fake.requests, 1)
		assert.Equal(t, http.MethodPost, fake.requests[0].Method)
		assert.Equal(t, certSyncPathsEndpoint, fake.requests[0].URL.Path)
		assert.JSONEq(t, `{"name":"win-test.local","server_name":["win-test.local"],"key_type":"EC256"}`,
			string(fake.bodies[0]))
	})

	t.Run("fallback", func(t *testing.T) {
		db := withDelegationDB(t)
		_, certPath, keyPath := writeControllerCertFiles(t, "example.com", certcrypto.EC256)
		_, node := newFakeNode(t, db, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == certSyncPathsEndpoint {
				http.NotFound(w, r)
				return
			}
			http.NotFound(w, r)
		})
		payload := &SyncCertificatePayload{
			Name:                  "example.com",
			Domains:               []string{"example.com"},
			KeyType:               certcrypto.EC256,
			SSLCertificatePath:    certPath,
			SSLCertificateKeyPath: keyPath,
			SSLCertificate:        "controller cert",
			SSLCertificateKey:     "controller key",
		}
		client, err := nodeauth.NewUserHTTPClient(node, 0)
		require.NoError(t, err)

		resolved, err := ResolveNodeCertificatePayload(context.Background(), client, node, payload)
		require.NoError(t, err)
		require.NotNil(t, resolved)
		assert.Equal(t, certPath, resolved.SSLCertificatePath)
		assert.Equal(t, keyPath, resolved.SSLCertificateKeyPath)
		assert.Equal(t, "controller cert", resolved.SSLCertificate)
		assert.Equal(t, certPath, payload.SSLCertificatePath)
	})
}

func TestCertSyncStatusMatchesNodeSpecificPathsByName(t *testing.T) {
	db := withDelegationDB(t)
	_, certPath, keyPath := writeControllerCertFiles(t, "win-test.local", certcrypto.EC256)
	fake, node := newFakeNode(t, db, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != certSyncEndpoint {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(AgentCertRecords{Records: []AgentCertRecord{{
			ID:                    3,
			Name:                  "win-test.local",
			KeyType:               "EC256",
			SSLCertificatePath:    windowsCertPath,
			SSLCertificateKeyPath: windowsKeyPath,
			CertSHA256:            sha256Hex("controller cert"),
			KeySHA256:             sha256Hex("controller key"),
			CertExists:            true,
			KeyExists:             true,
		}}})
	})
	certModel := newSyncCertModel("win-test.local", certPath, keyPath)
	certModel.SyncNodeIds = []uint64{node.ID}
	require.NoError(t, db.Create(certModel).Error)

	status, err := CertificateSyncStatus(context.Background(), certModel, node)
	require.NoError(t, err)
	assert.Equal(t, CertSyncStateSynced, status.State)
	require.NotNil(t, status.Agent)
	assert.Equal(t, uint64(3), status.Agent.RecordID)
	assert.Equal(t, windowsCertPath, status.Agent.SSLCertificatePath)
	require.NotNil(t, status.Controller)
	assert.Equal(t, certPath, status.Controller.CertPath)
	assert.Equal(t, keyPath, status.Controller.KeyPath)
	_ = fake
}

func TestDelegatedCertificateSyncNeverAsksForNodePaths(t *testing.T) {
	t.Run("payload", func(t *testing.T) {
		db := withDelegationDB(t)
		confDir := withSyncConfDir(t, map[string]string{
			"ssl/nodes/1/example.com_EC256/fullchain.cer": "cert",
			"ssl/nodes/1/example.com_EC256/private.key":   "key",
		})
		fake, node := newFakeNode(t, db, nil)
		certModel := &model.Cert{
			Name:                        "example.com",
			Domains:                     []string{"example.com"},
			KeyType:                     certcrypto.EC256,
			SSLCertificatePath:          filepath.Join(confDir, "ssl/nodes/1/example.com_EC256/fullchain.cer"),
			SSLCertificateKeyPath:       filepath.Join(confDir, "ssl/nodes/1/example.com_EC256/private.key"),
			DelegatedNodeID:             node.ID,
			RemoteSSLCertificatePath:    "/srv/nginx/ssl/example.com/fullchain.cer",
			RemoteSSLCertificateKeyPath: "/srv/nginx/ssl/example.com/private.key",
		}
		require.NoError(t, db.Create(certModel).Error)

		payload, err := syncPayloadForNode(context.Background(), node, certModel)
		require.NoError(t, err)
		assert.Equal(t, "/srv/nginx/ssl/example.com/fullchain.cer", payload.SSLCertificatePath)
		assert.Equal(t, "/srv/nginx/ssl/example.com/private.key", payload.SSLCertificateKeyPath)
		assert.True(t, payload.Delegated)
		fake.mu.Lock()
		defer fake.mu.Unlock()
		assert.Empty(t, fake.requests, "a delegated certificate must not ask the node for paths")
	})

	t.Run("remove", func(t *testing.T) {
		db := withDelegationDB(t)
		confDir := withSyncConfDir(t, map[string]string{
			"ssl/nodes/1/example.com_EC256/fullchain.cer": "cert",
			"ssl/nodes/1/example.com_EC256/private.key":   "key",
		})
		fake, node := newFakeNode(t, db, func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodDelete && r.URL.Path == certSyncEndpoint {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"message":"ok"}`))
				return
			}
			http.NotFound(w, r)
		})
		certModel := &model.Cert{
			Name:                        "example.com",
			Domains:                     []string{"example.com"},
			KeyType:                     certcrypto.EC256,
			SSLCertificatePath:          filepath.Join(confDir, "ssl/nodes/1/example.com_EC256/fullchain.cer"),
			SSLCertificateKeyPath:       filepath.Join(confDir, "ssl/nodes/1/example.com_EC256/private.key"),
			DelegatedNodeID:             node.ID,
			RemoteSSLCertificatePath:    "/srv/nginx/ssl/example.com/fullchain.cer",
			RemoteSSLCertificateKeyPath: "/srv/nginx/ssl/example.com/private.key",
		}
		require.NoError(t, db.Create(certModel).Error)

		require.NoError(t, RemoveCertificateFromNode(context.Background(), node, certModel))

		fake.mu.Lock()
		defer fake.mu.Unlock()
		require.Len(t, fake.requests, 1)
		assert.Equal(t, http.MethodDelete, fake.requests[0].Method)
		var paths SyncPaths
		require.NoError(t, json.Unmarshal(fake.bodies[0], &paths))
		assert.Equal(t, certModel.RemoteSSLCertificatePath, paths.SSLCertificatePath)
		assert.Equal(t, certModel.RemoteSSLCertificateKeyPath, paths.SSLCertificateKeyPath)
	})
}
