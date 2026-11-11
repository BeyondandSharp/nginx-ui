package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// protocolFixture is a temporary node data root and nginx configuration tree.
type protocolFixture struct {
	base     string
	dbRoot   string
	nginxDir string
	env      map[string]string
}

func newProtocolFixture(t *testing.T) *protocolFixture {
	t.Helper()
	base := t.TempDir()
	nginxDir := filepath.Join(base, "nginx")
	for _, sub := range []string{
		"sites-available", "sites-enabled", "streams-available", "streams-enabled",
		"snippets", "conf.d", "nginx-ui/access",
	} {
		require.NoError(t, os.MkdirAll(filepath.Join(nginxDir, sub), 0o755))
	}
	writeFile := func(name, content string) {
		t.Helper()
		require.NoError(t, os.WriteFile(filepath.Join(nginxDir, name), []byte(content), 0o644))
	}
	writeFile("sites-available/example.com", "server {\n    listen 80;\n    server_name example.com;\n}\n")
	writeFile("streams-available/app.conf", "server {\n    listen 9000;\n    proxy_pass 127.0.0.1:8080;\n}\n")
	writeFile("snippets/example.conf", "# example snippet\n")
	writeFile("conf.d/upstream-node.conf", "upstream node_backend {\n    server 127.0.0.1:8080;\n}\n")
	writeFile("nginx.conf", "events {}\nhttp {\n    include conf.d/*.conf;\n}\n")
	for link, target := range map[string]string{
		"sites-enabled/example.com": "../sites-available/example.com",
		"streams-enabled/app.conf":  "../streams-available/app.conf",
	} {
		require.NoError(t, os.Symlink(target, filepath.Join(nginxDir, link)))
	}
	// The optional NGINX_UI_* overrides are read from the process environment.
	t.Setenv("NGINX_UI_NGINX_TEST_CONFIG_CMD", "true")
	t.Setenv("NGINX_UI_NGINX_RELOAD_CMD", "true")
	t.Setenv("NGINX_UI_NGINX_RESTART_CMD", "true")
	t.Setenv(envWorker, "0")

	dbRoot := filepath.Join(base, "node-db")
	env := map[string]string{
		"NGINX_CONF_PATH":         filepath.Join(nginxDir, "nginx.conf"),
		"NGINX_CONFIG_DIR":        nginxDir,
		"NGINX_SITES_AVAILABLE":   filepath.Join(nginxDir, "sites-available"),
		"NGINX_SITES_ENABLED":     filepath.Join(nginxDir, "sites-enabled"),
		"NGINX_STREAMS_AVAILABLE": filepath.Join(nginxDir, "streams-available"),
		"NGINX_STREAMS_ENABLED":   filepath.Join(nginxDir, "streams-enabled"),
		"NGINX_PID_PATH":          filepath.Join(base, "nginx.pid"),
		"NGINX_SBIN_PATH":         "/usr/sbin/nginx",
		"NGINX_LOG_DIRS":          filepath.Join(base, "logs"),
		"NGINX_UI_NODE_DB_ROOT":   dbRoot,
	}
	return &protocolFixture{base: base, dbRoot: dbRoot, nginxDir: nginxDir, env: env}
}

func (f *protocolFixture) getenv(key string) string {
	return f.env[key]
}

func (f *protocolFixture) workerGetenv(key string) string {
	return f.env[key]
}

// requestLine renders one JSON-lines request.
func requestLine(t *testing.T, action string, params map[string]any) string {
	t.Helper()
	encoded, err := json.Marshal(map[string]any{"action": action, "params": params})
	require.NoError(t, err)
	return string(encoded)
}

// seedParams is the db.seed payload. It includes certificate material that the
// module must never store.
func seedParams() map[string]any {
	return map[string]any{
		"node_key": "7",
		"namespaces": []map[string]any{{
			"id":   5,
			"name": "production",
		}},
		"sites": []map[string]any{{
			"path":         "example.com",
			"description":  "seeded site",
			"namespace_id": 5,
		}},
		"streams": []map[string]any{{
			"path":         "app.conf",
			"namespace_id": 5,
		}},
		"access_lists": []map[string]any{{
			"name": "Node ACL",
			"slug": "node-acl",
		}},
		"upstream_configs": []map[string]any{{
			"socket":  "127.0.0.1:8080",
			"enabled": true,
		}},
		"certificates": []map[string]any{{
			"name":          "example.com",
			"filename":      "example.com",
			"domains":       []string{"example.com"},
			"key_type":      "RSA2048",
			"status":        "success",
			"issue_node_id": 7,
			"resource": map[string]any{
				"private_key": "-----BEGIN PRIVATE KEY-----node-secret-marker-----END PRIVATE KEY-----",
			},
		}},
	}
}

