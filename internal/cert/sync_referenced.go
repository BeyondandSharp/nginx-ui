package cert

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/agentclient"
	"github.com/0xJacky/Nginx-UI/internal/config"
	"github.com/0xJacky/Nginx-UI/internal/helper"
	"github.com/0xJacky/Nginx-UI/internal/modules/certstore/nodeapi"
	"github.com/0xJacky/Nginx-UI/internal/modules/nginxmanagement/nodesnapshot"
	"github.com/0xJacky/Nginx-UI/internal/nginx"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/go-acme/lego/v5/certcrypto"
	"github.com/samber/lo"
	"github.com/uozi-tech/cosy/logger"
)

// ReferencedSyncPayloads returns the certificate pairs a site or stream file
// loads through ssl_certificate and ssl_certificate_key, including the ones
// its included files load, read from disk and
// ready for the /api/cert_sync endpoint of a node. A node rejects the file in
// its Nginx test until these pairs exist there, so they are pushed first.
//
// Pairs that cannot travel through that endpoint are left out: paths built
// from variables, "data:" or "engine:" values, paths outside the Nginx
// configuration directory and files that cannot be read.
func ReferencedSyncPayloads(content string) []*SyncCertificatePayload {
	directives := scanCertificateDirectives(content)
	certPaths, keyPaths := directives.certPaths, directives.keyPaths
	if len(certPaths) == 0 {
		return nil
	}

	confPath := nginx.GetConfPath()
	seen := map[string]bool{}
	var payloads []*SyncCertificatePayload
	for i, certPath := range certPaths {
		if certPath == "" || seen[certPath] {
			continue
		}
		seen[certPath] = true

		name, keyPath, keyType := describeCertificatePair(certPath)
		if keyPath == "" {
			// Nginx pairs the directives in order, so without a record the key
			// at the same position belongs to this certificate.
			if i >= len(keyPaths) {
				continue
			}
			keyPath = keyPaths[i]
		}

		if !syncablePath(certPath, confPath) || !syncablePath(keyPath, confPath) {
			logger.Debugf("Skipping certificate sync for a path outside the Nginx conf dir: cert=%q key=%q",
				certPath, keyPath)
			continue
		}

		payload, err := newSyncPayload(name, certPath, keyPath, keyType)
		if err != nil {
			logger.Warnf("Skipping certificate sync for an unreadable pair: cert=%q key=%q error=%v",
				certPath, keyPath, err)
			continue
		}
		payloads = append(payloads, payload)
	}

	return payloads
}

// certificateRecordLookup reads the node-owned certificate record configured
// for one certificate file path. nodeapi.GetByPath on the local full core is
// the production implementation; tests replace the variable with a fake so the
// reader can run without a node module host.
var certificateRecordLookup = func(certPath string) (nodeapi.Certificate, error) {
	node, client := nodeapi.LocalNode()
	return nodeapi.GetByPath(context.Background(), node, client, certPath)
}

// localNodeSnapshot reads the node-owned site and stream records of the local
// full core. nodesnapshot.Default().Snapshot is the production implementation;
// tests replace the variable with a fake. The controller never reads its own
// site or stream tables here.
var localNodeSnapshot = func() (nodesnapshot.Snapshot, error) {
	node, client := nodesnapshot.LocalNode()
	return nodesnapshot.Default().Snapshot(context.Background(), node, client)
}

// runtimeNodeDependencies are the seams of the runtime-node certificate
// reference pass. Production values enumerate the enabled runtime nodes and
// talk to each node through an agent client; tests replace them so the reader
// runs without a live agent.
var runtimeNodeDependencies = struct {
	loadNodes func() ([]*model.Node, error)
	newClient func(node *model.Node) (*agentclient.Client, error)
	snapshot  func(ctx context.Context, node *model.Node, client *agentclient.Client) (nodesnapshot.Snapshot, error)
	readFile  func(ctx context.Context, client *agentclient.Client, path string) (string, error)
}{
	loadNodes: loadEnabledRuntimeNodes,
	newClient: agentclient.New,
	snapshot: func(ctx context.Context, node *model.Node, client *agentclient.Client) (nodesnapshot.Snapshot, error) {
		return nodesnapshot.Default().Snapshot(ctx, node, client)
	},
	readFile: readRuntimeNodeFile,
}

// readRuntimeNodeFile reads one site or stream file through the agent file
// primitive, which the agent allowlists to its nginx layout. The controller
// never reads the node filesystem directly.
func readRuntimeNodeFile(ctx context.Context, client *agentclient.Client, path string) (string, error) {
	payload, err := client.ReadNodeFile(ctx, path)
	if err != nil {
		return "", err
	}
	if payload.Encoding == "base64" {
		decoded, err := base64.StdEncoding.DecodeString(payload.Content)
		if err != nil {
			return "", fmt.Errorf("decode node file %q: %w", path, err)
		}
		return string(decoded), nil
	}
	return payload.Content, nil
}

