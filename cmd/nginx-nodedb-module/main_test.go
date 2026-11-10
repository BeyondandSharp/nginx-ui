package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// moduleRequest encodes one protocol request line.
func moduleRequest(t *testing.T, action string, params map[string]any) string {
	t.Helper()
	payload := map[string]any{"action": action}
	if params != nil {
		payload["params"] = params
	}
	data, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("encode request: %v", err)
	}
	return string(data)
}

// runModule serves input through the JSON-lines protocol and decodes every
// response line.
func runModule(t *testing.T, input string) []map[string]any {
	t.Helper()
	var stdout bytes.Buffer
	if err := run(strings.NewReader(input), &stdout, os.Getenv); err != nil {
		t.Fatalf("module run failed: %v", err)
	}
	decoder := json.NewDecoder(&stdout)
	responses := make([]map[string]any, 0)
	for {
		var response map[string]any
		err := decoder.Decode(&response)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("decode response: %v\n%s", err, stdout.String())
		}
		responses = append(responses, response)
	}
	return responses
}

// requireModuleOK asserts a successful response.
func requireModuleOK(t *testing.T, response map[string]any) {
	t.Helper()
	if response["ok"] != true {
		t.Fatalf("response is not ok: %v", response)
	}
}

// requireModuleError asserts a failed response whose error contains want.
func requireModuleError(t *testing.T, response map[string]any, want string) {
	t.Helper()
	if response["ok"] != false {
		t.Fatalf("response ok = %v, want false: %v", response["ok"], response)
	}
	message, _ := response["error"].(string)
	if !strings.Contains(message, want) {
		t.Fatalf("error = %q, want it to contain %q", message, want)
	}
}

// setModuleEnv installs a clean module environment for one test.
func setModuleEnv(t *testing.T, root, nodeKey, keyMaterial string) {
	t.Helper()
	t.Setenv(envNodeDBRoot, root)
	t.Setenv(envNodeKey, nodeKey)
	t.Setenv(envNodeDBKey, keyMaterial)
	t.Setenv("NGINX_UI_MODULE_WORKER", "")
}

func TestModuleMissingEnvironment(t *testing.T) {
	setModuleEnv(t, "", "", "")
	responses := runModule(t, moduleRequest(t, "db.status", nil)+"\n")
	if len(responses) != 1 {
		t.Fatalf("got %d responses, want 1", len(responses))
	}
	requireModuleError(t, responses[0], envNodeDBRoot)

	t.Setenv(envNodeDBRoot, filepath.Join(t.TempDir(), "module-data"))
	responses = runModule(t, moduleRequest(t, "db.status", nil))
	if len(responses) != 1 {
		t.Fatalf("got %d responses, want 1", len(responses))
	}
	requireModuleError(t, responses[0], envNodeKey)

	t.Setenv(envNodeDBKey, "not-a-valid-key")
	t.Setenv(envNodeKey, "node-1")
	responses = runModule(t, moduleRequest(t, "db.status", nil))
	if len(responses) != 1 {
		t.Fatalf("got %d responses, want 1", len(responses))
	}
	requireModuleError(t, responses[0], envNodeDBKey)
}

