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

	Record("dns-node", "dns.records.list")
	Record("acme-node", "acme.issue")
	entries := List(10)
	if len(entries) != 2 || entries[0].Action != "acme.issue" || entries[1].Module != "dns-node" {
		t.Fatalf("unexpected entries %#v", entries)
	}
}
