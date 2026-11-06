package modulekit

import (
	"errors"
	"os"
	"testing"
)

func TestDataDirRequiresEnvironment(t *testing.T) {
	t.Setenv("NGINX_UI_MODULE_DATA_DIR", "")
	if _, err := DataDir(); !errors.Is(err, ErrNoDataDir) {
		t.Fatalf("unexpected error %v", err)
	}
}

func TestSaveLoadRemove(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("NGINX_UI_MODULE_DATA_DIR", dir)
	t.Setenv("NGINX_UI_MODULE_NAME", "demo")
	t.Setenv("NGINX_UI_MODULE_VERSION", "1.0.0")

	type document struct {
		Name  string `json:"name"`
		Count int    `json:"count"`
	}
	if err := SaveJSON("state", document{Name: "a", Count: 2}); err != nil {
		t.Fatal(err)
	}
	var loaded document
	found, err := LoadJSON("state", &loaded)
	if err != nil || !found {
		t.Fatalf("load failed: found=%v err=%v", found, err)
	}
	if loaded.Name != "a" || loaded.Count != 2 {
		t.Fatalf("unexpected document %+v", loaded)
	}
	if Name() != "demo" || Version() != "1.0.0" {
		t.Fatalf("unexpected identity %q %q", Name(), Version())
	}

	if found, err := LoadJSON("missing", &loaded); err != nil || found {
		t.Fatalf("missing document reported found=%v err=%v", found, err)
	}
	if err := RemoveJSON("state"); err != nil {
		t.Fatal(err)
	}
	if found, err := LoadJSON("state", &loaded); err != nil || found {
		t.Fatalf("removed document reported found=%v err=%v", found, err)
	}
}

func TestDocumentNameIsScoped(t *testing.T) {
	t.Setenv("NGINX_UI_MODULE_DATA_DIR", t.TempDir())
	for _, name := range []string{"", "..", "../escape", "a/b", `a\b`} {
		if err := SaveJSON(name, map[string]any{}); err == nil {
			t.Fatalf("document name %q was accepted", name)
		}
	}
	if _, err := os.Stat(t.TempDir()); err != nil {
		t.Fatal(err)
	}
}