const (
	// runtimeReferenceCacheTTL bounds how stale a runtime node's certificate
	// references may be. A renewal sweep asks for many certificates, so the
	// node files are read once per TTL instead of once per certificate.
	runtimeReferenceCacheTTL = 30 * time.Second
	// runtimeReferenceCacheMaxEntries bounds the cache so a large fleet cannot
	// grow it without limit.
	runtimeReferenceCacheMaxEntries = 1024
	// runtimeNodeReferenceTimeout bounds the reads of one node during a sweep.
	runtimeNodeReferenceTimeout = 2 * time.Minute
)

// runtimeNodeReferenceEntry is the cached certificate reference set of one
// node.
type runtimeNodeReferenceEntry struct {
	paths   map[string]struct{}
	expires time.Time
}

// runtimeNodeReferenceCache caches, per runtime node, the certificate files its
// site and stream configuration loads. It is safe for concurrent use and
// bounded: expired entries are dropped first, and a live entry is evicted when
// the cache is still full.
type runtimeNodeReferenceCache struct {
	ttl     time.Duration
	max     int
	now     func() time.Time
	mu      sync.Mutex
	entries map[uint64]runtimeNodeReferenceEntry
}

func newRuntimeNodeReferenceCache(ttl time.Duration, max int) *runtimeNodeReferenceCache {
	return &runtimeNodeReferenceCache{
		ttl:     ttl,
		max:     max,
		now:     time.Now,
		entries: make(map[uint64]runtimeNodeReferenceEntry),
	}
}

// runtimeReferenceCache is the process-wide cache of the runtime-node pass. It
// is a variable so a test can replace it with a fresh or short-lived cache.
var runtimeReferenceCache = newRuntimeNodeReferenceCache(runtimeReferenceCacheTTL, runtimeReferenceCacheMaxEntries)

