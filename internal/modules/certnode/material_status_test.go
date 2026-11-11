package certnode

import (
	"context"
	"testing"
)

func TestMaterialStatusReportsSealedMaterial(t *testing.T) {
	ctx := context.Background()
	node, _ := openTestNode(t, "7", fixedSealer(t))

	metadata := sampleSeedCert(testUIDA, "a.example.com")
	sealed := sampleSeedCert(testUIDB, "b.example.com")
	sealed.Material = seedMaterial(secretPrivateKey)
	if _, err := node.Seed(ctx, SeedPayload{Certificates: []SeedCertificate{metadata, sealed}}); err != nil {
		t.Fatalf("Seed: %v", err)
	}

	status, err := node.MaterialStatus(ctx, GetQuery{UID: testUIDA})
	if err != nil {
		t.Fatalf("MaterialStatus metadata: %v", err)
	}
	if status.HasMaterial {
		t.Fatalf("metadata record has material")
	}
	if status.Fingerprint != metadata.Fingerprint {
		t.Fatalf("fingerprint = %q, want %q", status.Fingerprint, metadata.Fingerprint)
	}

	status, err = node.MaterialStatus(ctx, GetQuery{UID: testUIDB})
	if err != nil {
		t.Fatalf("MaterialStatus sealed: %v", err)
	}
	if !status.HasMaterial {
		t.Fatalf("sealed record reports no material")
	}

	if _, err := node.MaterialStatus(ctx, GetQuery{UID: testUIDC}); err == nil {
		t.Fatalf("MaterialStatus of a missing record did not fail")
	}
}