// runProtocol serves the given request lines and decodes the responses.
func runProtocol(t *testing.T, getenv func(string) string, requests ...string) []map[string]any {
	t.Helper()
	stdout := &bytes.Buffer{}
	input := strings.Join(requests, "\n") + "\n"
	require.NoError(t, run(strings.NewReader(input), stdout, getenv))
	decoder := json.NewDecoder(stdout)
	responses := make([]map[string]any, 0, len(requests))
	for decoder.More() {
		var response map[string]any
		require.NoError(t, decoder.Decode(&response))
		responses = append(responses, response)
	}
	return responses
}

func TestProtocolHTTPServesNodeSites(t *testing.T) {
	fixture := newProtocolFixture(t)
	line := requestLine(t, "http", map[string]any{
		"method":   "GET",
		"path":     "/api/sites",
		"node_key": "7",
	})
	responses := runProtocol(t, fixture.getenv, line)
	require.Len(t, responses, 1)
	response := responses[0]
	require.Equal(t, true, response["ok"], response)
	require.EqualValues(t, 200, response["status"])
	require.Equal(t, "application/json; charset=utf-8", response["content_type"])
	require.Equal(t, true, response["base64"])
	require.Contains(t, response, "headers")

	body, err := base64.StdEncoding.DecodeString(response["body"].(string))
	require.NoError(t, err)
	require.Contains(t, string(body), "example.com")
}

func TestProtocolHTTPPreservesHandlerErrors(t *testing.T) {
	fixture := newProtocolFixture(t)
	line := requestLine(t, "http", map[string]any{
		"method":   "POST",
		"path":     "/api/ingresses",
		"node_key": "7",
	})
	responses := runProtocol(t, fixture.getenv, line)
	require.Len(t, responses, 1)
	require.Equal(t, true, responses[0]["ok"])
	require.EqualValues(t, 404, responses[0]["status"])
}

func TestProtocolSeedAndStatus(t *testing.T) {
	fixture := newProtocolFixture(t)
	seed := requestLine(t, "db.seed", seedParams())

	responses := runProtocol(t, fixture.getenv, seed)
	require.Len(t, responses, 1)
	require.Equal(t, true, responses[0]["ok"], responses[0])
	require.EqualValues(t, 6, responses[0]["created"])
	require.EqualValues(t, 0, responses[0]["skipped"])

	// A second seed run against the same root is idempotent.
	responses = runProtocol(t, fixture.getenv, seed)
	require.Equal(t, true, responses[0]["ok"], responses[0])
	require.EqualValues(t, 0, responses[0]["created"])
	require.EqualValues(t, 6, responses[0]["skipped"])

	statusLine := requestLine(t, "db.status", map[string]any{"node_key": "7"})
	responses = runProtocol(t, fixture.getenv, statusLine)
	status := responses[0]
	require.Equal(t, true, status["ok"], status)
	require.Equal(t, "7", status["node_key"])
	require.Equal(t, "nginx-management-node.v1", status["schema_version"])
	require.Equal(t, "-rw-------", status["mode"])
	require.Contains(t, status["path"], filepath.Join("7", "nginx-management.db"))
	counts := status["counts"].(map[string]any)
	require.EqualValues(t, 1, counts["sites"])
	require.EqualValues(t, 1, counts["certificates"])
}

func TestProtocolSeedNeverWritesCertificateMaterial(t *testing.T) {
	fixture := newProtocolFixture(t)
	seed := requestLine(t, "db.seed", seedParams())
	responses := runProtocol(t, fixture.getenv, seed)
	require.Equal(t, true, responses[0]["ok"], responses[0])

	dbDir := filepath.Join(fixture.dbRoot, "7")
	entries, err := os.ReadDir(dbDir)
	require.NoError(t, err)
	require.NotEmpty(t, entries)
	for _, entry := range entries {
		content, err := os.ReadFile(filepath.Join(dbDir, entry.Name()))
		require.NoError(t, err)
		require.NotContains(t, string(content), "node-secret-marker", "file %s", entry.Name())
	}
}