// get returns the cached reference set of a node. A max of zero disables the
// cache, and an expired entry is dropped on the way out.
func (c *runtimeNodeReferenceCache) get(nodeID uint64) (map[string]struct{}, bool) {
	if c == nil {
		return nil, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	entry, ok := c.entries[nodeID]
	if !ok {
		return nil, false
	}
	if !c.now().Before(entry.expires) {
		delete(c.entries, nodeID)
		return nil, false
	}
	return entry.paths, true
}

func (c *runtimeNodeReferenceCache) set(nodeID uint64, paths map[string]struct{}) {
	if c == nil || c.max <= 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	if _, ok := c.entries[nodeID]; !ok && len(c.entries) >= c.max {
		c.evictLocked()
	}
	c.entries[nodeID] = runtimeNodeReferenceEntry{paths: paths, expires: c.now().Add(c.ttl)}
}

// evictLocked removes expired entries first, then one live entry when the cache
// is still full. An evicted node is rebuilt on its next sweep, so strict LRU
// bookkeeping is not worth the extra lock time.
func (c *runtimeNodeReferenceCache) evictLocked() {
	now := c.now()
	for nodeID, entry := range c.entries {
		if !now.Before(entry.expires) {
			delete(c.entries, nodeID)
		}
	}
	if len(c.entries) < c.max {
		return
	}
	for nodeID := range c.entries {
		delete(c.entries, nodeID)
		return
	}
}

// describeCertificatePair returns the name, key path and key type recorded for
// the certificate file. The record is owned by the node certificate store;
// without one the name falls back to the directory holding the file and the key
// path is empty, so the caller pairs the key directive at the same position.
func describeCertificatePair(certPath string) (name, keyPath string, keyType certcrypto.KeyType) {
	name = filepath.Base(filepath.Dir(certPath))

	record, err := certificateRecordLookup(certPath)
	if err != nil {
		// A missing record is the normal fallback; any other failure is worth a
		// log line but must not break the sync.
		if !errors.Is(err, nodeapi.ErrNotFound) {
			logger.Warnf("Reading the certificate record of %q from the node certificate store failed: %v", certPath, err)
		}
		return
	}
	if record.Name != "" {
		name = record.Name
	}

	return name, record.SSLCertificateKeyPath, helper.GetKeyType(certcrypto.KeyType(record.KeyType))
}

// certificateDirectives holds the files a configuration loads through its
// certificate directives, with included files spliced in where they are
// included, so a certificate in a snippet still pairs with a key next to the
// include. Paths are resolved against the Nginx configuration directory like
// Nginx resolves them.
type certificateDirectives struct {
	// certPaths and keyPaths follow ssl_certificate and ssl_certificate_key in
	// directive order, so equal positions belong together.
	certPaths []string
	keyPaths  []string
	// caPaths are the CA bundles of ssl_client_certificate and
	// ssl_trusted_certificate.
	caPaths []string
}

func scanCertificateDirectives(content string) certificateDirectives {
	var certValues, keyValues, caValues []string
	config.VisitStatementsWithIncludes("", []byte(content), func(statement []string, _ int) {
		if len(statement) != 2 {
			return
		}
		switch strings.ToLower(statement[0]) {
		case "ssl_certificate":
			certValues = append(certValues, statement[1])
		case "ssl_certificate_key":
			keyValues = append(keyValues, statement[1])
		case "ssl_client_certificate", "ssl_trusted_certificate":
			caValues = append(caValues, statement[1])
		}
	})

	return certificateDirectives{
		certPaths: resolveDirectivePaths(certValues),
		keyPaths:  resolveDirectivePaths(keyValues),
		caPaths:   resolveDirectivePaths(caValues),
	}
}

func resolveDirectivePaths(values []string) []string {
	paths := make([]string, 0, len(values))
	for _, value := range values {
		value = trimQuotes(strings.TrimSpace(value))
		// Keep the position so certificate and key directives stay paired.
		if value == "" || strings.Contains(value, "$") ||
			strings.HasPrefix(value, "data:") || strings.HasPrefix(value, "engine:") {
			paths = append(paths, "")
			continue
		}
		if !filepath.IsAbs(value) {
			value = filepath.Join(nginx.GetConfPath(), value)
		}
		paths = append(paths, filepath.Clean(value))
	}
	return paths
}

func trimQuotes(value string) string {
	if len(value) >= 2 && ((value[0] == '"' && value[len(value)-1] == '"') ||
		(value[0] == '\'' && value[len(value)-1] == '\'')) {
		return value[1 : len(value)-1]
	}
	return value
}

func syncablePath(path, confPath string) bool {
	return path != "" && helper.IsUnderDirectory(path, confPath)
}

// ConfiguredCertificatePaths returns the certificate files a configuration
// loads through ssl_certificate, resolved like Nginx resolves them. Values
// that are not plain files, such as variables or "data:" values, are left out.
func ConfiguredCertificatePaths(content string) []string {
	return lo.Uniq(lo.Compact(scanCertificateDirectives(content).certPaths))
}

// UsedCertificatePaths returns every certificate file a configuration loads:
// the server certificates of ssl_certificate and the CA bundles of
// ssl_client_certificate and ssl_trusted_certificate. It answers which files
// use a certificate; renewal and sync stay on ConfiguredCertificatePaths, since
// a CA bundle is never served with its private key.
func UsedCertificatePaths(content string) []string {
	directives := scanCertificateDirectives(content)
	return lo.Uniq(lo.Compact(append(directives.certPaths, directives.caPaths...)))
}

// loadsCertificate reports whether a configuration loads the certificate file.
func loadsCertificate(content, certPath string) bool {
	return lo.Contains(ConfiguredCertificatePaths(content), filepath.Clean(certPath))
}

// referencingNodeIDs returns the sync nodes of every site and stream that
// loads the certificate, including the nodes inherited from its namespace,
// plus every enabled runtime node whose own site or stream files load it.
// Those nodes serve the certificate, so they need every renewal even when the
// certificate record itself has no sync nodes configured.
//
// The site and stream records of the local full core come from its node
// snapshot, and the records of a runtime node come from that node. A local
// snapshot failure is logged and yields no local ids, and a runtime node that
// cannot be inspected is logged and skipped; the reader never falls back to
// the controller site or stream tables.
func referencingNodeIDs(c *model.Cert) []uint64 {
	if c == nil || c.SSLCertificatePath == "" {
		return nil
	}

	snapshot, err := localNodeSnapshot()
	if err != nil {
		// The runtime nodes below are read independently, so a failed local
		// snapshot loses only the local full core's references.
		logger.Errorf("Loading the local node site and stream snapshot for certificate sync failed: %v", err)
		snapshot = nodesnapshot.Snapshot{}
	}

	type syncedFile struct {
		path    string
		nodeIDs []uint64
	}
	namespaces := namespaceSyncNodeIDs()
	files := make([]syncedFile, 0, len(snapshot.Sites)+len(snapshot.Streams))
	for _, site := range snapshot.Sites {
		files = append(files, syncedFile{
			path:    site.Path,
			nodeIDs: effectiveSyncNodeIDs(site.SyncNodeIDs, namespaces[site.NamespaceID]),
		})
	}
	for _, stream := range snapshot.Streams {
		files = append(files, syncedFile{
			path:    stream.Path,
			nodeIDs: effectiveSyncNodeIDs(stream.SyncNodeIDs, namespaces[stream.NamespaceID]),
		})
	}

	var nodeIDs []uint64
	for _, file := range files {
		if len(file.nodeIDs) == 0 {
			continue
		}
		content, err := nginx.ReadFile(file.path)
		if err != nil {
			continue
		}
		if loadsCertificate(string(content), c.SSLCertificatePath) {
			nodeIDs = append(nodeIDs, file.nodeIDs...)
		}
	}

	nodeIDs = append(nodeIDs, runtimeReferencingNodeIDs(c.SSLCertificatePath)...)
	return lo.Uniq(nodeIDs)
}

// runtimeReferencingNodeIDs returns the enabled runtime nodes whose site or
// stream files load the certificate. A node that cannot be inspected is logged
// and skipped: an unreachable node is never treated as a reference, and the
// reader never falls back to the controller site or stream tables.
func runtimeReferencingNodeIDs(certPath string) []uint64 {
	nodes, err := runtimeNodeDependencies.loadNodes()
	if err != nil {
		logger.Errorf("Loading runtime nodes for certificate sync failed: %v", err)
		return nil
	}

	var nodeIDs []uint64
	for _, node := range nodes {
		if node == nil || node.ID == 0 {
			continue
		}
		paths, err := runtimeNodeCertificatePaths(node)
		if err != nil {
			logger.Warnf("Skipping certificate references of runtime node %q: %v", node.Name, err)
			continue
		}
		if _, ok := paths[filepath.Clean(certPath)]; ok {
			nodeIDs = append(nodeIDs, node.ID)
		}
	}
	return nodeIDs
}

// runtimeNodeCertificatePaths returns the certificate files the site and stream
// records of a runtime node load, resolved like Nginx resolves them. The result
// is cached for the cache TTL. A file that cannot be read makes the node view
// incomplete, so it is reported instead of silently dropping a reference.
func runtimeNodeCertificatePaths(node *model.Node) (map[string]struct{}, error) {
	if paths, ok := runtimeReferenceCache.get(node.ID); ok {
		return paths, nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), runtimeNodeReferenceTimeout)
	defer cancel()

	client, err := runtimeNodeDependencies.newClient(node)
	if err != nil {
		return nil, fmt.Errorf("create agent client: %w", err)
	}
	snapshot, err := runtimeNodeDependencies.snapshot(ctx, node, client)
	if err != nil {
		return nil, fmt.Errorf("read site and stream snapshot: %w", err)
	}

	paths := make(map[string]struct{})
	for _, path := range runtimeSnapshotFilePaths(snapshot) {
		content, err := runtimeNodeDependencies.readFile(ctx, client, path)
		if err != nil {
			return nil, fmt.Errorf("read %q: %w", path, err)
		}
		for _, certPath := range ConfiguredCertificatePaths(content) {
			paths[certPath] = struct{}{}
		}
	}

	runtimeReferenceCache.set(node.ID, paths)
	return paths, nil
}

