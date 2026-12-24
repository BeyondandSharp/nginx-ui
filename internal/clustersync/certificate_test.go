package clustersync

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/cert"
	"github.com/0xJacky/Nginx-UI/internal/nodeauth"
	"github.com/0xJacky/Nginx-UI/internal/testdb"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/query"
	"github.com/0xJacky/Nginx-UI/settings"
	"github.com/go-acme/lego/v5/certcrypto"
	"github.com/go-resty/resty/v2"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func withSiteDB(t *testing.T) *gorm.DB {
	t.Helper()

	originalQueryDB := query.Q.UnderlyingDB()
	originalModelDB := model.UseDB()
	db, err := gorm.Open(sqlite.Open(testdb.DSN(t)), &gorm.Config{})
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	if err = db.AutoMigrate(&model.Namespace{}, &model.Site{}, &model.Cert{}, &model.Node{}); err != nil {
		t.Fatalf("migrate database: %v", err)
	}
	model.Use(db)
	query.SetDefault(db)
	t.Cleanup(func() {
		model.Use(originalModelDB)
		if originalQueryDB != nil {
			query.SetDefault(originalQueryDB)
		}
	})
	return db
}

func TestBuildItemsPushesLoadedCertificatesBeforeSites(t *testing.T) {
	db := withSiteDB(t)
	confDir := withConfDir(t, map[string]string{
		"nginx.conf":                          "events {}\n",
		"ssl/example.com_EC256/fullchain.cer": "cert",
		"ssl/example.com_EC256/private.key":   "key",
	})
	certPath := filepath.Join(confDir, "ssl/example.com_EC256/fullchain.cer")
	keyPath := filepath.Join(confDir, "ssl/example.com_EC256/private.key")
	siteContent := fmt.Sprintf("server { listen 443 ssl; ssl_certificate %[1]s/ssl/example.com_EC256/fullchain.cer; ssl_certificate_key %[1]s/ssl/example.com_EC256/private.key; }\n", confDir)
	writeTestFile(t, filepath.Join(confDir, "sites-available", "example"), siteContent)

	namespace := &model.Namespace{Name: "edge", PostSyncAction: model.PostSyncActionReloadNginx}
	if err := db.Create(namespace).Error; err != nil {
		t.Fatalf("create namespace: %v", err)
	}
	if err := db.Create(&model.Site{
		Path:        filepath.Join(confDir, "sites-available", "example"),
		NamespaceID: namespace.ID,
	}).Error; err != nil {
		t.Fatalf("create site: %v", err)
	}

	items, err := buildItems(Scope{Sites: true, Overwrite: true}, namespace)
	if err != nil {
		t.Fatalf("build items: %v", err)
	}
	if len(items) != 3 || items[0].kind != KindCertificate || !items[0].blocking {
		t.Fatalf("expected a blocking certificate push first, got %+v", items)
	}

	var mutex sync.Mutex
	var requests []string
	var received cert.SyncCertificatePayload
	var lookup cert.SyncPathsRequest
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mutex.Lock()
		defer mutex.Unlock()

		requests = append(requests, r.Method+" "+r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/cert_sync/paths":
			if err := json.NewDecoder(r.Body).Decode(&lookup); err != nil {
				t.Errorf("decode paths request: %v", err)
			}
			_ = json.NewEncoder(w).Encode(cert.SyncPaths{
				SSLCertificatePath:    certPath,
				SSLCertificateKeyPath: keyPath,
			})
		case "/api/cert_sync":
			if err := json.NewDecoder(r.Body).Decode(&received); err != nil {
				t.Errorf("decode certificate: %v", err)
			}
			_, _ = w.Write([]byte(`{"written":1,"failures":[]}`))
		default:
			_, _ = w.Write([]byte(`{"written":1,"failures":[]}`))
		}
	}))
	defer server.Close()

	client := resty.New()
	client.SetBaseURL(server.URL)
	summary := run(context.Background(), []nodeRef{{id: 1, name: "remote", client: client}}, items)
	if summary.Failed != 0 {
		t.Fatalf("sync failed: %+v", summary)
	}

	mutex.Lock()
	defer mutex.Unlock()
	if len(requests) < 2 || requests[0] != "POST /api/cert_sync/paths" || requests[1] != "PUT /api/cert_sync" {
		t.Fatalf("the certificate must reach the node before the site, got %v", requests)
	}
	if lookup.Name == "" {
		t.Fatalf("the certificate paths request must name the certificate, got %+v", lookup)
	}
	if received.SSLCertificate != "cert" || received.SSLCertificateKey != "key" ||
		received.SSLCertificatePath != certPath || received.SSLCertificateKeyPath != keyPath {
		t.Fatalf("unexpected certificate payload: %+v", received)
	}
}

