package certnode

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/nodedb/certshard"
)

// seedSampleRecords seeds four records with distinguishable filters.
func seedSampleRecords(t *testing.T, node *Node) {
	t.Helper()
	ctx := context.Background()
	records := []SeedCertificate{
		sampleSeedCert(testUIDA, "a.example.com"),
		sampleSeedCert(testUIDB, "b.example.com"),
		sampleSeedCert(testUIDC, "c.example.com"),
	}
	records[0].Status = "success"
	records[0].AutoCert = 1
	records[0].IssueNodeID = 7
	records[1].Status = "failure"
	records[1].AutoCert = -1
	records[1].IssueNodeID = 9
	records[2].Status = "success"
	records[2].AutoCert = 1
	records[2].IssueNodeID = 9
	if _, err := node.Seed(ctx, SeedPayload{Certificates: records}); err != nil {
		t.Fatalf("Seed: %v", err)
	}
}

func TestListFiltersAndPagination(t *testing.T) {
	node, _ := openTestNode(t, "7", fixedSealer(t))
	seedSampleRecords(t, node)
	ctx := context.Background()

	certs, err := node.List(ctx, ListQuery{})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(certs) != 3 {
		t.Fatalf("list all = %d, want 3", len(certs))
	}
	if certs[0].UID != testUIDA || certs[2].UID != testUIDC {
		t.Fatalf("records are not ordered by uid: %v", []string{certs[0].UID, certs[2].UID})
	}

	success := 1
	failure := -1
	issueNode := uint64(9)
	cases := []struct {
		name  string
		query ListQuery
		want  int
	}{
		{name: "status", query: ListQuery{Status: "success"}, want: 2},
		{name: "auto cert on", query: ListQuery{AutoCert: &success}, want: 2},
		{name: "auto cert off", query: ListQuery{AutoCert: &failure}, want: 1},
		{name: "issue node", query: ListQuery{IssueNodeID: &issueNode}, want: 2},
		{name: "filename", query: ListQuery{Filename: "b.example.com.conf"}, want: 1},
		{name: "name like", query: ListQuery{NameLike: "b.example"}, want: 1},
		{name: "uid", query: ListQuery{UID: testUIDB}, want: 1},
		{name: "no match", query: ListQuery{Status: "pending"}, want: 0},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			got, err := node.List(ctx, test.query)
			if err != nil {
				t.Fatalf("List: %v", err)
			}
			if len(got) != test.want {
				t.Fatalf("count = %d, want %d", len(got), test.want)
			}
		})
	}

	page, err := node.List(ctx, ListQuery{Limit: 2, Offset: 0, Desc: true})
	if err != nil {
		t.Fatalf("List page 1: %v", err)
	}
	if len(page) != 2 || page[0].UID != testUIDC || page[1].UID != testUIDB {
		t.Fatalf("descending page = %+v", page)
	}
	page, err = node.List(ctx, ListQuery{Limit: 2, Offset: 2, Desc: true})
	if err != nil {
		t.Fatalf("List page 2: %v", err)
	}
	if len(page) != 1 || page[0].UID != testUIDA {
		t.Fatalf("second page = %+v", page)
	}
}

func TestGetAndDelete(t *testing.T) {
	node, _ := openTestNode(t, "7", fixedSealer(t))
	seedSampleRecords(t, node)
	ctx := context.Background()

	cert, err := node.Get(ctx, GetQuery{UID: testUIDA})
	if err != nil {
		t.Fatalf("Get by uid: %v", err)
	}
	if cert.Filename != "a.example.com.conf" {
		t.Fatalf("filename = %q", cert.Filename)
	}
	cert, err = node.Get(ctx, GetQuery{Filename: "b.example.com.conf"})
	if err != nil {
		t.Fatalf("Get by filename: %v", err)
	}
	if cert.UID != testUIDB {
		t.Fatalf("uid = %q, want %q", cert.UID, testUIDB)
	}
	if _, err := node.Get(ctx, GetQuery{}); err == nil {
		t.Fatalf("Get without a key did not fail")
	}
	if _, err := node.Get(ctx, GetQuery{UID: testUIDC + "0"}); !errors.Is(err, certshard.ErrInvalidUID) && !errors.Is(err, certshard.ErrNotFound) {
		t.Fatalf("Get invalid uid error = %v", err)
	}

	result, err := node.Delete(ctx, DeleteQuery{UID: testUIDA})
	if err != nil {
		t.Fatalf("Delete by uid: %v", err)
	}
	if !result.OK || result.UID != testUIDA {
		t.Fatalf("deleted result = %+v, want uid %q", result, testUIDA)
	}
	if _, err := node.Get(ctx, GetQuery{UID: testUIDA}); !errors.Is(err, certshard.ErrNotFound) {
		t.Fatalf("Get deleted error = %v, want ErrNotFound", err)
	}
	result, err = node.Delete(ctx, DeleteQuery{Filename: "b.example.com.conf"})
	if err != nil {
		t.Fatalf("Delete by filename: %v", err)
	}
	if result.UID != testUIDB {
		t.Fatalf("deleted uid = %q, want %q", result.UID, testUIDB)
	}
	if _, err := node.Delete(ctx, DeleteQuery{UID: testUIDB}); !errors.Is(err, certshard.ErrNotFound) {
		t.Fatalf("second delete error = %v, want ErrNotFound", err)
	}
	if _, err := node.Delete(ctx, DeleteQuery{}); err == nil {
		t.Fatalf("Delete without a key did not fail")
	}

	// The version guard rejects a stale delete.
	remaining, err := node.Get(ctx, GetQuery{UID: testUIDC})
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	stale := remaining.Version + 10
	if _, err := node.Delete(ctx, DeleteQuery{UID: testUIDC, IfVersion: &stale}); !errors.Is(err, certshard.ErrVersionConflict) {
		t.Fatalf("stale delete error = %v, want ErrVersionConflict", err)
	}
	current := remaining.Version
	if _, err := node.Delete(ctx, DeleteQuery{UID: testUIDC, IfVersion: &current}); err != nil {
		t.Fatalf("guarded delete: %v", err)
	}
}