// runtimeSnapshotFilePaths returns the site and stream file paths of a runtime
// node snapshot without duplicates.
func runtimeSnapshotFilePaths(snapshot nodesnapshot.Snapshot) []string {
	paths := make([]string, 0, len(snapshot.Sites)+len(snapshot.Streams))
	for _, site := range snapshot.Sites {
		paths = append(paths, site.Path)
	}
	for _, stream := range snapshot.Streams {
		paths = append(paths, stream.Path)
	}
	return lo.Uniq(lo.Compact(paths))
}

// namespaceSyncNodeIDs returns the sync node ids of the controller namespaces
// keyed by namespace id. Namespace membership is controller-owned
// configuration, so the namespace rows stay on the controller database; only
// the site and stream records they are attached to come from the node snapshot.
func namespaceSyncNodeIDs() map[uint64][]uint64 {
	db := model.UseDB()
	if db == nil {
		return nil
	}
	var namespaces []*model.Namespace
	if err := db.Find(&namespaces).Error; err != nil {
		logger.Errorf("Loading namespaces for certificate sync failed: %v", err)
		return nil
	}
	byID := make(map[uint64][]uint64, len(namespaces))
	for _, namespace := range namespaces {
		if namespace != nil {
			byID[namespace.ID] = namespace.SyncNodeIds
		}
	}
	return byID
}

func effectiveSyncNodeIDs(own []uint64, namespaceNodeIDs []uint64) []uint64 {
	nodeIDs := append([]uint64{}, own...)
	nodeIDs = append(nodeIDs, namespaceNodeIDs...)
	return nodeIDs
}