func TestProtocolWorkerMode(t *testing.T) {
	fixture := newProtocolFixture(t)
	fixture.env[envWorker] = "1"
	seed := requestLine(t, "db.seed", seedParams())
	status := requestLine(t, "db.status", map[string]any{"node_key": "7"})
	responses := runProtocol(t, fixture.workerGetenv, seed, status)
	require.Len(t, responses, 2)
	require.Equal(t, true, responses[0]["ok"], responses[0])
	require.Equal(t, true, responses[1]["ok"], responses[1])
	require.Equal(t, "7", responses[1]["node_key"])
}

func TestProtocolOneShotServesOneRequest(t *testing.T) {
	fixture := newProtocolFixture(t)
	seed := requestLine(t, "db.seed", seedParams())
	status := requestLine(t, "db.status", map[string]any{"node_key": "7"})
	responses := runProtocol(t, fixture.getenv, seed, status)
	require.Len(t, responses, 1)
	require.Equal(t, true, responses[0]["ok"], responses[0])
}

func TestProtocolWorkerBindsOneNodeKey(t *testing.T) {
	fixture := newProtocolFixture(t)
	fixture.env[envWorker] = "1"
	first := requestLine(t, "db.status", map[string]any{"node_key": "7"})
	second := requestLine(t, "db.status", map[string]any{"node_key": "8"})
	responses := runProtocol(t, fixture.workerGetenv, first, second)
	require.Len(t, responses, 2)
	require.Equal(t, true, responses[0]["ok"], responses[0])
	require.Equal(t, false, responses[1]["ok"], responses[1])
	require.Contains(t, responses[1]["error"], "bound to node key")
}

func TestProtocolReset(t *testing.T) {
	fixture := newProtocolFixture(t)
	seed := requestLine(t, "db.seed", seedParams())
	require.True(t, runProtocol(t, fixture.getenv, seed)[0]["ok"].(bool))

	reset := requestLine(t, "db.reset", map[string]any{"node_key": "7"})
	responses := runProtocol(t, fixture.getenv, reset)
	require.Equal(t, true, responses[0]["ok"], responses[0])
	require.EqualValues(t, 1, responses[0]["counts"].(map[string]any)["sites"])

	status := requestLine(t, "db.status", map[string]any{"node_key": "7"})
	responses = runProtocol(t, fixture.getenv, status)
	counts := responses[0]["counts"].(map[string]any)
	for kind, count := range counts {
		require.EqualValues(t, 0, count, "count %s", kind)
	}
}

func TestProtocolUnknownAction(t *testing.T) {
	fixture := newProtocolFixture(t)
	responses := runProtocol(t, fixture.getenv, requestLine(t, "nope", nil))
	require.Len(t, responses, 1)
	require.Equal(t, false, responses[0]["ok"])
	require.Contains(t, responses[0]["error"], "unsupported action")
}

func TestProtocolInvalidJSON(t *testing.T) {
	fixture := newProtocolFixture(t)
	responses := runProtocol(t, fixture.getenv, "this is not json")
	require.Len(t, responses, 1)
	require.Equal(t, false, responses[0]["ok"])
	require.Contains(t, responses[0]["error"], "invalid request")
}

func TestProtocolRejectsUnsafeNodeKey(t *testing.T) {
	fixture := newProtocolFixture(t)
	line := requestLine(t, "db.status", map[string]any{"node_key": "../outside"})
	responses := runProtocol(t, fixture.getenv, line)
	require.Len(t, responses, 1)
	require.Equal(t, false, responses[0]["ok"])
	require.Contains(t, responses[0]["error"], "invalid node key")
	require.NoDirExists(t, filepath.Join(fixture.base, "outside"))
}

