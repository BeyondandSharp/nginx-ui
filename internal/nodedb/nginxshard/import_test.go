package nginxshard

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"
)

// importFixture returns one record per record set with stable uids.
func importFixture(t *testing.T) ImportRecords {
	t.Helper()
	return ImportRecords{
		Sites: []Site{{
			UID: mustUID(t), Path: "/a", NamespaceUID: "ns-1", Description: "alpha",
			SyncNodeIDs: []uint64{2},
		}},
		Streams: []Stream{{
			UID: mustUID(t), Path: "/stream-a", NamespaceUID: "ns-1", Advanced: true,
		}},
		AccessLists: []AccessList{{
			UID: mustUID(t), Name: "admins", Slug: "admins",
			Rules: []AccessRule{{Type: AccessRuleAllow, Value: "127.0.0.1"}},
		}},
		UpstreamConfigs: []UpstreamConfig{{
			UID: mustUID(t), Socket: "10.0.0.1:80", Enabled: true,
		}},
	}
}

func TestImportIdempotent(t *testing.T) {
	store, _ := newTestStore(t)
	ctx := context.Background()
	records := importFixture(t)

	first, err := store.Import(ctx, records)
	if err != nil {
		t.Fatalf("first Import: %v", err)
	}
	if first.Created != 4 || first.Updated != 0 || first.Skipped != 0 {
		t.Fatalf("first report = %+v", first)
	}
	site, err := store.GetSite(ctx, records.Sites[0].UID)
	if err != nil {
		t.Fatalf("GetSite: %v", err)
	}
	if site.Version != 1 || site.CreatedAt.IsZero() {
		t.Fatalf("imported site = %+v", site)
	}

	second, err := store.Import(ctx, records)
	if err != nil {
		t.Fatalf("second Import: %v", err)
	}
	if second.Created != 0 || second.Updated != 0 || second.Skipped != 4 {
		t.Fatalf("second report = %+v", second)
	}
	unchanged, err := store.GetSite(ctx, records.Sites[0].UID)
	if err != nil {
		t.Fatalf("GetSite after second import: %v", err)
	}
	if unchanged.Version != 1 || !unchanged.UpdatedAt.Equal(site.UpdatedAt) {
		t.Fatalf("second import changed the site: %+v", unchanged)
	}
	report, err := store.Verify(ctx)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	for _, table := range []string{TableSites, TableStreams, TableAccessLists, TableUpstreamConfigs} {
		if report.Counts[table] != 1 {
			t.Errorf("count[%s] = %d, want 1", table, report.Counts[table])
		}
	}

	records.Sites[0].Description = "changed"
	third, err := store.Import(ctx, records)
	if err != nil {
		t.Fatalf("third Import: %v", err)
	}
	if third.Created != 0 || third.Updated != 1 || third.Skipped != 3 {
		t.Fatalf("third report = %+v", third)
	}
	changed, err := store.GetSite(ctx, records.Sites[0].UID)
	if err != nil {
		t.Fatalf("GetSite after changed import: %v", err)
	}
	if changed.Version != 2 || changed.Description != "changed" {
		t.Fatalf("changed site = %+v", changed)
	}
}

func TestImportRequiresUID(t *testing.T) {
	store, _ := newTestStore(t)
	ctx := context.Background()
	_, err := store.Import(ctx, ImportRecords{Sites: []Site{{Path: "/a"}}})
	if !errors.Is(err, ErrInvalidUID) {
		t.Fatalf("Import without uid = %v, want ErrInvalidUID", err)
	}
	if count := countRows(t, store.db, TableSites); count != 0 {
		t.Fatalf("sites after failed import = %d, want 0", count)
	}
}

