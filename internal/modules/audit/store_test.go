package auditmodule

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestAuditStoreRecordsAndListsNewestFirst(t *testing.T) {
	t.Setenv("NGINX_UI_AUDIT_PATH", filepath.Join(t.TempDir(), "audit.jsonl"))
	SetEnabled(true)
	t.Cleanup(func() { SetEnabled(false) })

	now := time.Now().UTC()
	Record(Entry{Time: now.Add(-2 * time.Minute), Method: "POST", Path: "/api/sites", UserID: "1", Status: "200"})
	Record(Entry{Time: now.Add(-time.Minute), Method: "PUT", Path: "/api/settings", UserID: "1", Status: "200"})
	Record(Entry{Time: now, Method: "DELETE", Path: "/api/certs/1", UserID: "2", Status: "500"})

	entries := List(2, Filter{})
	require.Len(t, entries, 2)
	require.Equal(t, "DELETE", entries[0].Method)
	require.Equal(t, "PUT", entries[1].Method)
	require.Equal(t, "2", entries[0].UserID)

	require.Empty(t, List(0, Filter{}))

	all := List(10, Filter{})
	require.Len(t, all, 3)
	require.Equal(t, "/api/sites", all[2].Path)
}

func TestAuditStoreIgnoresRecordsWhenDisabled(t *testing.T) {
	t.Setenv("NGINX_UI_AUDIT_PATH", filepath.Join(t.TempDir(), "audit.jsonl"))
	SetEnabled(false)
	t.Cleanup(func() { SetEnabled(false) })

	Record(Entry{Time: time.Now(), Method: "POST", Path: "/api/sites"})
	require.Empty(t, List(10, Filter{}))
}

func TestAuditStoreFilters(t *testing.T) {
	t.Setenv("NGINX_UI_AUDIT_PATH", filepath.Join(t.TempDir(), "audit.jsonl"))
	SetEnabled(true)
	t.Cleanup(func() { SetEnabled(false) })

	now := time.Now().UTC()
	Record(Entry{Time: now.Add(-3 * time.Minute), Method: "POST", Path: "/api/sites", UserID: "1"})
	Record(Entry{Time: now.Add(-2 * time.Minute), Method: "PUT", Path: "/api/settings", UserID: "2"})
	Record(Entry{Time: now.Add(-time.Minute), Method: "POST", Path: "/api/certs", UserID: "1"})

	posts := List(10, Filter{Method: "post"})
	require.Len(t, posts, 2)
	require.Equal(t, "/api/certs", posts[0].Path)

	require.Len(t, List(10, Filter{UserID: "2"}), 1)
	require.Len(t, List(10, Filter{Path: "settings"}), 1)
	require.Len(t, List(10, Filter{Method: "POST", UserID: "1", Path: "sites"}), 1)
	require.Len(t, List(10, Filter{Since: now.Add(-90 * time.Second)}), 1)
}
