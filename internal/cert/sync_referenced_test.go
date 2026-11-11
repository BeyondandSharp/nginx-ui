package cert

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/agentclient"
	"github.com/0xJacky/Nginx-UI/internal/modules/certstore/nodeapi"
	"github.com/0xJacky/Nginx-UI/internal/modules/nginxmanagement/nodesnapshot"
	"github.com/0xJacky/Nginx-UI/internal/testdb"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/settings"
	"github.com/go-acme/lego/v5/certcrypto"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func withSyncConfDir(t *testing.T, files map[string]string) string {
	t.Helper()

	originalConfigDir := settings.NginxSettings.ConfigDir
	t.Cleanup(func() {
		settings.NginxSettings.ConfigDir = originalConfigDir
	})

	confDir := t.TempDir()
	settings.NginxSettings.ConfigDir = confDir
	for relativePath, content := range files {
		path := filepath.Join(confDir, relativePath)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", path, err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
	}
	return confDir
}

// withSyncDB opens the controller database that holds the namespace and node
// configuration. The site, stream and certificate records come from the node
// seams instead; only the controller configuration tables are migrated here.
func withSyncDB(t *testing.T) *gorm.DB {
	t.Helper()

	originalModelDB := model.UseDB()
	db, err := gorm.Open(sqlite.Open(testdb.DSN(t)), &gorm.Config{})
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	if err = db.AutoMigrate(&model.Namespace{}, &model.Site{}, &model.Node{}); err != nil {
		t.Fatalf("migrate database: %v", err)
	}
	model.Use(db)
	t.Cleanup(func() {
		model.Use(originalModelDB)
	})
	return db
}

// stubCertificateLookup replaces the node-owned certificate record lookup for
// one test. A path without an entry reports nodeapi.ErrNotFound, which is the
// directory-name fallback.
func stubCertificateLookup(t *testing.T, records map[string]nodeapi.Certificate) {
	t.Helper()

	original := certificateRecordLookup
	certificateRecordLookup = func(path string) (nodeapi.Certificate, error) {
		record, ok := records[path]
		if !ok {
			return nodeapi.Certificate{}, fmt.Errorf("%w: ssl_certificate_path %q", nodeapi.ErrNotFound, path)
		}
		return record, nil
	}
	t.Cleanup(func() { certificateRecordLookup = original })
}

// stubCertificateLookupError makes the node certificate record lookup fail.
func stubCertificateLookupError(t *testing.T, err error) {
	t.Helper()

	original := certificateRecordLookup
	certificateRecordLookup = func(string) (nodeapi.Certificate, error) {
		return nodeapi.Certificate{}, err
	}
	t.Cleanup(func() { certificateRecordLookup = original })
}

// stubLocalNodeSnapshot replaces the local full core's node snapshot for one
// test. Production reads it through the nginx-management-node module; tests
// provide the records without a module host.
func stubLocalNodeSnapshot(t *testing.T, snapshot nodesnapshot.Snapshot) {
	t.Helper()

	original := localNodeSnapshot
	localNodeSnapshot = func() (nodesnapshot.Snapshot, error) {
		return snapshot, nil
	}
	t.Cleanup(func() { localNodeSnapshot = original })
}

// stubLocalNodeSnapshotError makes the local full core's node snapshot fail.
func stubLocalNodeSnapshotError(t *testing.T, err error) {
	t.Helper()

	original := localNodeSnapshot
	localNodeSnapshot = func() (nodesnapshot.Snapshot, error) {
		return nodesnapshot.Snapshot{}, err
	}
	t.Cleanup(func() { localNodeSnapshot = original })
}

// stubRuntimeNodeDependencies replaces the runtime-node seams for one test and
// resets the reference cache so the test observes its own node reads. snapshot
// and readFile receive the node or path the production pass would use, so no
// live agent is involved.
func stubRuntimeNodeDependencies(t *testing.T,
	nodes []*model.Node,
	snapshot func(node *model.Node) (nodesnapshot.Snapshot, error),
	readFile func(path string) (string, error),
) {
	t.Helper()

	originalDeps := runtimeNodeDependencies
	originalCache := runtimeReferenceCache

	deps := runtimeNodeDependencies
	deps.loadNodes = func() ([]*model.Node, error) {
		return nodes, nil
	}
	deps.newClient = func(*model.Node) (*agentclient.Client, error) {
		return nil, nil
	}
	deps.snapshot = func(_ context.Context, node *model.Node, _ *agentclient.Client) (nodesnapshot.Snapshot, error) {
		if snapshot == nil {
			return nodesnapshot.Snapshot{}, nil
		}
		return snapshot(node)
	}
	deps.readFile = func(_ context.Context, _ *agentclient.Client, path string) (string, error) {
		if readFile == nil {
			return "", nil
		}
		return readFile(path)
	}
	runtimeNodeDependencies = deps
	runtimeReferenceCache = newRuntimeNodeReferenceCache(runtimeReferenceCacheTTL, runtimeReferenceCacheMaxEntries)

	t.Cleanup(func() {
		runtimeNodeDependencies = originalDeps
		runtimeReferenceCache = originalCache
	})
}

