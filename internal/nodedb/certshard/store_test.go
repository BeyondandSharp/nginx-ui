package certshard

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestStoreCRUD(t *testing.T) {
	ctx := context.Background()
	db, store := newTestStore(t)

	cert := sampleCert("", "alpha")
	cert.Payload = Payload{"log": json.RawMessage(`"issued"`)}
	cert.Files = []CertFile{
		{Kind: FileKindCertificate, Path: "/etc/nginx/ssl/alpha.pem", SHA256: strings.Repeat("a", 64), Size: 1024},
		{Kind: FileKindPrivateKey, Path: "/etc/nginx/ssl/alpha.key", SHA256: strings.Repeat("b", 64), Size: 512},
	}
	created, err := store.Create(ctx, cert)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := NormalizeUID(created.UID); err != nil {
		t.Fatalf("generated uid %q is invalid: %v", created.UID, err)
	}
	if created.Version != 1 {
		t.Errorf("created version = %d, want 1", created.Version)
	}
	if !created.CreatedAt.Equal(testNow()) || !created.UpdatedAt.Equal(testNow()) {
		t.Errorf("created timestamps = %v / %v, want %v", created.CreatedAt, created.UpdatedAt, testNow())
	}
	if len(created.Files) != 2 {
		t.Fatalf("created files = %d, want 2", len(created.Files))
	}
	for _, file := range created.Files {
		if file.CertUID != created.UID {
			t.Errorf("file %s cert_uid = %q, want %q", file.Path, file.CertUID, created.UID)
		}
	}

	loaded, err := store.Get(ctx, created.UID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if loaded.Name != "alpha" || loaded.Filename != "alpha.conf" {
		t.Errorf("loaded name/filename = %q/%q", loaded.Name, loaded.Filename)
	}
	if len(loaded.Domains) != 1 || loaded.Domains[0] != "alpha.example.com" {
		t.Errorf("loaded domains = %v", loaded.Domains)
	}
	if len(loaded.SyncNodeIDs) != 2 || loaded.SyncNodeIDs[0] != 2 || loaded.SyncNodeIDs[1] != 3 {
		t.Errorf("loaded sync node ids = %v", loaded.SyncNodeIDs)
	}
	if len(loaded.Files) != 2 {
		t.Errorf("loaded files = %d, want 2", len(loaded.Files))
	}
	if string(loaded.Payload["log"]) != `"issued"` {
		t.Errorf("loaded payload = %v", loaded.Payload)
	}

	// A nil Files field leaves the stored file set untouched.
	updateInput := loaded
	updateInput.Files = nil
	updateInput.Status = "failure"
	updateInput.LastError = "issuance failed"
	updated, err := store.Update(ctx, updateInput)
	if err != nil {
		t.Fatalf("Update: %v", err)
	}
	if updated.Version != 2 {
		t.Errorf("updated version = %d, want 2", updated.Version)
	}
	if updated.Status != "failure" || updated.LastError != "issuance failed" {
		t.Errorf("updated status/error = %q/%q", updated.Status, updated.LastError)
	}
	if len(updated.Files) != 2 {
		t.Errorf("update with nil files changed the file set to %d rows", len(updated.Files))
	}

	stale := updated
	stale.Version = 1
	stale.Name = "stale"
	if _, err := store.Update(ctx, stale); !errors.Is(err, ErrVersionConflict) {
		t.Fatalf("stale Update error = %v, want ErrVersionConflict", err)
	}

	duplicate := sampleCert(updated.UID, "duplicate")
	if _, err := store.Create(ctx, duplicate); !errors.Is(err, ErrAlreadyExists) {
		t.Fatalf("Create duplicate error = %v, want ErrAlreadyExists", err)
	}

	staleVersion := uint64(1)
	if err := store.Delete(ctx, updated.UID, &staleVersion); !errors.Is(err, ErrVersionConflict) {
		t.Fatalf("stale Delete error = %v, want ErrVersionConflict", err)
	}
	if err := store.Delete(ctx, updated.UID, &updated.Version); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := store.Get(ctx, updated.UID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get after Delete error = %v, want ErrNotFound", err)
	}
	if count := countCertFiles(t, db, updated.UID); count != 0 {
		t.Errorf("cert_files after cascade delete = %d, want 0", count)
	}

	if _, err := store.Get(ctx, testUIDB); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get missing error = %v, want ErrNotFound", err)
	}
}