// The site-row actions carry the ingress apply's row writes over the
// protocol: upsert creates the row, get reads it, delete removes it only for
// its owner, and a missing row reports the stable not-found code.
func TestProtocolSiteRowActions(t *testing.T) {
	fixture := newProtocolFixture(t)
	fixture.env[envWorker] = "1"
	const path = "sites-available/ingress-demo"

	upsert := requestLine(t, "sites.upsert", map[string]any{
		"node_key":     "7",
		"path":         path,
		"namespace_id": 5,
		"managed_by":   "ingress:demo",
	})
	get := requestLine(t, "sites.get_by_path", map[string]any{"node_key": "7", "path": path})
	deleteOther := requestLine(t, "sites.delete_by_path", map[string]any{
		"node_key": "7", "path": path, "managed_by": "ingress:other",
	})
	deleteOwn := requestLine(t, "sites.delete_by_path", map[string]any{
		"node_key": "7", "path": path, "managed_by": "ingress:demo",
	})

	responses := runProtocol(t, fixture.workerGetenv, upsert, get, deleteOther, get, deleteOwn, get)
	require.Len(t, responses, 6)

	require.Equal(t, true, responses[0]["ok"], responses[0])
	require.EqualValues(t, path, responses[0]["path"])
	require.NotZero(t, responses[0]["id"])

	require.Equal(t, true, responses[1]["ok"], responses[1])
	site := responses[1]["site"].(map[string]any)
	require.EqualValues(t, path, site["path"])
	require.EqualValues(t, 5, site["namespace_id"])
	require.Equal(t, "ingress:demo", site["managed_by"])

	require.Equal(t, true, responses[2]["ok"], responses[2])
	require.EqualValues(t, 0, responses[2]["deleted"], "another owner's row survives")

	require.Equal(t, true, responses[3]["ok"], responses[3])

	require.Equal(t, true, responses[4]["ok"], responses[4])
	require.EqualValues(t, 1, responses[4]["deleted"])

	require.Equal(t, false, responses[5]["ok"], responses[5])
	require.Equal(t, "site_not_found", responses[5]["code"])
}

func TestProtocolSiteGetReportsMissingRow(t *testing.T) {
	fixture := newProtocolFixture(t)
	line := requestLine(t, "sites.get_by_path", map[string]any{
		"node_key": "7",
		"path":     "sites-available/missing",
	})
	responses := runProtocol(t, fixture.getenv, line)
	require.Len(t, responses, 1)
	require.Equal(t, false, responses[0]["ok"], responses[0])
	require.Equal(t, "site_not_found", responses[0]["code"])
	require.Contains(t, responses[0]["error"], "site not found")
}

// The site-check state actions carry the health alert transition state over the
// protocol: a missing state is a successful not-found result, an upsert creates
// the record, a second upsert updates it in place, and the site key identifies
// the record.
func TestProtocolSiteCheckStateActions(t *testing.T) {
	fixture := newProtocolFixture(t)
	fixture.env[envWorker] = "1"
	const siteKey = "example.conf|https://example.com:443"

	getAbsent := requestLine(t, "sitecheck.state_get", map[string]any{"node_key": "7", "site_key": siteKey})
	upsert := requestLine(t, "sitecheck.state_upsert", map[string]any{
		"node_key": "7",
		"state": map[string]any{
			"site_key":             siteKey,
			"last_status":          "down",
			"consecutive_failures": 2,
			"failure_notified":     true,
			"last_notified_at":     "2026-07-30T12:00:00Z",
		},
	})
	getFound := requestLine(t, "sitecheck.state_get", map[string]any{"node_key": "7", "site_key": siteKey})
	update := requestLine(t, "sitecheck.state_upsert", map[string]any{
		"node_key": "7",
		"state": map[string]any{
			"site_key":             siteKey,
			"last_status":          "up",
			"consecutive_failures": 0,
			"failure_notified":     false,
			"last_notified_at":     nil,
		},
	})
	getUpdated := requestLine(t, "sitecheck.state_get", map[string]any{"node_key": "7", "site_key": siteKey})
	emptyKey := requestLine(t, "sitecheck.state_get", map[string]any{"node_key": "7", "site_key": " "})

	responses := runProtocol(t, fixture.workerGetenv, getAbsent, upsert, getFound, update, getUpdated, emptyKey)
	require.Len(t, responses, 6)

	require.Equal(t, true, responses[0]["ok"], responses[0])
	require.Equal(t, false, responses[0]["found"], responses[0])
	absent := responses[0]["state"].(map[string]any)
	require.Zero(t, absent["id"])
	require.Empty(t, absent["site_key"])

	require.Equal(t, true, responses[1]["ok"], responses[1])
	created := responses[1]["state"].(map[string]any)
	require.NotZero(t, created["id"])
	require.Equal(t, siteKey, created["site_key"])
	require.Equal(t, "down", created["last_status"])
	require.EqualValues(t, 2, created["consecutive_failures"])
	require.Equal(t, true, created["failure_notified"])
	require.Equal(t, "2026-07-30T12:00:00Z", created["last_notified_at"])

	require.Equal(t, true, responses[2]["found"], responses[2])
	require.Equal(t, created, responses[2]["state"], "get returns the stored state")

	require.Equal(t, true, responses[3]["ok"], responses[3])
	updated := responses[3]["state"].(map[string]any)
	require.Equal(t, created["id"], updated["id"], "a site key keeps the record identity")
	require.Equal(t, "up", updated["last_status"])
	require.Zero(t, updated["consecutive_failures"])
	require.Equal(t, false, updated["failure_notified"])
	require.Nil(t, updated["last_notified_at"])

	require.Equal(t, true, responses[4]["found"], responses[4])
	require.Equal(t, updated, responses[4]["state"])

	require.Equal(t, false, responses[5]["ok"], responses[5])
	require.Contains(t, responses[5]["error"], "site_key")
}

