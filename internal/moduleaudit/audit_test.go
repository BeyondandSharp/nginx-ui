package moduleaudit

import (
	"path/filepath"
	"testing"

	cosysettings "github.com/uozi-tech/cosy/settings"
)

func TestRecordAndList(t *testing.T) {
	previous := cosysettings.ConfPath
	cosysettings.ConfPath = filepath.Join(t.TempDir(), "app.ini")
	t.Cleanup(func() { cosysettings.ConfPath = previous })

	Record("nginx-dns", "dns.records.list")
	Record("nginx-acme", "acme.issue")
	entries := List(10)
	if len(entries) != 2 || entries[0].Action != "acme.issue" || entries[1].Module != "nginx-dns" {
		t.Fatalf("unexpected entries %#v", entries)
	}
}