// stubRuntimeNodeLoadError makes the runtime node enumeration fail for one
// test.
func stubRuntimeNodeLoadError(t *testing.T, err error) {
	t.Helper()

	originalDeps := runtimeNodeDependencies
	originalCache := runtimeReferenceCache

	deps := runtimeNodeDependencies
	deps.loadNodes = func() ([]*model.Node, error) {
		return nil, err
	}
	runtimeNodeDependencies = deps
	runtimeReferenceCache = newRuntimeNodeReferenceCache(runtimeReferenceCacheTTL, runtimeReferenceCacheMaxEntries)

	t.Cleanup(func() {
		runtimeNodeDependencies = originalDeps
		runtimeReferenceCache = originalCache
	})
}

// newRuntimeTestNode returns an enabled runtime node row for the reader tests.
func newRuntimeTestNode(id uint64, name string) *model.Node {
	return &model.Node{
		Model:   model.Model{ID: id},
		Name:    name,
		Kind:    model.NodeKindRuntime,
		Enabled: true,
	}
}

func TestReferencedSyncPayloadsCollectsLoadablePairs(t *testing.T) {
	withSyncDB(t)
	stubCertificateLookup(t, nil)
	confDir := withSyncConfDir(t, map[string]string{
		"ssl/example.com_EC256/fullchain.cer": "ec cert",
		"ssl/example.com_EC256/private.key":   "ec key",
		"ssl/example.com_2048/fullchain.cer":  "rsa cert",
		"ssl/example.com_2048/private.key":    "rsa key",
	})
	outside := t.TempDir()

	content := fmt.Sprintf(`server {
    listen 443 ssl;
    ssl_certificate "%[1]s/ssl/example.com_EC256/fullchain.cer";
    ssl_certificate_key "%[1]s/ssl/example.com_EC256/private.key";
    ssl_certificate ssl/example.com_2048/fullchain.cer;
    ssl_certificate_key ssl/example.com_2048/private.key;
    ssl_certificate $ssl_server_name.crt;
    ssl_certificate_key $ssl_server_name.key;
    ssl_certificate %[2]s/outside.cer;
    ssl_certificate_key %[2]s/outside.key;
    proxy_ssl_certificate %[1]s/ssl/upstream.cer;
}
server {
    listen 8443 ssl;
    ssl_certificate %[1]s/ssl/example.com_EC256/fullchain.cer;
    ssl_certificate_key %[1]s/ssl/example.com_EC256/private.key;
}
`, confDir, outside)

	payloads := ReferencedSyncPayloads(content)
	if len(payloads) != 2 {
		t.Fatalf("expected the two pairs below the conf dir once each, got %+v", payloads)
	}

	ec := payloads[0]
	if ec.SSLCertificatePath != filepath.Join(confDir, "ssl/example.com_EC256/fullchain.cer") ||
		ec.SSLCertificateKeyPath != filepath.Join(confDir, "ssl/example.com_EC256/private.key") ||
		ec.SSLCertificate != "ec cert" || ec.SSLCertificateKey != "ec key" || ec.Name != "example.com_EC256" {
		t.Fatalf("unexpected quoted pair: %+v", ec)
	}

	rsa := payloads[1]
	if rsa.SSLCertificatePath != filepath.Join(confDir, "ssl/example.com_2048/fullchain.cer") ||
		rsa.SSLCertificateKeyPath != filepath.Join(confDir, "ssl/example.com_2048/private.key") ||
		rsa.SSLCertificate != "rsa cert" || rsa.SSLCertificateKey != "rsa key" {
		t.Fatalf("relative pair must resolve against the conf dir: %+v", rsa)
	}
}