func TestStoreListOrderingFiltersAndPagination(t *testing.T) {
	ctx := context.Background()
	_, store := newTestStore(t)

	create := func(uid, name, status string, autoCert int, issueNodeID uint64, filename string) {
		t.Helper()
		cert := sampleCert(uid, name)
		cert.Status = status
		cert.AutoCert = autoCert
		cert.IssueNodeID = issueNodeID
		cert.Filename = filename
		cert.Files = nil
		if _, err := store.Create(ctx, cert); err != nil {
			t.Fatalf("Create %s: %v", name, err)
		}
	}
	create(testUIDA, "delta", "success", 1, 0, "delta.conf")
	create(testUIDB, "alpha", "failure", 0, 5, "alpha.conf")
	create(testUIDC, "charlie", "success", 1, 5, "charlie.conf")
	create(testUIDD, "bravo", "success", 0, 0, "bravo.conf")

	all, err := store.List(ctx, ListOptions{})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	assertUIDs(t, all, testUIDA, testUIDB, testUIDC, testUIDD)

	byName, err := store.List(ctx, ListOptions{OrderBy: OrderByName})
	if err != nil {
		t.Fatalf("List by name: %v", err)
	}
	assertUIDs(t, byName, testUIDB, testUIDD, testUIDC, testUIDA)

	byNameDesc, err := store.List(ctx, ListOptions{OrderBy: OrderByName, Desc: true})
	if err != nil {
		t.Fatalf("List by name desc: %v", err)
	}
	assertUIDs(t, byNameDesc, testUIDA, testUIDC, testUIDD, testUIDB)

	cases := []struct {
		name    string
		filters Filters
		want    []string
	}{
		{"name_like", Filters{NameLike: "lph"}, []string{testUIDB}},
		{"filename", Filters{Filename: "charlie.conf"}, []string{testUIDC}},
		{"status", Filters{Status: "success"}, []string{testUIDA, testUIDC, testUIDD}},
		{"auto_cert", Filters{AutoCert: intPointer(1)}, []string{testUIDA, testUIDC}},
		{"issue_node_id", Filters{IssueNodeID: uint64Pointer(5)}, []string{testUIDB, testUIDC}},
		{"combined", Filters{Status: "success", IssueNodeID: uint64Pointer(0)}, []string{testUIDA, testUIDD}},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			got, err := store.List(ctx, ListOptions{Filters: testCase.filters})
			if err != nil {
				t.Fatalf("List: %v", err)
			}
			assertUIDs(t, got, testCase.want...)
			count, err := store.Count(ctx, testCase.filters)
			if err != nil {
				t.Fatalf("Count: %v", err)
			}
			if count != int64(len(testCase.want)) {
				t.Errorf("Count = %d, want %d", count, len(testCase.want))
			}
		})
	}

	page, err := store.List(ctx, ListOptions{OrderBy: OrderByName, Limit: 2, Offset: 1})
	if err != nil {
		t.Fatalf("List page: %v", err)
	}
	assertUIDs(t, page, testUIDD, testUIDC)

	total, err := store.Count(ctx, Filters{})
	if err != nil {
		t.Fatalf("Count all: %v", err)
	}
	if total != 4 {
		t.Errorf("Count all = %d, want 4", total)
	}
}

func TestStoreListWildcardsAreLiteral(t *testing.T) {
	ctx := context.Background()
	_, store := newTestStore(t)
	for _, name := range []string{"wild_a_b%c", "wild_axbyc"} {
		cert := sampleCert("", name)
		if _, err := store.Create(ctx, cert); err != nil {
			t.Fatalf("Create %s: %v", name, err)
		}
	}
	got, err := store.List(ctx, ListOptions{Filters: Filters{NameLike: "a_b%c"}})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(got) != 1 || got[0].Name != "wild_a_b%c" {
		t.Fatalf("wildcard filter returned %v", namesOf(got))
	}
}