func TestModuleOneShotServesOneRequest(t *testing.T) {
	root := filepath.Join(t.TempDir(), "module-data")
	setModuleEnv(t, root, "node-1", "")
	dbPath := filepath.Join(root, "node-1", "node.db")

	// Two request lines, one-shot mode: only the first one is served.
	input := moduleRequest(t, "db.init", nil) + "\n" + moduleRequest(t, "db.status", nil) + "\n"
	responses := runModule(t, input)
	if len(responses) != 1 {
		t.Fatalf("one-shot mode returned %d responses, want 1", len(responses))
	}
	requireModuleOK(t, responses[0])
	if responses[0]["created"] != true {
		t.Fatalf("init created = %v, want true", responses[0]["created"])
	}
	if responses[0]["path"] != dbPath {
		t.Fatalf("init path = %v, want %v", responses[0]["path"], dbPath)
	}
	info, err := os.Stat(dbPath)
	if err != nil {
		t.Fatalf("stat database: %v", err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Fatalf("database mode = %04o, want 0600", mode)
	}

	// A later one-shot invocation can inspect the database.
	responses = runModule(t, moduleRequest(t, "db.status", nil))
	if len(responses) != 1 {
		t.Fatalf("status returned %d responses, want 1", len(responses))
	}
	requireModuleOK(t, responses[0])
	if responses[0]["node_key"] != "node-1" {
		t.Fatalf("status node_key = %v, want node-1", responses[0]["node_key"])
	}
	if responses[0]["integrity"] != "ok" {
		t.Fatalf("status integrity = %v, want ok", responses[0]["integrity"])
	}
	if size, ok := responses[0]["size"].(float64); !ok || size <= 0 {
		t.Fatalf("status size = %v, want a positive number", responses[0]["size"])
	}
}

func TestModuleWorkerMode(t *testing.T) {
	root := filepath.Join(t.TempDir(), "module-data")
	setModuleEnv(t, root, "node-1", "")
	t.Setenv("NGINX_UI_MODULE_WORKER", "1")

	// The first request is intentionally invalid: worker mode must report the
	// error and keep serving the following requests.
	input := "not-json\n" +
		moduleRequest(t, "db.init", nil) + "\n" +
		moduleRequest(t, "db.status", nil) + "\n" +
		moduleRequest(t, "db.migrate", nil) + "\n"
	responses := runModule(t, input)
	if len(responses) != 4 {
		t.Fatalf("worker mode returned %d responses, want 4", len(responses))
	}
	requireModuleError(t, responses[0], "invalid request")
	requireModuleOK(t, responses[1])
	requireModuleOK(t, responses[2])
	requireModuleOK(t, responses[3])
	if responses[3]["created"] != false {
		t.Fatalf("worker migrate created = %v, want false", responses[3]["created"])
	}
}

func TestModuleBackupVerifyRestore(t *testing.T) {
	root := filepath.Join(t.TempDir(), "module-data")
	setModuleEnv(t, root, "node-1", "")
	backupPath := filepath.Join(t.TempDir(), "backups", "node.db.backup")

	requireModuleOK(t, runModule(t, moduleRequest(t, "db.init", nil))[0])

	responses := runModule(t, moduleRequest(t, "db.backup", map[string]any{"out": backupPath}))
	if len(responses) != 1 {
		t.Fatalf("backup returned %d responses, want 1", len(responses))
	}
	requireModuleOK(t, responses[0])
	if responses[0]["backup"] != backupPath {
		t.Fatalf("backup path = %v, want %v", responses[0]["backup"], backupPath)
	}
	if responses[0]["manifest_path"] != backupPath+".manifest.json" {
		t.Fatalf("manifest_path = %v, want %v", responses[0]["manifest_path"], backupPath+".manifest.json")
	}
	for _, path := range []string{backupPath, backupPath + ".manifest.json"} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("stat %s: %v", path, err)
		}
	}

	requireModuleOK(t, runModule(t, moduleRequest(t, "db.verify", map[string]any{"backup": backupPath}))[0])

	responses = runModule(t, moduleRequest(t, "db.restore", map[string]any{"backup": backupPath}))
	if len(responses) != 1 {
		t.Fatalf("restore returned %d responses, want 1", len(responses))
	}
	requireModuleOK(t, responses[0])
	if responses[0]["integrity"] != "ok" {
		t.Fatalf("restore integrity = %v, want ok", responses[0]["integrity"])
	}

	requireModuleOK(t, runModule(t, moduleRequest(t, "db.status", nil))[0])

	// Missing action parameters are reported, not panicked.
	requireModuleError(t, runModule(t, moduleRequest(t, "db.backup", nil))[0], "params.out")
	requireModuleError(t, runModule(t, moduleRequest(t, "db.verify", nil))[0], "params.backup")
	requireModuleError(t, runModule(t, moduleRequest(t, "db.restore", nil))[0], "params.backup")
}

func TestModuleRefusesSecondInit(t *testing.T) {
	root := filepath.Join(t.TempDir(), "module-data")
	setModuleEnv(t, root, "node-1", "")
	requireModuleOK(t, runModule(t, moduleRequest(t, "db.init", nil))[0])
	responses := runModule(t, moduleRequest(t, "db.init", nil))
	if len(responses) != 1 {
		t.Fatalf("second init returned %d responses, want 1", len(responses))
	}
	requireModuleError(t, responses[0], "already exists")
}

func TestModuleProtocolErrors(t *testing.T) {
	root := filepath.Join(t.TempDir(), "module-data")
	setModuleEnv(t, root, "node-1", "")

	responses := runModule(t, moduleRequest(t, "db.unknown", nil))
	if len(responses) != 1 {
		t.Fatalf("unknown action returned %d responses, want 1", len(responses))
	}
	requireModuleError(t, responses[0], "unsupported action")

	responses = runModule(t, "{not json}")
	if len(responses) != 1 {
		t.Fatalf("invalid JSON returned %d responses, want 1", len(responses))
	}
	requireModuleError(t, responses[0], "invalid request")
}

func TestModuleRestoreNodeKeyMismatch(t *testing.T) {
	root := filepath.Join(t.TempDir(), "module-data")
	setModuleEnv(t, root, "node-1", "")
	backupPath := filepath.Join(t.TempDir(), "backups", "node.db.backup")
	requireModuleOK(t, runModule(t, moduleRequest(t, "db.init", nil))[0])
	requireModuleOK(t, runModule(t, moduleRequest(t, "db.backup", map[string]any{"out": backupPath}))[0])

	t.Setenv(envNodeKey, "node-2")
	responses := runModule(t, moduleRequest(t, "db.restore", map[string]any{"backup": backupPath}))
	if len(responses) != 1 {
		t.Fatalf("restore returned %d responses, want 1", len(responses))
	}
	requireModuleError(t, responses[0], "belongs to node")
}