func TestImportRollsBackOnDuplicate(t *testing.T) {
	store, _ := newTestStore(t)
	ctx := context.Background()
	_, err := store.Import(ctx, ImportRecords{
		Sites: []Site{
			{UID: mustUID(t), Path: "/dup"},
			{UID: mustUID(t), Path: "/dup"},
		},
		Streams: []Stream{{UID: mustUID(t), Path: "/stream"}},
	})
	if !errors.Is(err, ErrDuplicate) {
		t.Fatalf("Import with duplicate path = %v, want ErrDuplicate", err)
	}
	if count := countRows(t, store.db, TableSites); count != 0 {
		t.Fatalf("sites after failed import = %d, want 0", count)
	}
	if count := countRows(t, store.db, TableStreams); count != 0 {
		t.Fatalf("streams after failed import = %d, want 0", count)
	}
}

func TestImportPreservesExplicitTimestamps(t *testing.T) {
	store, _ := newTestStore(t)
	ctx := context.Background()
	createdAt := time.Date(2024, 5, 6, 7, 8, 9, 0, time.UTC)
	updatedAt := time.Date(2024, 6, 7, 8, 9, 10, 0, time.UTC)
	uid := mustUID(t)
	if _, err := store.Import(ctx, ImportRecords{Sites: []Site{{
		UID: uid, Path: "/a", CreatedAt: createdAt, UpdatedAt: updatedAt,
	}}}); err != nil {
		t.Fatalf("Import: %v", err)
	}
	site, err := store.GetSite(ctx, uid)
	if err != nil {
		t.Fatalf("GetSite: %v", err)
	}
	if !site.CreatedAt.Equal(createdAt) || !site.UpdatedAt.Equal(updatedAt) {
		t.Fatalf("timestamps = %v / %v, want %v / %v", site.CreatedAt, site.UpdatedAt, createdAt, updatedAt)
	}
}

func TestVerifyIsDeterministic(t *testing.T) {
	store, _ := newTestStore(t)
	ctx := context.Background()
	records := importFixture(t)
	if _, err := store.Import(ctx, records); err != nil {
		t.Fatalf("Import: %v", err)
	}
	first, err := store.Verify(ctx)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	second, err := store.Verify(ctx)
	if err != nil {
		t.Fatalf("second Verify: %v", err)
	}
	if !reflect.DeepEqual(first, second) {
		t.Fatalf("Verify is not deterministic: first: %+v, second: %+v", first, second)
	}
	site, err := store.GetSite(ctx, records.Sites[0].UID)
	if err != nil {
		t.Fatalf("GetSite: %v", err)
	}
	expected, err := site.Hash()
	if err != nil {
		t.Fatalf("Site.Hash: %v", err)
	}
	if got := first.Records[TableSites][site.UID]; got != expected {
		t.Fatalf("record hash = %q, want %q", got, expected)
	}
	if first.Hashes[TableSites] == "" {
		t.Fatal("site aggregate hash is empty")
	}

	site.Description = "changed"
	if _, err := store.UpdateSite(ctx, site); err != nil {
		t.Fatalf("UpdateSite: %v", err)
	}
	third, err := store.Verify(ctx)
	if err != nil {
		t.Fatalf("third Verify: %v", err)
	}
	if third.Hashes[TableSites] == first.Hashes[TableSites] {
		t.Fatal("site aggregate hash did not change after an update")
	}
	if third.Records[TableStreams][records.Streams[0].UID] != first.Records[TableStreams][records.Streams[0].UID] {
		t.Fatal("unrelated stream hash changed")
	}
}

func TestVerifyEmptyShard(t *testing.T) {
	store, _ := newTestStore(t)
	report, err := store.Verify(context.Background())
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	for _, table := range []string{TableSites, TableStreams, TableAccessLists, TableUpstreamConfigs} {
		if report.Counts[table] != 0 {
			t.Errorf("count[%s] = %d, want 0", table, report.Counts[table])
		}
		if len(report.Records[table]) != 0 {
			t.Errorf("records[%s] = %v, want empty", table, report.Records[table])
		}
		if report.Hashes[table] == "" {
			t.Errorf("hashes[%s] is empty", table)
		}
	}
}