func TestProtocolRequiresNodeDatabaseRoot(t *testing.T) {
	fixture := newProtocolFixture(t)
	getenv := func(key string) string {
		if key == "NGINX_UI_NODE_DB_ROOT" {
			return ""
		}
		return fixture.env[key]
	}
	line := requestLine(t, "db.status", map[string]any{"node_key": "0"})
	responses := runProtocol(t, getenv, line)
	require.Len(t, responses, 1)
	require.Equal(t, false, responses[0]["ok"])
	require.Contains(t, responses[0]["error"], "NGINX_UI_NODE_DB_ROOT")
}

// The site-check config actions carry the site configs over the protocol: an
// upsert creates the record, list returns it, update_fields patches only the
// named sitelist columns, by-index reads one index, and the delete actions
// remove the rows.
func TestProtocolSiteCheckConfigActions(t *testing.T) {
	fixture := newProtocolFixture(t)
	fixture.env[envWorker] = "1"

	upsertFirst := requestLine(t, "sitecheck.config_upsert", map[string]any{
		"node_key": "7",
		"config": map[string]any{
			"site_key":    "k1",
			"site_name":   "example.conf",
			"index":       3,
			"host":        "example.com:443",
			"port":        443,
			"scheme":      "https",
			"display_url": "https://example.com",
		},
	})
	upsertSecond := requestLine(t, "sitecheck.config_upsert", map[string]any{
		"node_key": "7",
		"config": map[string]any{
			"site_key":  "k2",
			"site_name": "other.conf",
			"index":     4,
			"host":      "other.example:80",
			"port":      80,
			"scheme":    "http",
		},
	})
	list := requestLine(t, "sitecheck.configs_list", map[string]any{"node_key": "7"})

	responses := runProtocol(t, fixture.workerGetenv, upsertFirst, upsertSecond, list)
	require.Len(t, responses, 3)
	require.Equal(t, true, responses[0]["ok"], responses[0])
	created := responses[0]["config"].(map[string]any)
	require.NotZero(t, created["id"])
	require.Equal(t, "k1", created["site_key"])
	require.EqualValues(t, 3, created["index"])

	require.Equal(t, true, responses[1]["ok"], responses[1])
	require.Equal(t, true, responses[2]["ok"], responses[2])
	require.Len(t, responses[2]["configs"].([]any), 2)
}

