package certshard

import (
	"bytes"
	"context"
	"errors"
	"testing"
)

func TestImportIsIdempotent(t *testing.T) {
	ctx := context.Background()
	db, store := newTestStore(t, withSealer(t))
	material := sampleMaterial()
	cert := sampleCert(testUIDA, "alpha")
	cert.Files = []CertFile{
		{Kind: FileKindCertificate, Path: "/etc/nginx/ssl/alpha.pem", SHA256: "aa", Size: 10},
		{Kind: FileKindPrivateKey, Path: "/etc/nginx/ssl/alpha.key", SHA256: "bb", Size: 20},
	}

	first, err := store.Import(ctx, []ImportCert{{Cert: cert, Material: &material}})
	if err != nil {
		t.Fatalf("first Import: %v", err)
	}
	if first.Created != 1 || first.Updated != 0 || first.Skipped != 0 {
		t.Fatalf("first report = %+v, want created 1", first)
	}
	stored, err := store.Get(ctx, testUIDA)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if stored.Version != 1 {
		t.Errorf("version after first import = %d, want 1", stored.Version)
	}
	firstMaterial, err := store.GetMaterial(ctx, testUIDA)
	if err != nil {
		t.Fatalf("GetMaterial: %v", err)
	}
	if !material.equalMaterial(firstMaterial) {
		t.Fatalf("material after first import mismatch")
	}

	second, err := store.Import(ctx, []ImportCert{{Cert: cert, Material: &material}})
	if err != nil {
		t.Fatalf("second Import: %v", err)
	}
	if second.Skipped != 1 || second.Created != 0 || second.Updated != 0 {
		t.Fatalf("second report = %+v, want skipped 1", second)
	}
	again, err := store.Get(ctx, testUIDA)
	if err != nil {
		t.Fatalf("Get after second import: %v", err)
	}
	if again.Version != 1 {
		t.Errorf("version after identical import = %d, want 1", again.Version)
	}

	repeated, err := store.Import(ctx, []ImportCert{
		{Cert: cert, Material: &material},
		{Cert: cert, Material: &material},
	})
	if err != nil {
		t.Fatalf("repeated Import: %v", err)
	}
	if repeated.Skipped != 2 || repeated.Created != 0 || repeated.Updated != 0 {
		t.Fatalf("repeated report = %+v, want skipped 2", repeated)
	}
	if count := countCertificates(t, db); count != 1 {
		t.Errorf("certificate rows = %d, want 1", count)
	}
	if count := countCertFiles(t, db, testUIDA); count != 2 {
		t.Errorf("file rows = %d, want 2", count)
	}

	// A metadata change without material keeps the stored material.
	changed := cert
	changed.Status = "failure"
	fourth, err := store.Import(ctx, []ImportCert{{Cert: changed}})
	if err != nil {
		t.Fatalf("metadata Import: %v", err)
	}
	if fourth.Updated != 1 || fourth.Created != 0 || fourth.Skipped != 0 {
		t.Fatalf("metadata report = %+v, want updated 1", fourth)
	}
	preserved, err := store.GetMaterial(ctx, testUIDA)
	if err != nil {
		t.Fatalf("GetMaterial after metadata import: %v", err)
	}
	if !bytes.Equal(preserved.PrivateKey, material.PrivateKey) {
		t.Error("metadata import without material changed the private key")
	}

	// A changed material is written and sealed.
	rotated := sampleMaterial()
	rotated.PrivateKey = []byte("rotated-private-key")
	fifth, err := store.Import(ctx, []ImportCert{{Cert: changed, Material: &rotated}})
	if err != nil {
		t.Fatalf("material Import: %v", err)
	}
	if fifth.Updated != 1 {
		t.Fatalf("material report = %+v, want updated 1", fifth)
	}
	rotatedMaterial, err := store.GetMaterial(ctx, testUIDA)
	if err != nil {
		t.Fatalf("GetMaterial after rotation: %v", err)
	}
	if !bytes.Equal(rotatedMaterial.PrivateKey, rotated.PrivateKey) {
		t.Error("material import did not rotate the private key")
	}

	// A non-nil file set replaces the stored set.
	changed.Files = []CertFile{{Kind: FileKindIssuer, Path: "/etc/nginx/ssl/issuer.pem", SHA256: "cc", Size: 30}}
	sixth, err := store.Import(ctx, []ImportCert{{Cert: changed}})
	if err != nil {
		t.Fatalf("file Import: %v", err)
	}
	if sixth.Updated != 1 {
		t.Fatalf("file report = %+v, want updated 1", sixth)
	}
	replaced, err := store.Get(ctx, testUIDA)
	if err != nil {
		t.Fatalf("Get after file import: %v", err)
	}
	if len(replaced.Files) != 1 || replaced.Files[0].Kind != FileKindIssuer {
		t.Errorf("replaced file set = %+v", replaced.Files)
	}

	// Two records with the same uid in one batch settle as created then
	// updated, without duplicating the row.
	batchA := sampleCert(testUIDB, "batch")
	batchB := batchA
	batchB.Status = "failure"
	seventh, err := store.Import(ctx, []ImportCert{{Cert: batchA}, {Cert: batchB}})
	if err != nil {
		t.Fatalf("batch Import: %v", err)
	}
	if seventh.Created != 1 || seventh.Updated != 1 || seventh.Skipped != 0 {
		t.Fatalf("batch report = %+v, want created 1 updated 1", seventh)
	}
	if count := countCertificates(t, db); count != 2 {
		t.Errorf("certificate rows = %d, want 2", count)
	}
}

func TestImportRequiresSealerForMaterial(t *testing.T) {
	ctx := context.Background()
	db, store := newTestStore(t)
	material := sampleMaterial()
	if _, err := store.Import(ctx, []ImportCert{{Cert: sampleCert(testUIDA, "alpha"), Material: &material}}); !errors.Is(err, ErrNoSealer) {
		t.Fatalf("Import error = %v, want ErrNoSealer", err)
	}
	if count := countCertificates(t, db); count != 0 {
		t.Errorf("certificate rows after failed import = %d, want 0", count)
	}
}