func TestReferencedSyncPayloadsUsesCertificateRecord(t *testing.T) {
	confDir := withSyncConfDir(t, map[string]string{
		"ssl/example.com_EC256/fullchain.cer": "cert",
		"ssl/example.com_EC256/private.key":   "key",
	})
	certPath := filepath.Join(confDir, "ssl/example.com_EC256/fullchain.cer")
	keyPath := filepath.Join(confDir, "ssl/example.com_EC256/private.key")
	stubCertificateLookup(t, map[string]nodeapi.Certificate{
		certPath: {
			Name:                  "example.com",
			SSLCertificatePath:    certPath,
			SSLCertificateKeyPath: keyPath,
			KeyType:               "P256",
		},
	})

	// The key directive is missing, so only the node record can pair the files.
	payloads := ReferencedSyncPayloads(fmt.Sprintf("server { ssl_certificate %s; }", certPath))
	if len(payloads) != 1 {
		t.Fatalf("expected one pair, got %+v", payloads)
	}
	if payloads[0].Name != "example.com" || payloads[0].SSLCertificateKeyPath != keyPath ||
		payloads[0].SSLCertificateKey != "key" {
		t.Fatalf("pair must come from the node certificate record: %+v", payloads[0])
	}
	if payloads[0].KeyType != certcrypto.EC256 {
		t.Fatalf("key type = %q, want the record key type %q", payloads[0].KeyType, certcrypto.EC256)
	}
}

func TestDescribeCertificatePairFallsBackWhenLookupFails(t *testing.T) {
	stubCertificateLookupError(t, errors.New("cert-store-node module is not available"))

	name, keyPath, keyType := describeCertificatePair("/etc/nginx/ssl/example.com/fullchain.cer")
	if name != "example.com" || keyPath != "" || keyType != "" {
		t.Fatalf("fallback pair = (%q, %q, %q), want the directory name and empty key fields",
			name, keyPath, keyType)
	}
}

func TestReferencedSyncPayloadsSkipsUnreadablePair(t *testing.T) {
	stubCertificateLookup(t, nil)
	confDir := withSyncConfDir(t, nil)

	content := fmt.Sprintf("server { ssl_certificate %[1]s/ssl/missing.cer; ssl_certificate_key %[1]s/ssl/missing.key; }", confDir)
	if payloads := ReferencedSyncPayloads(content); len(payloads) != 0 {
		t.Fatalf("a missing pair cannot be pushed, got %+v", payloads)
	}
}

func TestReferencingNodeIDsCollectsSitesAndStreamsLoadingTheCertificate(t *testing.T) {
	db := withSyncDB(t)
	confDir := withSyncConfDir(t, nil)
	certPath := filepath.Join(confDir, "ssl/example.com_EC256/fullchain.cer")
	loads := fmt.Sprintf("server { ssl_certificate %s; ssl_certificate_key %s; }",
		certPath, filepath.Join(confDir, "ssl/example.com_EC256/private.key"))

	files := map[string]string{
		"sites-available/direct":     loads,
		"sites-available/namespaced": loads,
		"sites-available/unrelated":  "server { listen 80; }",
		"sites-available/local-only": loads,
		"streams-available/tls":      loads,
	}
	for relativePath, content := range files {
		path := filepath.Join(confDir, relativePath)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatalf("write: %v", err)
		}
	}

	namespace := &model.Namespace{Name: "edge", SyncNodeIds: []uint64{3, 4}}
	if err := db.Create(namespace).Error; err != nil {
		t.Fatalf("create namespace: %v", err)
	}
	stubLocalNodeSnapshot(t, nodesnapshot.Snapshot{
		Sites: []nodesnapshot.Site{
			{ID: 1, Path: filepath.Join(confDir, "sites-available/direct"), SyncNodeIDs: []uint64{1, 2}},
			{ID: 2, Path: filepath.Join(confDir, "sites-available/namespaced"), NamespaceID: namespace.ID, SyncNodeIDs: []uint64{2}},
			{ID: 3, Path: filepath.Join(confDir, "sites-available/unrelated"), SyncNodeIDs: []uint64{9}},
			{ID: 4, Path: filepath.Join(confDir, "sites-available/local-only")},
			{ID: 5, Path: filepath.Join(confDir, "sites-available/missing"), SyncNodeIDs: []uint64{8}},
		},
		Streams: []nodesnapshot.Stream{
			{ID: 1, Path: filepath.Join(confDir, "streams-available/tls"), SyncNodeIDs: []uint64{5}},
		},
	})

	got := referencingNodeIDs(&model.Cert{SSLCertificatePath: certPath})
	slices.Sort(got)
	if want := []uint64{1, 2, 3, 4, 5}; !slices.Equal(got, want) {
		t.Fatalf("referencing nodes = %v, want %v", got, want)
	}
}

