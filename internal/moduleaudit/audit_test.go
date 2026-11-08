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

	// The storage provider pages and counts the complete trail through All.
	all := All()
	if len(all) != 2 || all[0].Action != "acme.issue" || all[1].Module != "dns-node" {
		t.Fatalf("unexpected entries from All %#v", all)
	}
	// List keeps the builtin default and cap.
	if len(List(0)) != 2 || len(List(5000)) != 2 {
		t.Fatalf("List changed its default or cap behavior")
	}
}
