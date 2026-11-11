package nodeserver

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// nodeFixture is a temporary node data root and nginx configuration tree.
type nodeFixture struct {
	base     string
	dbRoot   string
	nginxDir string
	env      map[string]string
}

// newNodeFixture lays out the nginx files the relocated handlers read and the
// environment the agent module host exports for them.
func newNodeFixture(t *testing.T) *nodeFixture {
	t.Helper()
	base := t.TempDir()
	nginxDir := filepath.Join(base, "nginx")
	for _, sub := range []string{
		"sites-available", "sites-enabled", "streams-available", "streams-enabled",
		"snippets", "conf.d", "nginx-ui/access",
	} {
		require.NoError(t, os.MkdirAll(filepath.Join(nginxDir, sub), 0o755))
	}

	write := func(name, content string) {
		t.Helper()
		require.NoError(t, os.WriteFile(filepath.Join(nginxDir, name), []byte(content), 0o644))
	}
	write("sites-available/example.com", "server {\n    listen 80;\n    server_name example.com;\n}\n")
	write("streams-available/app.conf", "server {\n    listen 9000;\n    proxy_pass 127.0.0.1:8080;\n}\n")
	write("snippets/example.conf", "# example snippet\n")
	write("conf.d/upstream-node.conf", "upstream node_backend {\n    server 127.0.0.1:8080;\n}\n")
	write("nginx.conf", "events {}\nhttp {\n    include conf.d/*.conf;\n}\n")
	for link, target := range map[string]string{
		"sites-enabled/example.com": "../sites-available/example.com",
		"streams-enabled/app.conf":  "../streams-available/app.conf",
	} {
		require.NoError(t, os.Symlink(target, filepath.Join(nginxDir, link)))
	}

	logsDir := filepath.Join(base, "logs")
	require.NoError(t, os.MkdirAll(logsDir, 0o755))

	// The optional NGINX_UI_* overrides are read from the process environment,
	// like settings.Init reads them. Replace the real nginx test and reload
	// commands with the shell built-in so a write does not need a running
	// nginx in the test.
	t.Setenv("NGINX_UI_NGINX_TEST_CONFIG_CMD", "true")
	t.Setenv("NGINX_UI_NGINX_RELOAD_CMD", "true")
	t.Setenv("NGINX_UI_NGINX_RESTART_CMD", "true")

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
		"NGINX_LOG_DIRS":          logsDir,
		"NGINX_ACCESS_LOG_PATH":   filepath.Join(logsDir, "access.log"),
		"NGINX_ERROR_LOG_PATH":    filepath.Join(logsDir, "error.log"),
		"NGINX_UI_NODE_DB_ROOT":   dbRoot,
		"NGINX_UI_MODULE_WORKER":  "0",
	}
	return &nodeFixture{base: base, dbRoot: dbRoot, nginxDir: nginxDir, env: env}
}

// getenv returns the fixture environment value.
func (f *nodeFixture) getenv(key string) string {
	return f.env[key]
}

// storeConfig returns the node database configuration of the fixture.
func (f *nodeFixture) storeConfig(nodeKey string) Config {
	return Config{Root: f.dbRoot, NodeKey: nodeKey, Getenv: f.getenv}
}

// seedPayload is the controller model JSON shape db.seed accepts, including
// certificate material that must never be stored.
func seedPayload() map[string]any {
	return map[string]any{
		"namespaces": []map[string]any{{
			"id":               5,
			"name":             "production",
			"sync_node_ids":    []uint64{7},
			"post_sync_action": "reload_nginx",
			"deploy_mode":      "local",
		}},
		"sites": []map[string]any{{
			"path":          "example.com",
			"description":   "seeded site",
			"namespace_id":  5,
			"sync_node_ids": []uint64{7},
		}},
		"streams": []map[string]any{{
			"path":          "app.conf",
			"namespace_id":  5,
			"sync_node_ids": []uint64{7},
		}},
		"access_lists": []map[string]any{{
			"name":     "Node ACL",
			"slug":     "node-acl",
			"fallback": "deny",
			"rules": []map[string]any{{
				"type":  "allow",
				"value": "10.0.0.0/8",
				"note":  "internal",
			}},
		}},
		"upstream_configs": []map[string]any{{
			"socket":  "127.0.0.1:8080",
			"enabled": true,
		}},
		"site_configs": []map[string]any{{
			"id":               11,
			"site_key":         "example.com",
			"site_name":        "example.com",
			"site_id":          1,
			"site_index":       0,
			"host":             "example.com:443",
			"port":             443,
			"scheme":           "https",
			"display_url":      "https://example.com",
			"check_interval":   300,
			"timeout":          10,
			"user_agent":       "Nginx-UI Site Checker/1.0",
			"max_redirects":    3,
			"follow_redirects": true,
			"check_favicon":    true,
			"custom_order":     1,
		}},
		"site_health_alert_states": []map[string]any{{
			"id":                   12,
			"site_key":             "example.com",
			"last_status":          "up",
			"consecutive_failures": 0,
			"failure_notified":     false,
		}},
		"certificates": []map[string]any{{
			"id":                       3,
			"name":                     "example.com",
			"filename":                 "example.com",
			"domains":                  []string{"example.com"},
			"ssl_certificate_path":     "/etc/nginx/ssl/example.com/fullchain.pem",
			"ssl_certificate_key_path": "/etc/nginx/ssl/example.com/privkey.pem",
			"fingerprint":              "aa:bb",
			"auto_cert":                1,
			"challenge_method":         "http01",
			"profile":                  "shortlived",
			"key_type":                 "RSA2048",
			"status":                   "success",
			"sync_node_ids":            []uint64{7},
			"issue_node_id":            7,
			// Material the node must never store.
			"resource": map[string]any{
				"private_key": "-----BEGIN PRIVATE KEY-----node-secret-marker-----END PRIVATE KEY-----",
				"certificate": "-----BEGIN CERTIFICATE-----node-secret-marker-----END CERTIFICATE-----",
			},
			"log": "must be ignored",
		}},
	}
}