func TestReferencingNodeIDsReturnsNoIDsWhenSnapshotFails(t *testing.T) {
	db := withSyncDB(t)
	confDir := withSyncConfDir(t, nil)
	certPath := filepath.Join(confDir, "ssl/example.com_EC256/fullchain.cer")
	sitePath := filepath.Join(confDir, "sites-available/example")
	if err := os.MkdirAll(filepath.Dir(sitePath), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(sitePath,
		[]byte(fmt.Sprintf("server { ssl_certificate %s; }", certPath)), 0o644); err != nil {
		t.Fatalf("write site: %v", err)
	}
	// A controller site row must never be used as a fallback for the snapshot.
	if err := db.Create(&model.Site{Path: sitePath, SyncNodeIDs: []uint64{9}}).Error; err != nil {
		t.Fatalf("create site: %v", err)
	}
	stubLocalNodeSnapshotError(t, errors.New("cert-store-node module is not available"))

	if got := referencingNodeIDs(&model.Cert{SSLCertificatePath: certPath}); len(got) != 0 {
		t.Fatalf("referencing nodes = %v, want none when the node snapshot fails", got)
	}
}

func TestSyncToRemoteServerIgnoresOutsidePathWithoutExplicitNodes(t *testing.T) {
	withSyncDB(t)
	confDir := withSyncConfDir(t, nil)
	outside := t.TempDir()
	certPath := filepath.Join(outside, "fullchain.cer")
	keyPath := filepath.Join(outside, "private.key")

	sitePath := filepath.Join(confDir, "sites-available/example")
	if err := os.MkdirAll(filepath.Dir(sitePath), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(sitePath,
		[]byte(fmt.Sprintf("server { ssl_certificate %s; ssl_certificate_key %s; }", certPath, keyPath)), 0o644); err != nil {
		t.Fatalf("write site: %v", err)
	}
	stubLocalNodeSnapshot(t, nodesnapshot.Snapshot{
		Sites: []nodesnapshot.Site{{ID: 1, Path: sitePath, SyncNodeIDs: []uint64{1}}},
	})

	c := &model.Cert{SSLCertificatePath: certPath, SSLCertificateKeyPath: keyPath}
	if err := SyncToRemoteServer(c); err != nil {
		t.Fatalf("a certificate outside the conf dir is managed per node, got %v", err)
	}

	c.SyncNodeIds = []uint64{1}
	if err := SyncToRemoteServer(c); err == nil {
		t.Fatal("an explicit sync target for a certificate outside the conf dir must be reported")
	}
}

func TestContentMatchesFiles(t *testing.T) {
	confDir := withSyncConfDir(t, map[string]string{
		"ssl/example/fullchain.cer": "cert",
		"ssl/example/private.key":   "key",
	})
	content := &Content{
		SSLCertificatePath:    filepath.Join(confDir, "ssl/example/fullchain.cer"),
		SSLCertificateKeyPath: filepath.Join(confDir, "ssl/example/private.key"),
		SSLCertificate:        "cert",
		SSLCertificateKey:     "key",
	}
	if !content.MatchesFiles() {
		t.Fatal("identical files must match")
	}

	content.SSLCertificate = "renewed cert"
	if content.MatchesFiles() {
		t.Fatal("a renewed certificate must not match")
	}

	content.SSLCertificate = "cert"
	content.SSLCertificateKeyPath = filepath.Join(confDir, "ssl/example/missing.key")
	if content.MatchesFiles() {
		t.Fatal("a missing key must not match")
	}
}

func TestReferencedSyncPayloadsFollowsIncludes(t *testing.T) {
	stubCertificateLookup(t, nil)
	confDir := withSyncConfDir(t, map[string]string{
		"ssl/snippet.com/fullchain.cer": "snippet cert",
		"ssl/snippet.com/private.key":   "snippet key",
		"ssl/split.com/fullchain.cer":   "split cert",
		"ssl/split.com/private.key":     "split key",
		"ssl/glob.com/fullchain.cer":    "glob cert",
		"ssl/glob.com/private.key":      "glob key",
		// The snippet holds both directives.
		"snippets/tls.conf": "ssl_certificate ssl/snippet.com/fullchain.cer;\nssl_certificate_key ssl/snippet.com/private.key;\n",
		// The snippet holds the certificate, the site file holds the key.
		"snippets/cert-only.conf": "ssl_certificate ssl/split.com/fullchain.cer;\n",
		// Reached through a glob, with a cycle back to itself.
		"tls.d/glob.conf": "include tls.d/*.conf;\nssl_certificate ssl/glob.com/fullchain.cer;\nssl_certificate_key ssl/glob.com/private.key;\n",
	})

	content := `server {
    listen 443 ssl;
    include snippets/tls.conf;
}
server {
    listen 8443 ssl;
    include snippets/cert-only.conf;
    ssl_certificate_key ssl/split.com/private.key;
}
server {
    listen 9443 ssl;
    include tls.d/*.conf;
    include missing.d/*.conf;
    include snippets/missing.conf;
}
`
	payloads := ReferencedSyncPayloads(content)
	got := make([]string, 0, len(payloads))
	for _, payload := range payloads {
		got = append(got, payload.SSLCertificatePath+"|"+payload.SSLCertificateKeyPath+"|"+payload.SSLCertificateKey)
	}
	want := []string{
		filepath.Join(confDir, "ssl/snippet.com/fullchain.cer") + "|" + filepath.Join(confDir, "ssl/snippet.com/private.key") + "|snippet key",
		filepath.Join(confDir, "ssl/split.com/fullchain.cer") + "|" + filepath.Join(confDir, "ssl/split.com/private.key") + "|split key",
		filepath.Join(confDir, "ssl/glob.com/fullchain.cer") + "|" + filepath.Join(confDir, "ssl/glob.com/private.key") + "|glob key",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("payloads = %v, want %v", got, want)
	}
}

func TestClientCertificateAuthorityIsUsedButNeverSynced(t *testing.T) {
	stubCertificateLookup(t, nil)
	confDir := withSyncConfDir(t, map[string]string{
		"ssl/ca/ca.pem":      "ca cert",
		"ssl/ca/private.key": "ca key",
		"ssl/upstream.pem":   "upstream ca",
		"snippets/mtls.conf": "ssl_client_certificate ssl/ca/ca.pem;\nssl_verify_client on;\n",
	})
	caPath := filepath.Join(confDir, "ssl/ca/ca.pem")
	upstreamPath := filepath.Join(confDir, "ssl/upstream.pem")

	content := "server { listen 443 ssl; include snippets/mtls.conf; ssl_trusted_certificate ssl/upstream.pem; }"
	if payloads := ReferencedSyncPayloads(content); len(payloads) != 0 {
		t.Fatalf("a CA bundle must not be pushed with a private key, got %+v", payloads)
	}
	if paths := ConfiguredCertificatePaths(content); len(paths) != 0 {
		t.Fatalf("a CA bundle is not a served certificate, got %v", paths)
	}
	if loadsCertificate(content, caPath) {
		t.Fatal("renewals must not fan out to files that only trust the CA")
	}
	if got, want := UsedCertificatePaths(content), []string{caPath, upstreamPath}; !slices.Equal(got, want) {
		t.Fatalf("used certificate paths = %v, want %v", got, want)
	}
}

func TestReferencingNodeIDsIncludesRuntimeNodeLoadingTheCertificate(t *testing.T) {
	withSyncDB(t)
	confDir := withSyncConfDir(t, nil)
	certPath := filepath.Join(confDir, "ssl/runtime/fullchain.cer")
	sitePath := filepath.Join(confDir, "sites-available/runtime")
	streamPath := filepath.Join(confDir, "streams-available/unrelated")

	stubLocalNodeSnapshot(t, nodesnapshot.Snapshot{})
	stubRuntimeNodeDependencies(t, []*model.Node{newRuntimeTestNode(7, "edge")},
		func(*model.Node) (nodesnapshot.Snapshot, error) {
			return nodesnapshot.Snapshot{
				Sites:   []nodesnapshot.Site{{ID: 1, Path: sitePath}},
				Streams: []nodesnapshot.Stream{{ID: 1, Path: streamPath}},
			}, nil
		},
		func(path string) (string, error) {
			switch path {
			case sitePath:
				return fmt.Sprintf("server { ssl_certificate %s; }", certPath), nil
			case streamPath:
				return "server { listen 8080; }", nil
			default:
				t.Fatalf("unexpected runtime read %q", path)
				return "", nil
			}
		})

	got := referencingNodeIDs(&model.Cert{SSLCertificatePath: certPath})
	if want := []uint64{7}; !slices.Equal(got, want) {
		t.Fatalf("referencing nodes = %v, want %v", got, want)
	}
}

func TestReferencingNodeIDsExcludesRuntimeNodeWithoutReference(t *testing.T) {
	withSyncDB(t)
	confDir := withSyncConfDir(t, nil)
	certPath := filepath.Join(confDir, "ssl/runtime/fullchain.cer")
	sitePath := filepath.Join(confDir, "sites-available/other")

	stubLocalNodeSnapshot(t, nodesnapshot.Snapshot{})
	stubRuntimeNodeDependencies(t, []*model.Node{newRuntimeTestNode(7, "edge")},
		func(*model.Node) (nodesnapshot.Snapshot, error) {
			return nodesnapshot.Snapshot{Sites: []nodesnapshot.Site{{ID: 1, Path: sitePath}}}, nil
		},
		func(string) (string, error) {
			return "server { listen 80; }", nil
		})

	if got := referencingNodeIDs(&model.Cert{SSLCertificatePath: certPath}); len(got) != 0 {
		t.Fatalf("referencing nodes = %v, want none for a node without the certificate", got)
	}
}

func TestReferencingNodeIDsSkipsRuntimeNodeOnSnapshotFailure(t *testing.T) {
	withSyncDB(t)
	confDir := withSyncConfDir(t, nil)
	certPath := filepath.Join(confDir, "ssl/runtime/fullchain.cer")

	stubLocalNodeSnapshot(t, nodesnapshot.Snapshot{})
	stubRuntimeNodeDependencies(t, []*model.Node{newRuntimeTestNode(7, "offline")},
		func(*model.Node) (nodesnapshot.Snapshot, error) {
			return nodesnapshot.Snapshot{}, errors.New("nginx-management-node module is not available")
		},
		nil)

	if got := referencingNodeIDs(&model.Cert{SSLCertificatePath: certPath}); len(got) != 0 {
		t.Fatalf("referencing nodes = %v, want none when the node snapshot fails", got)
	}
}

func TestReferencingNodeIDsSkipsRuntimeNodeWithUnreadableFile(t *testing.T) {
	withSyncDB(t)
	confDir := withSyncConfDir(t, nil)
	certPath := filepath.Join(confDir, "ssl/runtime/fullchain.cer")
	referencingPath := filepath.Join(confDir, "sites-available/referencing")
	unreadablePath := filepath.Join(confDir, "sites-available/unreadable")

	stubLocalNodeSnapshot(t, nodesnapshot.Snapshot{})
	stubRuntimeNodeDependencies(t, []*model.Node{newRuntimeTestNode(7, "edge")},
		func(*model.Node) (nodesnapshot.Snapshot, error) {
			return nodesnapshot.Snapshot{Sites: []nodesnapshot.Site{
				{ID: 1, Path: referencingPath},
				{ID: 2, Path: unreadablePath},
			}}, nil
		},
		func(path string) (string, error) {
			if path == unreadablePath {
				return "", errors.New("permission denied")
			}
			return fmt.Sprintf("server { ssl_certificate %s; }", certPath), nil
		})

	// The node view is incomplete, so a partially read node never becomes a
	// reference.
	if got := referencingNodeIDs(&model.Cert{SSLCertificatePath: certPath}); len(got) != 0 {
		t.Fatalf("referencing nodes = %v, want none when a node file is unreadable", got)
	}
}

func TestReferencingNodeIDsKeepsLocalReferencesWhenRuntimeNodesFail(t *testing.T) {
	withSyncDB(t)
	confDir := withSyncConfDir(t, nil)
	certPath := filepath.Join(confDir, "ssl/local/fullchain.cer")
	sitePath := filepath.Join(confDir, "sites-available/local")
	if err := os.MkdirAll(filepath.Dir(sitePath), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(sitePath,
		[]byte(fmt.Sprintf("server { ssl_certificate %s; }", certPath)), 0o644); err != nil {
		t.Fatalf("write site: %v", err)
	}

	stubLocalNodeSnapshot(t, nodesnapshot.Snapshot{
		Sites: []nodesnapshot.Site{{ID: 1, Path: sitePath, SyncNodeIDs: []uint64{1, 2}}},
	})
	stubRuntimeNodeLoadError(t, errors.New("controller database is unavailable"))

	got := referencingNodeIDs(&model.Cert{SSLCertificatePath: certPath})
	slices.Sort(got)
	if want := []uint64{1, 2}; !slices.Equal(got, want) {
		t.Fatalf("referencing nodes = %v, want the local references %v", got, want)
	}
}

func TestReferencingNodeIDsMergesLocalAndRuntimeNodesAndDedupes(t *testing.T) {
	db := withSyncDB(t)
	confDir := withSyncConfDir(t, nil)
	certPath := filepath.Join(confDir, "ssl/merged/fullchain.cer")

	directPath := filepath.Join(confDir, "sites-available/direct")
	namespacedPath := filepath.Join(confDir, "sites-available/namespaced")
	for _, path := range []string{directPath, namespacedPath} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(path,
			[]byte(fmt.Sprintf("server { ssl_certificate %s; }", certPath)), 0o644); err != nil {
			t.Fatalf("write site: %v", err)
		}
	}

	namespace := &model.Namespace{Name: "edge", SyncNodeIds: []uint64{4}}
	if err := db.Create(namespace).Error; err != nil {
		t.Fatalf("create namespace: %v", err)
	}
	stubLocalNodeSnapshot(t, nodesnapshot.Snapshot{
		Sites: []nodesnapshot.Site{
			{ID: 1, Path: directPath, SyncNodeIDs: []uint64{2}},
			{ID: 2, Path: namespacedPath, NamespaceID: namespace.ID, SyncNodeIDs: []uint64{3}},
		},
	})

	referencingPath := filepath.Join(confDir, "sites-available/runtime-referencing")
	unrelatedPath := filepath.Join(confDir, "sites-available/runtime-unrelated")
	stubRuntimeNodeDependencies(t,
		[]*model.Node{
			newRuntimeTestNode(2, "duplicate"),
			newRuntimeTestNode(7, "edge"),
			newRuntimeTestNode(8, "unrelated"),
		},
		func(node *model.Node) (nodesnapshot.Snapshot, error) {
			path := referencingPath
			if node.ID == 8 {
				path = unrelatedPath
			}
			return nodesnapshot.Snapshot{Sites: []nodesnapshot.Site{{ID: 1, Path: path}}}, nil
		},
		func(path string) (string, error) {
			if path == unrelatedPath {
				return "server { listen 80; }", nil
			}
			return fmt.Sprintf("server { ssl_certificate %s; }", certPath), nil
		})

	got := referencingNodeIDs(&model.Cert{SSLCertificatePath: certPath})
	slices.Sort(got)
	if want := []uint64{2, 3, 4, 7}; !slices.Equal(got, want) {
		t.Fatalf("referencing nodes = %v, want the merged and deduped set %v", got, want)
	}
}

func TestReferencingNodeIDsNeverFallsBackToControllerSiteRows(t *testing.T) {
	db := withSyncDB(t)
	confDir := withSyncConfDir(t, nil)
	certPath := filepath.Join(confDir, "ssl/local/fullchain.cer")
	controllerSitePath := filepath.Join(confDir, "sites-available/controller")
	if err := os.MkdirAll(filepath.Dir(controllerSitePath), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(controllerSitePath,
		[]byte(fmt.Sprintf("server { ssl_certificate %s; }", certPath)), 0o644); err != nil {
		t.Fatalf("write site: %v", err)
	}
	controllerSite := &model.Site{Path: controllerSitePath, SyncNodeIDs: []uint64{9}}
	if err := db.Create(controllerSite).Error; err != nil {
		t.Fatalf("create controller site: %v", err)
	}
	node := newRuntimeTestNode(7, "edge")
	if err := db.Create(node).Error; err != nil {
		t.Fatalf("create node: %v", err)
	}

	stubLocalNodeSnapshotError(t, errors.New("local nginx-management-node module is not available"))
	stubRuntimeNodeDependencies(t, []*model.Node{node},
		func(*model.Node) (nodesnapshot.Snapshot, error) {
			return nodesnapshot.Snapshot{Sites: []nodesnapshot.Site{{ID: 1, Path: filepath.Join(confDir, "sites-available/other")}}}, nil
		},
		func(string) (string, error) {
			return "server { listen 80; }", nil
		})

	if got := referencingNodeIDs(&model.Cert{SSLCertificatePath: certPath}); len(got) != 0 {
		t.Fatalf("referencing nodes = %v, want none: the reader never reads controller site rows", got)
	}

	// The reader is read-only for the controller database.
	var siteCount int64
	if err := db.Model(&model.Site{}).Count(&siteCount).Error; err != nil {
		t.Fatalf("count sites: %v", err)
	}
	if siteCount != 1 {
		t.Fatalf("controller site rows = %d, want 1 (the reader must not write rows)", siteCount)
	}
	var storedSite model.Site
	if err := db.First(&storedSite, controllerSite.ID).Error; err != nil {
		t.Fatalf("read controller site: %v", err)
	}
	if !slices.Equal(storedSite.SyncNodeIDs, []uint64{9}) || storedSite.Path != controllerSitePath {
		t.Fatalf("controller site changed: %+v", storedSite)
	}
	var storedNode model.Node
	if err := db.First(&storedNode, node.ID).Error; err != nil {
		t.Fatalf("read node: %v", err)
	}
	if !storedNode.Enabled || storedNode.Kind != model.NodeKindRuntime {
		t.Fatalf("node row changed: %+v", storedNode)
	}
}

func TestReferencingNodeIDsCachesRuntimeNodeReads(t *testing.T) {
	withSyncDB(t)
	confDir := withSyncConfDir(t, nil)
	certPath := filepath.Join(confDir, "ssl/cached/fullchain.cer")
	sitePath := filepath.Join(confDir, "sites-available/cached")

	stubLocalNodeSnapshot(t, nodesnapshot.Snapshot{})
	snapshotCalls, readCalls := 0, 0
	stubRuntimeNodeDependencies(t, []*model.Node{newRuntimeTestNode(7, "edge")},
		func(*model.Node) (nodesnapshot.Snapshot, error) {
			snapshotCalls++
			return nodesnapshot.Snapshot{Sites: []nodesnapshot.Site{{ID: 1, Path: sitePath}}}, nil
		},
		func(string) (string, error) {
			readCalls++
			return fmt.Sprintf("server { ssl_certificate %s; }", certPath), nil
		})

	for i := 0; i < 3; i++ {
		if got := referencingNodeIDs(&model.Cert{SSLCertificatePath: certPath}); !slices.Equal(got, []uint64{7}) {
			t.Fatalf("call %d referencing nodes = %v, want [7]", i, got)
		}
	}
	if snapshotCalls != 1 || readCalls != 1 {
		t.Fatalf("snapshot calls = %d, read calls = %d, want the node read once inside the TTL",
			snapshotCalls, readCalls)
	}

	// An entry that is already expired is read again on the next sweep.
	runtimeReferenceCache = newRuntimeNodeReferenceCache(0, runtimeReferenceCacheMaxEntries)
	if got := referencingNodeIDs(&model.Cert{SSLCertificatePath: certPath}); !slices.Equal(got, []uint64{7}) {
		t.Fatalf("referencing nodes after the TTL = %v, want [7]", got)
	}
	if snapshotCalls != 2 || readCalls != 2 {
		t.Fatalf("snapshot calls = %d, read calls = %d, want a re-read after the TTL",
			snapshotCalls, readCalls)
	}
}

func TestRuntimeNodeReferenceCacheExpiresEntries(t *testing.T) {
	now := time.Now()
	cache := newRuntimeNodeReferenceCache(time.Minute, 8)
	cache.now = func() time.Time { return now }

	cache.set(1, map[string]struct{}{"/cert": {}})
	if _, ok := cache.get(1); !ok {
		t.Fatal("a fresh entry must be returned")
	}

	now = now.Add(time.Minute)
	if _, ok := cache.get(1); ok {
		t.Fatal("an expired entry must not be returned")
	}

	disabled := newRuntimeNodeReferenceCache(time.Minute, 0)
	disabled.set(1, map[string]struct{}{"/cert": {}})
	if _, ok := disabled.get(1); ok {
		t.Fatal("a cache with no capacity must not store entries")
	}
}

func TestRuntimeNodeReferenceCacheIsBounded(t *testing.T) {
	cache := newRuntimeNodeReferenceCache(time.Minute, 2)
	for id := uint64(1); id <= 3; id++ {
		cache.set(id, map[string]struct{}{"/cert": {}})
	}
	cache.mu.Lock()
	size := len(cache.entries)
	cache.mu.Unlock()
	if size != 2 {
		t.Fatalf("cache entries = %d, want the capacity 2", size)
	}

	// Expired entries are dropped before a live one is evicted.
	expiring := newRuntimeNodeReferenceCache(0, 2)
	expiring.set(1, map[string]struct{}{"/cert": {}})
	expiring.set(2, map[string]struct{}{"/cert": {}})
	expiring.set(3, map[string]struct{}{"/cert": {}})
	expiring.mu.Lock()
	_, hasThree := expiring.entries[3]
	size = len(expiring.entries)
	expiring.mu.Unlock()
	if size != 1 || !hasThree {
		t.Fatalf("cache entries = %d, want only the new entry after dropping the expired ones", size)
	}
}

func TestRuntimeNodeReferenceCacheIsConcurrencySafe(t *testing.T) {
	cache := newRuntimeNodeReferenceCache(time.Minute, 4)

	var wg sync.WaitGroup
	for worker := 0; worker < 8; worker++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := 0; i < 100; i++ {
				nodeID := uint64(worker%3 + 1)
				cache.set(nodeID, map[string]struct{}{"/cert": {}})
				cache.get(nodeID)
			}
		}(worker)
	}
	wg.Wait()
}