func TestCertificateItemFailureBlocksSites(t *testing.T) {
	certItem, ok := certificateItem([]*cert.SyncCertificatePayload{{
		Name:                  "example.com",
		SSLCertificatePath:    "/etc/nginx/ssl/example/fullchain.cer",
		SSLCertificateKeyPath: "/etc/nginx/ssl/example/private.key",
	}})
	if !ok {
		t.Fatal("expected a certificate item")
	}

	var mutex sync.Mutex
	var requests []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mutex.Lock()
		requests = append(requests, r.URL.Path)
		mutex.Unlock()
		switch r.URL.Path {
		case "/api/cert_sync/paths":
			http.NotFound(w, r)
			return
		case "/api/cert_sync":
			http.Error(w, "disk full", http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	client := resty.New()
	client.SetBaseURL(server.URL)
	items := []item{certItem, siteItem("example", "server {}", "", model.PostSyncActionReloadNginx, true, true)}
	summary := run(context.Background(), []nodeRef{{id: 1, name: "remote", client: client}}, items)
	if summary.Failed != 2 {
		t.Fatalf("a failed certificate must fail the site that loads it, got %+v", summary)
	}

	mutex.Lock()
	defer mutex.Unlock()
	for _, path := range requests {
		if path == "/api/sites/example" {
			t.Fatalf("the site must not be pushed without its certificate, got %v", requests)
		}
	}
}

func TestCertificateItemSkipsEmptySet(t *testing.T) {
	if _, ok := certificateItem(nil); ok {
		t.Fatal("no certificate means no item")
	}
}

func certSyncItemForTest(t *testing.T, payload *cert.SyncCertificatePayload) item {
	t.Helper()
	certItem, ok := certificateItem([]*cert.SyncCertificatePayload{payload})
	if !ok {
		t.Fatal("expected a certificate item")
	}
	return certItem
}

func TestCertificateItemUsesNodeCertificatePaths(t *testing.T) {
	const (
		windowsCertPath = `C:\nginx\conf\ssl\win-test.local_EC256\fullchain.cer`
		windowsKeyPath  = `C:\nginx\conf\ssl\win-test.local_EC256\private.key`
	)
	payload := &cert.SyncCertificatePayload{
		Name:                  "win-test.local",
		Domains:               []string{"win-test.local"},
		KeyType:               certcrypto.EC256,
		SSLCertificatePath:    "/etc/nginx/ssl/win-test.local_EC256/fullchain.cer",
		SSLCertificateKeyPath: "/etc/nginx/ssl/win-test.local_EC256/private.key",
		SSLCertificate:        "cert",
		SSLCertificateKey:     "key",
	}
	originalCertPath := payload.SSLCertificatePath
	originalKeyPath := payload.SSLCertificateKeyPath
	certItem := certSyncItemForTest(t, payload)

	var mutex sync.Mutex
	var requests []string
	var lookup cert.SyncPathsRequest
	var received cert.SyncCertificatePayload
	var rawBody []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mutex.Lock()
		defer mutex.Unlock()
		requests = append(requests, r.Method+" "+r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/cert_sync/paths":
			if r.Method != http.MethodPost {
				t.Errorf("paths lookup must use POST, got %s", r.Method)
			}
			if err := json.NewDecoder(r.Body).Decode(&lookup); err != nil {
				t.Errorf("decode paths request: %v", err)
			}
			_ = json.NewEncoder(w).Encode(cert.SyncPaths{
				SSLCertificatePath:    windowsCertPath,
				SSLCertificateKeyPath: windowsKeyPath,
			})
		case "/api/cert_sync":
			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Errorf("read certificate body: %v", err)
			}
			rawBody = body
			if err := json.Unmarshal(body, &received); err != nil {
				t.Errorf("decode certificate payload: %v", err)
			}
			_, _ = w.Write([]byte(`{"message":"ok","id":3}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client := resty.New()
	client.SetBaseURL(server.URL)
	summary := run(context.Background(), []nodeRef{{id: 1, name: "windows", client: client}}, []item{certItem})
	if summary.Failed != 0 {
		t.Fatalf("sync failed: %+v", summary)
	}

	mutex.Lock()
	defer mutex.Unlock()
	if len(requests) != 2 || requests[0] != "POST /api/cert_sync/paths" || requests[1] != "PUT /api/cert_sync" {
		t.Fatalf("unexpected request order: %v", requests)
	}
	if lookup.Name != "win-test.local" || len(lookup.ServerName) != 1 ||
		lookup.ServerName[0] != "win-test.local" || lookup.KeyType != certcrypto.EC256 {
		t.Fatalf("unexpected paths request: %+v", lookup)
	}
	if received.SSLCertificatePath != windowsCertPath || received.SSLCertificateKeyPath != windowsKeyPath {
		t.Fatalf("the node paths must be used, got %+v", received)
	}
	if received.Name != payload.Name || received.SSLCertificate != "cert" ||
		received.SSLCertificateKey != "key" || received.Delegated {
		t.Fatalf("unexpected certificate payload: %+v", received)
	}
	if bytes.Contains(rawBody, []byte(`"domains"`)) {
		t.Fatalf("domains must not travel in the certificate sync body: %s", rawBody)
	}
	if payload.SSLCertificatePath != originalCertPath || payload.SSLCertificateKeyPath != originalKeyPath {
		t.Fatalf("the shared payload must not be mutated: %+v", payload)
	}
}

func TestCertificateItemKeepsControllerPathsWhenPathsEndpointIsMissing(t *testing.T) {
	for _, status := range []int{
		http.StatusNotFound,
		http.StatusMethodNotAllowed,
		http.StatusNotAcceptable,
		http.StatusNotImplemented,
	} {
		t.Run(fmt.Sprintf("%d", status), func(t *testing.T) {
			payload := &cert.SyncCertificatePayload{
				Name:                  "example.com",
				Domains:               []string{"example.com"},
				KeyType:               certcrypto.EC256,
				SSLCertificatePath:    "/etc/nginx/ssl/example.com_EC256/fullchain.cer",
				SSLCertificateKeyPath: "/etc/nginx/ssl/example.com_EC256/private.key",
				SSLCertificate:        "cert",
				SSLCertificateKey:     "key",
			}
			certItem := certSyncItemForTest(t, payload)

			var mutex sync.Mutex
			var requests []string
			var received cert.SyncCertificatePayload
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mutex.Lock()
				defer mutex.Unlock()
				requests = append(requests, r.Method+" "+r.URL.Path)
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/api/cert_sync/paths":
					w.WriteHeader(status)
					_, _ = w.Write([]byte(`{"message":"unsupported"}`))
				case "/api/cert_sync":
					_ = json.NewDecoder(r.Body).Decode(&received)
					_, _ = w.Write([]byte(`{"message":"ok","id":2}`))
				default:
					http.NotFound(w, r)
				}
			}))
			defer server.Close()

			client := resty.New()
			client.SetBaseURL(server.URL)
			summary := run(context.Background(), []nodeRef{{id: 1, name: "legacy", client: client}}, []item{certItem})
			if summary.Failed != 0 {
				t.Fatalf("fallback push failed: %+v", summary)
			}

			mutex.Lock()
			defer mutex.Unlock()
			if len(requests) != 2 || requests[0] != "POST /api/cert_sync/paths" || requests[1] != "PUT /api/cert_sync" {
				t.Fatalf("unexpected requests: %v", requests)
			}
			if received.SSLCertificatePath != payload.SSLCertificatePath ||
				received.SSLCertificateKeyPath != payload.SSLCertificateKeyPath {
				t.Fatalf("controller paths must be kept: %+v", received)
			}
		})
	}
}

func TestCertificateItemFailsWhenPathLookupTransportFails(t *testing.T) {
	payload := &cert.SyncCertificatePayload{
		Name:                  "example.com",
		Domains:               []string{"example.com"},
		KeyType:               certcrypto.EC256,
		SSLCertificatePath:    "/etc/nginx/ssl/example.com_EC256/fullchain.cer",
		SSLCertificateKeyPath: "/etc/nginx/ssl/example.com_EC256/private.key",
		SSLCertificate:        "cert",
		SSLCertificateKey:     "key",
	}
	certItem := certSyncItemForTest(t, payload)

	var mutex sync.Mutex
	var requests []string
	var putCalled bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mutex.Lock()
		defer mutex.Unlock()
		requests = append(requests, r.Method+" "+r.URL.Path)
		switch r.URL.Path {
		case "/api/cert_sync/paths":
			if hijacker, ok := w.(http.Hijacker); ok {
				if conn, _, err := hijacker.Hijack(); err == nil {
					_ = conn.Close()
				}
			}
		case "/api/cert_sync":
			putCalled = true
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"message":"ok","id":1}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client := resty.New()
	client.SetBaseURL(server.URL)
	summary := run(context.Background(), []nodeRef{{id: 1, name: "offline-paths", client: client}}, []item{certItem})
	if summary.Failed != 1 {
		t.Fatalf("a lookup transport error must fail the certificate push, got %+v", summary)
	}

	mutex.Lock()
	defer mutex.Unlock()
	if putCalled {
		t.Fatal("the controller paths must not be pushed after a transport error")
	}
	if len(requests) != 1 || requests[0] != "POST /api/cert_sync/paths" {
		t.Fatalf("unexpected requests: %v", requests)
	}
}

func TestPushCertificatesToNodesUsesEachNodeCertificatePaths(t *testing.T) {
	db := withSiteDB(t)
	originalSecret := settings.CryptoSettings.Secret
	originalInstanceID := settings.NodeSettings.InstanceID
	settings.CryptoSettings.Secret = "clustersync-cert-path-root"
	settings.NodeSettings.InstanceID = "44444444-4444-4444-8444-444444444444"
	t.Cleanup(func() {
		settings.CryptoSettings.Secret = originalSecret
		settings.NodeSettings.InstanceID = originalInstanceID
	})

	const (
		windowsCertPath = `C:\nginx\conf\ssl\win-test.local_EC256\fullchain.cer`
		windowsKeyPath  = `C:\nginx\conf\ssl\win-test.local_EC256\private.key`
	)
	confDir := withConfDir(t, map[string]string{
		"nginx.conf":                             "events {}\n",
		"ssl/win-test.local_EC256/fullchain.cer": "controller cert",
		"ssl/win-test.local_EC256/private.key":   "controller key",
	})
	certPath := filepath.Join(confDir, "ssl/win-test.local_EC256/fullchain.cer")
	keyPath := filepath.Join(confDir, "ssl/win-test.local_EC256/private.key")
	if err := db.Create(&model.Cert{
		Name:                  "win-test.local",
		Domains:               []string{"win-test.local"},
		KeyType:               certcrypto.EC256,
		SSLCertificatePath:    certPath,
		SSLCertificateKeyPath: keyPath,
	}).Error; err != nil {
		t.Fatalf("create cert: %v", err)
	}

	var mutex sync.Mutex
	var requests []string
	var lookup cert.SyncPathsRequest
	var received cert.SyncCertificatePayload
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mutex.Lock()
		defer mutex.Unlock()
		requests = append(requests, r.Method+" "+r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/cert_sync/paths":
			_ = json.NewDecoder(r.Body).Decode(&lookup)
			_ = json.NewEncoder(w).Encode(cert.SyncPaths{
				SSLCertificatePath:    windowsCertPath,
				SSLCertificateKeyPath: windowsKeyPath,
			})
		case "/api/cert_sync":
			_ = json.NewDecoder(r.Body).Decode(&received)
			_, _ = w.Write([]byte(`{"message":"ok","id":4}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	node := &model.Node{
		Name:       "windows-edge",
		URL:        server.URL,
		AuthMethod: model.NodeAuthMethodLegacy,
		Enabled:    true,
	}
	if err := db.Create(node).Error; err != nil {
		t.Fatalf("create node: %v", err)
	}
	encrypted, err := nodeauth.EncryptPrivateCredential(nodeauth.LegacyCredentialPurpose(node.ID), []byte("node-secret"))
	if err != nil {
		t.Fatalf("encrypt node secret: %v", err)
	}
	if err = db.Model(node).Update("encrypted_legacy_secret", encrypted).Error; err != nil {
		t.Fatalf("save node secret: %v", err)
	}

	content := fmt.Sprintf("server { listen 443 ssl; ssl_certificate %s; ssl_certificate_key %s; }", certPath, keyPath)
	PushCertificatesToNodes(content, []*model.Node{node})

	mutex.Lock()
	defer mutex.Unlock()
	if len(requests) != 2 || requests[0] != "POST /api/cert_sync/paths" ||
		requests[1] != "PUT /api/cert_sync" {
		t.Fatalf("unexpected requests: %v", requests)
	}
	if lookup.Name != "win-test.local" || len(lookup.ServerName) != 1 ||
		lookup.ServerName[0] != "win-test.local" || lookup.KeyType != certcrypto.EC256 {
		t.Fatalf("unexpected paths request: %+v", lookup)
	}
	if received.SSLCertificatePath != windowsCertPath || received.SSLCertificateKeyPath != windowsKeyPath {
		t.Fatalf("the node paths must be used: %+v", received)
	}
	if received.SSLCertificate != "controller cert" || received.SSLCertificateKey != "controller key" {
		t.Fatalf("unexpected certificate payload: %+v", received)
	}
}

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", path, err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}