func TestGetByPath(t *testing.T) {
	node, _ := openTestNode(t, "7", fixedSealer(t))
	seedSampleRecords(t, node)
	ctx := context.Background()

	// Two records share the ssl_certificate path; the newest updated_at wins.
	sharedPath := "/etc/nginx/ssl/shared.example.com.pem"
	for _, update := range []struct {
		uid       string
		updatedAt string
	}{
		{uid: testUIDA, updatedAt: "2026-01-01T00:00:00Z"},
		{uid: testUIDB, updatedAt: "2026-02-01T00:00:00Z"},
	} {
		result, err := node.Store().DB().SQL().ExecContext(ctx,
			"UPDATE certificates SET ssl_certificate_path = ?, updated_at = ? WHERE uid = ?",
			sharedPath, update.updatedAt, update.uid)
		if err != nil {
			t.Fatalf("update record %s: %v", update.uid, err)
		}
		if affected, err := result.RowsAffected(); err != nil || affected != 1 {
			t.Fatalf("update record %s affected = %d, err = %v", update.uid, affected, err)
		}
	}

	cert, err := node.GetByPath(ctx, PathQuery{Path: sharedPath})
	if err != nil {
		t.Fatalf("GetByPath: %v", err)
	}
	if cert.UID != testUIDB {
		t.Fatalf("uid = %q, want the newest record %q", cert.UID, testUIDB)
	}
	if cert.SSLCertificatePath != sharedPath {
		t.Fatalf("ssl_certificate_path = %q, want %q", cert.SSLCertificatePath, sharedPath)
	}
	if len(cert.Files) != 2 {
		t.Fatalf("files = %+v, want the record file metadata", cert.Files)
	}

	// A record with its own path is found as well.
	cert, err = node.GetByPath(ctx, PathQuery{Path: "/etc/nginx/ssl/c.example.com.pem"})
	if err != nil {
		t.Fatalf("GetByPath of the single record: %v", err)
	}
	if cert.UID != testUIDC {
		t.Fatalf("uid = %q, want %q", cert.UID, testUIDC)
	}

	// A path without a record reports the certshard not-found sentinel.
	if _, err := node.GetByPath(ctx, PathQuery{Path: "/etc/nginx/ssl/missing.pem"}); !errors.Is(err, certshard.ErrNotFound) {
		t.Fatalf("missing path error = %v, want ErrNotFound", err)
	}
	if _, err := node.GetByPath(ctx, PathQuery{}); err == nil {
		t.Fatal("GetByPath without a path did not fail")
	}

	if !IsNotFound(fmt.Errorf("wrapped: %w", certshard.ErrNotFound)) {
		t.Fatal("IsNotFound must unwrap the certshard sentinel")
	}
	if IsNotFound(errors.New("database is locked")) {
		t.Fatal("IsNotFound must not treat an unrelated error as not found")
	}
}

func TestDecodeParams(t *testing.T) {
	var query ListQuery
	err := DecodeParams(map[string]any{
		"node_key":   "7",
		"sealer_key": "ignored",
		"limit":      10,
		"status":     "success",
	}, &query)
	if err != nil {
		t.Fatalf("DecodeParams: %v", err)
	}
	if query.Limit != 10 || query.Status != "success" {
		t.Fatalf("query = %+v", query)
	}
	if err := DecodeParams(map[string]any{"limit": "many"}, &query); err == nil {
		t.Fatalf("DecodeParams with a bad limit did not fail")
	}
	if err := DecodeParams(nil, nil); err == nil {
		t.Fatalf("DecodeParams with nil output did not fail")
	}
}