func TestProtocolSiteCheckConfigUpdateAndDeletes(t *testing.T) {
	fixture := newProtocolFixture(t)
	fixture.env[envWorker] = "1"

	upsert := requestLine(t, "sitecheck.config_upsert", map[string]any{
		"node_key": "7",
		"config": map[string]any{
			"site_key":  "k1",
			"site_name": "example.conf",
			"index":     3,
			"host":      "example.com:80",
			"port":      80,
			"scheme":    "http",
		},
	})
	responses := runProtocol(t, fixture.workerGetenv, upsert)
	require.Equal(t, true, responses[0]["ok"], responses[0])
	id := responses[0]["config"].(map[string]any)["id"]

	update := requestLine(t, "sitecheck.config_update_fields", map[string]any{
		"node_key": "7",
		"id":       id,
		"fields": map[string]any{
			"site_key":    "k1b",
			"site_index":  5,
			"host":        "example.com:443",
			"port":        443,
			"scheme":      "https",
			"display_url": "https://example.com",
			"site_name":   "example.conf",
			"site_id":     5,
		},
	})
	byIndex := requestLine(t, "sitecheck.configs_by_index", map[string]any{"node_key": "7", "site_index": 5})
	deleteIndexes := requestLine(t, "sitecheck.configs_delete_indexes", map[string]any{"node_key": "7", "indexes": []uint64{5}})
	deleteAll := requestLine(t, "sitecheck.configs_delete_all", map[string]any{"node_key": "7"})

	responses = runProtocol(t, fixture.workerGetenv, update, byIndex, deleteIndexes, deleteAll)
	require.Len(t, responses, 4)
	require.Equal(t, true, responses[0]["ok"], responses[0])
	updated := responses[0]["config"].(map[string]any)
	require.Equal(t, "k1b", updated["site_key"])
	require.EqualValues(t, 5, updated["index"])

	require.Equal(t, true, responses[1]["ok"], responses[1])
	require.Len(t, responses[1]["configs"].([]any), 1)

	require.Equal(t, true, responses[2]["ok"], responses[2])
	require.EqualValues(t, 1, responses[2]["deleted"])

	require.Equal(t, true, responses[3]["ok"], responses[3])
	require.EqualValues(t, 0, responses[3]["deleted"])
}

func TestProtocolSiteResolveIndex(t *testing.T) {
	fixture := newProtocolFixture(t)
	fixture.env[envWorker] = "1"
	const path = "sites-available/resolved.example"

	create := requestLine(t, "sites.resolve_index", map[string]any{
		"node_key":  "7",
		"site_name": "resolved.example",
		"path":      path,
	})
	resolveAgain := requestLine(t, "sites.resolve_index", map[string]any{
		"node_key":  "7",
		"site_name": "resolved.example",
		"path":      path,
	})
	get := requestLine(t, "sites.get_by_path", map[string]any{"node_key": "7", "path": path})
	empty := requestLine(t, "sites.resolve_index", map[string]any{"node_key": "7", "site_name": "resolved.example"})

	responses := runProtocol(t, fixture.workerGetenv, create, resolveAgain, get, empty)
	require.Len(t, responses, 4)
	require.Equal(t, true, responses[0]["ok"], responses[0])
	require.NotZero(t, responses[0]["id"])
	require.Equal(t, path, responses[0]["path"])

	require.Equal(t, true, responses[1]["ok"], responses[1])
	require.Equal(t, responses[0]["id"], responses[1]["id"], "an existing row is reused")

	require.Equal(t, true, responses[2]["ok"], responses[2])
	require.Equal(t, path, responses[2]["site"].(map[string]any)["path"])

	require.Equal(t, false, responses[3]["ok"], responses[3])
	require.Contains(t, responses[3]["error"], "requires a path")
}

// The import action carries the controller's former file and site-row writes
// over the protocol: the file lands in sites-available, the enabled symlink is
// created and the inventory reports the enabled state.
func TestProtocolSiteImportAndInventory(t *testing.T) {
	fixture := newProtocolFixture(t)
	fixture.env[envWorker] = "1"
	const content = "server {\n    listen 8082;\n    server_name imported.example;\n}\n"

	importLine := requestLine(t, "sites.import", map[string]any{
		"node_key":     "7",
		"name":         "imported.example",
		"content":      content,
		"enabled":      true,
		"namespace_id": 5,
		"description":  "imported from edge",
		"sync_node_id": 3,
	})
	inventoryLine := requestLine(t, "sites.inventory", map[string]any{"node_key": "7"})
	responses := runProtocol(t, fixture.workerGetenv, importLine, inventoryLine)
	require.Len(t, responses, 2)

	imported := responses[0]
	require.Equal(t, true, imported["ok"], imported)
	site := imported["site"].(map[string]any)
	availablePath := filepath.Join(fixture.nginxDir, "sites-available", "imported.example")
	require.Equal(t, availablePath, site["path"])
	require.EqualValues(t, 5, site["namespace_id"])
	require.Equal(t, "imported from edge", site["description"])
	require.Equal(t, "", site["managed_by"])
	require.NotZero(t, site["id"])

	written, err := os.ReadFile(availablePath)
	require.NoError(t, err)
	require.Equal(t, content, string(written))
	target, err := os.Readlink(filepath.Join(fixture.nginxDir, "sites-enabled", "imported.example"))
	require.NoError(t, err)
	require.Equal(t, availablePath, target)

	inventory := responses[1]
	require.Equal(t, true, inventory["ok"], inventory)
	entries := inventory["entries"].([]any)
	require.Len(t, entries, 2)
	byName := make(map[string]map[string]any, len(entries))
	for _, item := range entries {
		entry := item.(map[string]any)
		byName[entry["name"].(string)] = entry
	}
	require.Equal(t, true, byName["imported.example"]["enabled"])
	require.Equal(t, true, byName["example.com"]["enabled"])
	require.Equal(t, "site", byName["imported.example"]["kind"])
	require.Equal(t, filepath.Join(fixture.nginxDir, "sites-available", "imported.example"), byName["imported.example"]["path"])
}

