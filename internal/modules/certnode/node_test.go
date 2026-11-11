package certnode

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/nodedb"
	"github.com/0xJacky/Nginx-UI/internal/nodedb/certshard"
)

func TestOpenCreatesDatabaseWithExpectedLayoutAndMigrations(t *testing.T) {
	node, root := openTestNode(t, "7", fixedSealer(t))
	wantPath := filepath.Join(root, "7", "node.db")
	if node.Path() != wantPath {
		t.Fatalf("Path() = %q, want %q", node.Path(), wantPath)
	}
	if node.NodeKey() != "7" {
		t.Fatalf("NodeKey() = %q, want 7", node.NodeKey())
	}
	if node.Root() != root {
		t.Fatalf("Root() = %q, want %q", node.Root(), root)
	}
	info, err := os.Stat(wantPath)
	if err != nil {
		t.Fatalf("stat database: %v", err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Fatalf("database mode = %04o, want 0600", mode)
	}
	dirInfo, err := os.Stat(filepath.Join(root, "7"))
	if err != nil {
		t.Fatalf("stat database directory: %v", err)
	}
	if mode := dirInfo.Mode().Perm(); mode != 0o700 {
		t.Fatalf("database directory mode = %04o, want 0700", mode)
	}

	status, err := node.Status(context.Background())
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if !status.OK || status.Integrity != "ok" {
		t.Fatalf("status = %+v, want ok integrity", status)
	}
	if status.Module != ModuleName {
		t.Fatalf("status module = %q, want %q", status.Module, ModuleName)
	}
	if status.SchemaVersion != certshard.SchemaVersion {
		t.Fatalf("status schema version = %d, want %d", status.SchemaVersion, certshard.SchemaVersion)
	}
	if got := status.SchemaVersions[certshard.Module]; got != certshard.SchemaVersion {
		t.Fatalf("schema version of %q = %d, want %d", certshard.Module, got, certshard.SchemaVersion)
	}
	if status.FormatVersion != nodedb.FormatVersion {
		t.Fatalf("format version = %q, want %q", status.FormatVersion, nodedb.FormatVersion)
	}
	for name, count := range status.Counts {
		if count != 0 {
			t.Fatalf("fresh status count %s = %d, want 0", name, count)
		}
	}
}

func TestOpenRejectsAnotherNodeKey(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	// Simulate a database restored under another node directory: the file at
	// <root>/7/node.db records key 8, while Open is asked for key 7.
	foreign, err := nodedb.Open(ctx, nodedb.Config{
		Path:    nodedb.AgentPath(root, "7"),
		NodeKey: "8",
		Sealer:  fixedSealer(t),
	})
	if err != nil {
		t.Fatalf("prepare foreign database: %v", err)
	}
	if err := foreign.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	_, err = Open(ctx, Config{Root: root, NodeKey: "7", Sealer: fixedSealer(t)})
	if !errors.Is(err, nodedb.ErrNodeKeyMismatch) {
		t.Fatalf("Open other key error = %v, want ErrNodeKeyMismatch", err)
	}
}

func TestNormalizeNodeKey(t *testing.T) {
	cases := []struct {
		name  string
		input any
		want  string
		ok    bool
	}{
		{name: "nil defaults to local", input: nil, want: "0", ok: true},
		{name: "empty string defaults to local", input: "", want: "0", ok: true},
		{name: "decimal string", input: "42", want: "42", ok: true},
		{name: "leading zeros", input: "007", want: "7", ok: true},
		{name: "json number", input: float64(12), want: "12", ok: true},
		{name: "negative", input: -1, ok: false},
		{name: "fraction", input: 1.5, ok: false},
		{name: "path escape", input: "../7", ok: false},
		{name: "non digit", input: "node-7", ok: false},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			got, err := NormalizeNodeKey(test.input)
			if test.ok {
				if err != nil {
					t.Fatalf("NormalizeNodeKey(%v): %v", test.input, err)
				}
				if got != test.want {
					t.Fatalf("NormalizeNodeKey(%v) = %q, want %q", test.input, got, test.want)
				}
				return
			}
			if err == nil {
				t.Fatalf("NormalizeNodeKey(%v) = %q, want an error", test.input, got)
			}
		})
	}
}

func TestNodeKeyFromParamsEnv(t *testing.T) {
	getenv := func(string) string { return "9" }
	got, err := NodeKeyFromParamsEnv(nil, getenv)
	if err != nil || got != "9" {
		t.Fatalf("env fallback = %q, %v; want 9", got, err)
	}
	got, err = NodeKeyFromParamsEnv(map[string]any{"node_key": "11"}, getenv)
	if err != nil || got != "11" {
		t.Fatalf("params key = %q, %v; want 11", got, err)
	}
	got, err = NodeKeyFromParamsEnv(nil, func(string) string { return "" })
	if err != nil || got != DefaultNodeKey {
		t.Fatalf("default key = %q, %v; want %q", got, err, DefaultNodeKey)
	}
}

func TestDecodeSealerKey(t *testing.T) {
	raw := []byte("0123456789abcdef0123456789abcdef")
	key, err := DecodeSealerKey(string(raw))
	if err != nil {
		t.Fatalf("DecodeSealerKey raw: %v", err)
	}
	if string(key) != string(raw) {
		t.Fatalf("raw decode mismatch")
	}
	encoded := "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="
	key, err = DecodeSealerKey(encoded)
	if err != nil {
		t.Fatalf("DecodeSealerKey base64: %v", err)
	}
	if string(key) != string(raw) {
		t.Fatalf("base64 decode mismatch: %q", key)
	}
	if _, err := DecodeSealerKey("short"); err == nil {
		t.Fatalf("DecodeSealerKey(short) did not fail")
	}
}

func TestConfigFromParams(t *testing.T) {
	getenv := func(key string) string {
		switch key {
		case EnvNodeDBRoot:
			return "/tmp/module-data"
		case EnvNodeKey:
			return "3"
		case EnvNodeDBKey:
			return "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="
		default:
			return ""
		}
	}
	cfg, err := ConfigFromParams(nil, getenv)
	if err != nil {
		t.Fatalf("ConfigFromParams: %v", err)
	}
	if cfg.Root != "/tmp/module-data" || cfg.NodeKey != "3" || cfg.Sealer == nil {
		t.Fatalf("config = %+v", cfg)
	}
	if _, err := ConfigFromParams(nil, func(string) string { return "" }); err == nil {
		t.Fatalf("ConfigFromParams without a root did not fail")
	}
}
