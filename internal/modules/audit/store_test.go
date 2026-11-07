package auditmodule

import (
	"bufio"
	"os"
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

func TestAuditStorePrunesExpiredEntries(t *testing.T) {
	t.Setenv("NGINX_UI_AUDIT_PATH", filepath.Join(t.TempDir(), "audit.jsonl"))
	t.Setenv("NGINX_UI_AUDIT_RETENTION_DAYS", "1")
	SetEnabled(true)
	t.Cleanup(func() { SetEnabled(false) })

	now := time.Now().UTC()
	Record(Entry{Time: now.Add(-48 * time.Hour), Method: "POST", Path: "/api/old"})
	Record(Entry{Time: now, Method: "POST", Path: "/api/new"})

	entries := List(10, Filter{})
	require.Len(t, entries, 1)
	require.Equal(t, "/api/new", entries[0].Path)

	// Enabling prunes the expired line from disk as well.
	SetEnabled(true)
	file, err := os.Open(storePath())
	require.NoError(t, err)
	defer file.Close()
	scanner := bufio.NewScanner(file)
	lines := 0
	for scanner.Scan() {
		lines++
	}
	require.Equal(t, 1, lines)
}

func TestAuditStoreAllReturnsFilteredNewestFirst(t *testing.T) {
	t.Setenv("NGINX_UI_AUDIT_PATH", filepath.Join(t.TempDir(), "audit.jsonl"))
	SetEnabled(true)
	t.Cleanup(func() { SetEnabled(false) })
	now := time.Now().UTC()
	Record(Entry{Time: now.Add(-3 * time.Minute), Method: "POST", Path: "/api/a"})
	Record(Entry{Time: now.Add(-2 * time.Minute), Method: "PUT", Path: "/api/b"})
	Record(Entry{Time: now.Add(-time.Minute), Method: "POST", Path: "/api/c"})

	all := All(Filter{Method: "POST"})
	require.Len(t, all, 2)
	require.Equal(t, "/api/c", all[0].Path)
	require.Equal(t, "/api/a", all[1].Path)
}