// A refused import reports a stable code beside the message so the controller
// can keep its 400/409 responses.
func TestProtocolSiteImportRefusals(t *testing.T) {
	fixture := newProtocolFixture(t)
	fixture.env[envWorker] = "1"
	ownedPath := filepath.Join(fixture.nginxDir, "sites-available", "owned.example")

	upsertOwned := requestLine(t, "sites.upsert", map[string]any{
		"node_key": "7", "path": ownedPath, "managed_by": "ingress:demo",
	})
	managed := requestLine(t, "sites.import", map[string]any{
		"node_key": "7", "name": "owned.example", "content": "server { listen 80; }\n",
	})
	unsafe := requestLine(t, "sites.import", map[string]any{
		"node_key": "7", "name": "../escape", "content": "server { listen 80; }\n",
	})
	empty := requestLine(t, "sites.import", map[string]any{
		"node_key": "7", "name": "empty.example", "content": "  \n",
	})
	conflict := requestLine(t, "sites.import", map[string]any{
		"node_key": "7", "name": "example.com", "content": "server { listen 9999; }\n",
	})
	responses := runProtocol(t, fixture.workerGetenv, upsertOwned, managed, unsafe, empty, conflict)
	require.Len(t, responses, 5)
	require.Equal(t, true, responses[0]["ok"], responses[0])

	require.Equal(t, false, responses[1]["ok"], responses[1])
	require.Equal(t, "site_managed_by_ingress", responses[1]["code"])
	require.NoFileExists(t, ownedPath)

	require.Equal(t, false, responses[2]["ok"], responses[2])
	require.Equal(t, "invalid_site_name", responses[2]["code"])
	require.NoFileExists(t, filepath.Join(fixture.nginxDir, "escape"))

	require.Equal(t, false, responses[3]["ok"], responses[3])
	require.Equal(t, "invalid_site_content", responses[3]["code"])

	require.Equal(t, false, responses[4]["ok"], responses[4])
	require.Equal(t, "site_import_conflict", responses[4]["code"])
}

