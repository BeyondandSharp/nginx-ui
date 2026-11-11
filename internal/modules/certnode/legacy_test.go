package certnode

import (
	"context"
	"errors"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/nodedb/certshard"
)

// legacyIDPointer returns a pointer to value.
func legacyIDPointer(value int64) *int64 {
	return &value
}

func TestSeedAcceptsTopLevelLegacyID(t *testing.T) {
	ctx := context.Background()
	node, _ := openTestNode(t, "7", fixedSealer(t))
	record := sampleSeedCert(testUIDA, "a.example.com")
	record.LegacyID = legacyIDPointer(123)
	second := sampleSeedCert(testUIDB, "b.example.com")
	second.Payload = certshard.Payload{"legacy_id": []byte("456")}
	if _, err := node.Seed(ctx, SeedPayload{Certificates: []SeedCertificate{record, second}}); err != nil {
		t.Fatalf("Seed: %v", err)
	}

	view, err := node.Get(ctx, GetQuery{UID: testUIDA})
	if err != nil {
		t.Fatalf("Get by uid: %v", err)
	}
	if view.LegacyID == nil || *view.LegacyID != 123 {
		t.Fatalf("legacy id = %v, want 123", view.LegacyID)
	}
	// The same value must also be visible through the payload, so a record can
	// round-trip through certs.seed again.
	payloadLegacy, err := LegacyID(view.Cert)
	if err != nil {
		t.Fatalf("LegacyID: %v", err)
	}
	if payloadLegacy == nil || *payloadLegacy != 123 {
		t.Fatalf("payload legacy id = %v, want 123", payloadLegacy)
	}

	byLegacy, err := node.Get(ctx, GetQuery{LegacyID: legacyIDPointer(456)})
	if err != nil {
		t.Fatalf("Get by legacy id: %v", err)
	}
	if byLegacy.UID != testUIDB || byLegacy.LegacyID == nil || *byLegacy.LegacyID != 456 {
		t.Fatalf("legacy lookup = %+v", byLegacy.Cert.UID)
	}

	byFilename, err := node.Get(ctx, GetQuery{Filename: "a.example.com.conf"})
	if err != nil {
		t.Fatalf("Get by filename: %v", err)
	}
	if byFilename.LegacyID == nil || *byFilename.LegacyID != 123 {
		t.Fatalf("filename lookup legacy id = %v", byFilename.LegacyID)
	}

	if _, err := node.Get(ctx, GetQuery{LegacyID: legacyIDPointer(999)}); !errors.Is(err, certshard.ErrNotFound) {
		t.Fatalf("unknown legacy id error = %v, want ErrNotFound", err)
	}
}

func TestListFiltersByLegacyIDAndReturnsIt(t *testing.T) {
	ctx := context.Background()
	node, _ := openTestNode(t, "7", fixedSealer(t))
	records := []SeedCertificate{
		sampleSeedCert(testUIDA, "a.example.com"),
		sampleSeedCert(testUIDB, "b.example.com"),
		sampleSeedCert(testUIDC, "c.example.com"),
	}
	records[0].LegacyID = legacyIDPointer(11)
	records[1].LegacyID = legacyIDPointer(22)
	records[2].LegacyID = legacyIDPointer(33)
	if _, err := node.Seed(ctx, SeedPayload{Certificates: records}); err != nil {
		t.Fatalf("Seed: %v", err)
	}

	views, err := node.List(ctx, ListQuery{})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(views) != 3 {
		t.Fatalf("list all = %d, want 3", len(views))
	}
	for _, view := range views {
		if view.LegacyID == nil {
			t.Fatalf("record %s has no legacy id", view.UID)
		}
	}

	filtered, err := node.List(ctx, ListQuery{LegacyID: legacyIDPointer(22)})
	if err != nil {
		t.Fatalf("List by legacy id: %v", err)
	}
	if len(filtered) != 1 || filtered[0].UID != testUIDB {
		t.Fatalf("filtered = %+v, want uid %s", filtered, testUIDB)
	}

	// The payload filter combines with the shard filters and applies the page
	// offset and limit after filtering.
	filtered, err = node.List(ctx, ListQuery{LegacyID: legacyIDPointer(22), Status: "success", Limit: 1, Offset: 0})
	if err != nil {
		t.Fatalf("List by legacy id and status: %v", err)
	}
	if len(filtered) != 1 || filtered[0].UID != testUIDB {
		t.Fatalf("combined filter = %+v", filtered)
	}
	filtered, err = node.List(ctx, ListQuery{LegacyID: legacyIDPointer(22), Status: "failure"})
	if err != nil {
		t.Fatalf("List by legacy id and mismatching status: %v", err)
	}
	if len(filtered) != 0 {
		t.Fatalf("mismatching status returned %d records", len(filtered))
	}
	filtered, err = node.List(ctx, ListQuery{LegacyID: legacyIDPointer(22), Offset: 1})
	if err != nil {
		t.Fatalf("List by legacy id with offset: %v", err)
	}
	if len(filtered) != 0 {
		t.Fatalf("offset past the match returned %d records", len(filtered))
	}
}

func TestSeedLegacyIDValidation(t *testing.T) {
	ctx := context.Background()
	node, _ := openTestNode(t, "7", fixedSealer(t))

	negative := sampleSeedCert(testUIDA, "a.example.com")
	negative.LegacyID = legacyIDPointer(-1)
	if _, err := node.Seed(ctx, SeedPayload{Certificates: []SeedCertificate{negative}}); err == nil {
		t.Fatalf("negative legacy id did not fail")
	}

	conflict := sampleSeedCert(testUIDB, "b.example.com")
	conflict.LegacyID = legacyIDPointer(2)
	conflict.Payload = certshard.Payload{"legacy_id": []byte("1")}
	if _, err := node.Seed(ctx, SeedPayload{Certificates: []SeedCertificate{conflict}}); err == nil {
		t.Fatalf("conflicting legacy id did not fail")
	}

	malformed := sampleSeedCert(testUIDC, "c.example.com")
	malformed.Payload = certshard.Payload{"legacy_id": []byte(`"not-an-integer"`)}
	if _, err := node.Seed(ctx, SeedPayload{Certificates: []SeedCertificate{malformed}}); err == nil {
		t.Fatalf("malformed payload legacy id did not fail")
	}

	// A payload-only legacy id is accepted and kept.
	payloadOnly := sampleSeedCert(testUIDA, "a.example.com")
	payloadOnly.Payload = certshard.Payload{"legacy_id": []byte("77")}
	if _, err := node.Seed(ctx, SeedPayload{Certificates: []SeedCertificate{payloadOnly}}); err != nil {
		t.Fatalf("payload legacy id Seed: %v", err)
	}
	view, err := node.Get(ctx, GetQuery{UID: testUIDA})
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if view.LegacyID == nil || *view.LegacyID != 77 {
		t.Fatalf("payload legacy id = %v, want 77", view.LegacyID)
	}
}