func TestStoreFileSetSemantics(t *testing.T) {
	ctx := context.Background()
	db, store := newTestStore(t)

	cert := sampleCert(testUIDA, "files")
	cert.Files = []CertFile{
		{Kind: FileKindCertificate, Path: "/tmp/cert.pem", SHA256: "aa", Size: 10},
		{Kind: FileKindPrivateKey, Path: "/tmp/cert.key", SHA256: "bb", Size: 20},
	}
	created, err := store.Create(ctx, cert)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if count := countCertFiles(t, db, created.UID); count != 2 {
		t.Fatalf("file rows = %d, want 2", count)
	}

	updated, err := store.Update(ctx, created)
	if err != nil {
		t.Fatalf("Update same files: %v", err)
	}
	if len(updated.Files) != 2 {
		t.Errorf("unchanged file set = %d, want 2", len(updated.Files))
	}

	updated.Files = []CertFile{{Kind: FileKindIssuer, Path: "/tmp/issuer.pem", SHA256: "cc", Size: 30}}
	replaced, err := store.Update(ctx, updated)
	if err != nil {
		t.Fatalf("Update replaced files: %v", err)
	}
	if len(replaced.Files) != 1 || replaced.Files[0].Kind != FileKindIssuer {
		t.Errorf("replaced file set = %+v", replaced.Files)
	}

	clearedInput := replaced
	clearedInput.Files = []CertFile{}
	cleared, err := store.Update(ctx, clearedInput)
	if err != nil {
		t.Fatalf("Update cleared files: %v", err)
	}
	if len(cleared.Files) != 0 {
		t.Errorf("cleared file set = %+v", cleared.Files)
	}
	if count := countCertFiles(t, db, created.UID); count != 0 {
		t.Errorf("file rows after clear = %d, want 0", count)
	}

	// Path traversal style paths are stored as opaque strings, never opened.
	traversal := sampleCert(testUIDB, "traversal")
	traversal.Files = []CertFile{{Kind: FileKindOther, Path: "../../etc/passwd", SHA256: "dd", Size: 1}}
	createdTraversal, err := store.Create(ctx, traversal)
	if err != nil {
		t.Fatalf("Create traversal: %v", err)
	}
	loadedTraversal, err := store.Get(ctx, createdTraversal.UID)
	if err != nil {
		t.Fatalf("Get traversal: %v", err)
	}
	if len(loadedTraversal.Files) != 1 || loadedTraversal.Files[0].Path != "../../etc/passwd" {
		t.Errorf("traversal file = %+v", loadedTraversal.Files)
	}
}

func TestStoreInvalidRecords(t *testing.T) {
	ctx := context.Background()
	_, store := newTestStore(t)

	if _, err := store.Create(ctx, Cert{UID: "not-a-uid", Name: "x"}); !errors.Is(err, ErrInvalidUID) {
		t.Fatalf("invalid uid error = %v, want ErrInvalidUID", err)
	}
	unknownKind := sampleCert("", "kind")
	unknownKind.Files = []CertFile{{Kind: "bogus", Path: "/tmp/x"}}
	if _, err := store.Create(ctx, unknownKind); !errors.Is(err, ErrInvalidRecord) {
		t.Fatalf("unknown kind error = %v, want ErrInvalidRecord", err)
	}
	emptyPath := sampleCert("", "path")
	emptyPath.Files = []CertFile{{Kind: FileKindOther, Path: " "}}
	if _, err := store.Create(ctx, emptyPath); !errors.Is(err, ErrInvalidRecord) {
		t.Fatalf("empty path error = %v, want ErrInvalidRecord", err)
	}
	duplicate := sampleCert("", "duplicate")
	duplicate.Files = []CertFile{
		{Kind: FileKindOther, Path: "/tmp/x"},
		{Kind: FileKindOther, Path: "/tmp/x"},
	}
	if _, err := store.Create(ctx, duplicate); !errors.Is(err, ErrInvalidRecord) {
		t.Fatalf("duplicate file error = %v, want ErrInvalidRecord", err)
	}
	for _, key := range []string{"private_key", "certificate", "issuerCertificate", "csr", "resource"} {
		withMaterial := sampleCert("", "payload")
		withMaterial.Payload = Payload{key: json.RawMessage(`"secret"`)}
		if _, err := store.Create(ctx, withMaterial); !errors.Is(err, ErrMaterialInPayload) {
			t.Fatalf("payload key %q error = %v, want ErrMaterialInPayload", key, err)
		}
	}

	// An upper-case uid is accepted and stored lower case.
	upper := sampleCert(strings.ToUpper(testUIDA), "upper")
	created, err := store.Create(ctx, upper)
	if err != nil {
		t.Fatalf("Create upper-case uid: %v", err)
	}
	if created.UID != testUIDA {
		t.Errorf("stored uid = %q, want %q", created.UID, testUIDA)
	}

	missing := sampleCert(testUIDC, "missing")
	missing.Version = 1
	if _, err := store.Update(ctx, missing); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Update missing error = %v, want ErrNotFound", err)
	}
	noVersion := created
	noVersion.Version = 0
	noVersion.Name = "no-version"
	if _, err := store.Update(ctx, noVersion); !errors.Is(err, ErrVersionConflict) {
		t.Fatalf("Update without version error = %v, want ErrVersionConflict", err)
	}
	if err := store.Delete(ctx, "not-a-uid", nil); !errors.Is(err, ErrInvalidUID) {
		t.Fatalf("Delete invalid uid error = %v, want ErrInvalidUID", err)
	}
}

func intPointer(value int) *int {
	return &value
}

func uint64Pointer(value uint64) *uint64 {
	return &value
}

func namesOf(certs []Cert) []string {
	out := make([]string, len(certs))
	for index, cert := range certs {
		out[index] = cert.Name
	}
	return out
}