// The resource imports carry the controller's former file and row writes over
// the protocol: the snippet is file-only, the stream gets its file, enabled
// symlink and row, and the access list gets its rendered file and row.
func TestProtocolResourceImports(t *testing.T) {
	fixture := newProtocolFixture(t)
	fixture.env[envWorker] = "1"
	const snippetContent = "# imported snippet\n"
	const streamContent = "server {\n    listen 9100;\n    proxy_pass 127.0.0.1:8081;\n}\n"
	const accessListContent = "# Managed by Nginx UI: access list \"Office\" (office).\n" +
		"# Changes made to this file are overwritten when the list is saved in Nginx UI.\n" +
		"allow 10.0.0.0/8; # LAN\n" +
		"deny all;\n"

	snippetLine := requestLine(t, "snippets.import", map[string]any{
		"node_key": "7", "name": "imported.conf", "content": snippetContent,
	})
	snippetConflict := requestLine(t, "snippets.import", map[string]any{
		"node_key": "7", "name": "example.conf", "content": "# a different snippet\n",
	})
	snippetUnsafe := requestLine(t, "snippets.import", map[string]any{
		"node_key": "7", "name": "../escape", "content": "# x\n",
	})
	streamLine := requestLine(t, "streams.import", map[string]any{
		"node_key": "7", "name": "imported.conf", "content": streamContent,
		"enabled": true, "namespace_id": 5, "sync_node_id": 3,
	})
	streamConflict := requestLine(t, "streams.import", map[string]any{
		"node_key": "7", "name": "app.conf", "content": "server { listen 9999; }\n",
	})
	accessListLine := requestLine(t, "access_lists.import", map[string]any{
		"node_key": "7", "slug": "office", "content": accessListContent,
		"name": "Office", "fallback": "deny",
		"rules": []map[string]any{{"type": "allow", "value": "10.0.0.0/8", "note": "LAN"}},
	})
	accessListConflict := requestLine(t, "access_lists.import", map[string]any{
		"node_key": "7", "slug": "office", "content": accessListContent,
		"name": "Other Office", "fallback": "deny",
		"rules": []map[string]any{{"type": "allow", "value": "10.0.0.0/8", "note": "LAN"}},
	})
	snapshot := requestLine(t, "site.snapshot", map[string]any{"node_key": "7"})

	responses := runProtocol(t, fixture.workerGetenv,
		snippetLine, snippetConflict, snippetUnsafe,
		streamLine, streamConflict,
		accessListLine, accessListConflict, snapshot,
	)
	require.Len(t, responses, 8)

	// Snippet: the file lands in snippets and a conflict or unsafe name is
	// reported with its stable code.
	require.Equal(t, true, responses[0]["ok"], responses[0])
	require.Equal(t, "imported.conf", responses[0]["name"])
	snippetPath := filepath.Join(fixture.nginxDir, "snippets", "imported.conf")
	written, err := os.ReadFile(snippetPath)
	require.NoError(t, err)
	require.Equal(t, snippetContent, string(written))

	require.Equal(t, false, responses[1]["ok"], responses[1])
	require.Equal(t, "snippet_import_conflict", responses[1]["code"])
	require.Equal(t, false, responses[2]["ok"], responses[2])
	require.Equal(t, "invalid_snippet_name", responses[2]["code"])
	require.NoFileExists(t, filepath.Join(fixture.nginxDir, "escape"))

	// Stream: the file, the enabled symlink and the node-owned row.
	require.Equal(t, true, responses[3]["ok"], responses[3])
	stream := responses[3]["stream"].(map[string]any)
	availablePath := filepath.Join(fixture.nginxDir, "streams-available", "imported.conf")
	require.Equal(t, availablePath, stream["path"])
	require.EqualValues(t, 5, stream["namespace_id"])
	require.NotZero(t, stream["id"])
	written, err = os.ReadFile(availablePath)
	require.NoError(t, err)
	require.Equal(t, streamContent, string(written))
	target, err := os.Readlink(filepath.Join(fixture.nginxDir, "streams-enabled", "imported.conf"))
	require.NoError(t, err)
	require.Equal(t, availablePath, target)

	require.Equal(t, false, responses[4]["ok"], responses[4])
	require.Equal(t, "stream_import_conflict", responses[4]["code"])

	// Access list: the rendered file and the row by slug.
	require.Equal(t, true, responses[5]["ok"], responses[5])
	accessList := responses[5]["access_list"].(map[string]any)
	require.Equal(t, "office", accessList["slug"])
	require.Equal(t, "Office", accessList["name"])
	require.Equal(t, "deny", accessList["fallback"])
	require.NotZero(t, accessList["id"])
	written, err = os.ReadFile(filepath.Join(fixture.nginxDir, "nginx-ui", "access", "office.conf"))
	require.NoError(t, err)
	require.Equal(t, accessListContent, string(written))

	require.Equal(t, false, responses[6]["ok"], responses[6])
	require.Equal(t, "access_list_import_conflict", responses[6]["code"])

	// The rows the imports wrote are visible in the node snapshot.
	require.Equal(t, true, responses[7]["ok"], responses[7])
	streams := responses[7]["streams"].([]any)
	require.Len(t, streams, 1)
	require.Equal(t, availablePath, streams[0].(map[string]any)["path"])
	require.EqualValues(t, []any{float64(3)}, streams[0].(map[string]any)["sync_node_ids"])
	accessLists := responses[7]["access_lists"].([]any)
	require.Len(t, accessLists, 1)
	require.Equal(t, "office", accessLists[0].(map[string]any)["slug"])
	require.Equal(t, "Office", accessLists[0].(map[string]any)["name"])
}
