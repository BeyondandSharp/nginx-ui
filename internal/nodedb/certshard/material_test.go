package certshard

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/nodedb"
)

func TestMaterialRoundTripThroughSealer(t *testing.T) {
	ctx := context.Background()
	db, store := newTestStore(t, withSealer(t))
	created := createSampleCert(t, store, "material")
	material := sampleMaterial()

	if err := store.SetMaterial(ctx, created.UID, material); err != nil {
		t.Fatalf("SetMaterial: %v", err)
	}
	got, err := store.GetMaterial(ctx, created.UID)
	if err != nil {
		t.Fatalf("GetMaterial: %v", err)
	}
	if !material.equalMaterial(got) {
		t.Fatalf("material round trip mismatch")
	}
	if got.Domain != material.Domain {
		t.Errorf("domain = %q, want %q", got.Domain, material.Domain)
	}

	sealed := readSealedMaterial(t, db, created.UID)
	if !strings.HasPrefix(sealed, nodedb.SealedPrefix) {
		t.Errorf("sealed envelope = %q, want prefix %q", sealed, nodedb.SealedPrefix)
	}
	if strings.Contains(sealed, "secret-key-material") {
		t.Error("sealed envelope contains the plaintext private key marker")
	}
	if strings.Contains(sealed, string(material.PrivateKey)) {
		t.Error("sealed envelope contains the plaintext private key")
	}
	var payload string
	if err := db.SQL().QueryRow("SELECT payload FROM certificates WHERE uid = ?", created.UID).Scan(&payload); err != nil {
		t.Fatalf("read payload: %v", err)
	}
	if strings.Contains(payload, "secret-key-material") {
		t.Error("payload column contains the plaintext private key marker")
	}

	// Material never appears in an exported record field or its JSON form.
	record, err := store.Get(ctx, created.UID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	assertNoMaterialInJSON(t, "Get", record, material)
	list, err := store.List(ctx, ListOptions{})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	assertNoMaterialInJSON(t, "List", list, material)

	// The record without material returns an empty Material.
	plain := createSampleCert(t, store, "no-material")
	empty, err := store.GetMaterial(ctx, plain.UID)
	if err != nil {
		t.Fatalf("GetMaterial without material: %v", err)
	}
	if !empty.Empty() {
		t.Errorf("material of a plain record = %+v, want empty", empty)
	}
	if _, err := store.GetMaterial(ctx, testUIDE); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetMaterial missing error = %v, want ErrNotFound", err)
	}
}

func TestMaterialRequiresSealer(t *testing.T) {
	ctx := context.Background()
	_, store := newTestStore(t)
	created := createSampleCert(t, store, "no-sealer")

	if err := store.SetMaterial(ctx, created.UID, sampleMaterial()); !errors.Is(err, ErrNoSealer) {
		t.Fatalf("SetMaterial error = %v, want ErrNoSealer", err)
	}
	if _, err := store.GetMaterial(ctx, created.UID); !errors.Is(err, ErrNoSealer) {
		t.Fatalf("GetMaterial error = %v, want ErrNoSealer", err)
	}
}

func TestMaterialRejectsWrongKey(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "node.db")
	firstDB := openShardDBAt(t, path, withSealer(t))
	firstStore, err := New(firstDB)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	firstStore.now = testNow
	created := createSampleCert(t, firstStore, "wrong-key")
	if err := firstStore.SetMaterial(ctx, created.UID, sampleMaterial()); err != nil {
		t.Fatalf("SetMaterial: %v", err)
	}

	secondDB := openShardDBAt(t, path, withSealer(t))
	secondStore, err := New(secondDB)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if _, err := secondStore.GetMaterial(ctx, created.UID); !errors.Is(err, nodedb.ErrDecrypt) {
		t.Fatalf("GetMaterial with wrong key error = %v, want ErrDecrypt", err)
	}
}

func TestMaterialRejectsTamperedEnvelope(t *testing.T) {
	ctx := context.Background()
	db, store := newTestStore(t, withSealer(t))
	created := createSampleCert(t, store, "tampered")
	if err := store.SetMaterial(ctx, created.UID, sampleMaterial()); err != nil {
		t.Fatalf("SetMaterial: %v", err)
	}
	sealed := readSealedMaterial(t, db, created.UID)
	payload, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(sealed, nodedb.SealedPrefix))
	if err != nil {
		t.Fatalf("decode sealed payload: %v", err)
	}
	payload[len(payload)-1] ^= 0xff
	tampered := nodedb.SealedPrefix + base64.RawURLEncoding.EncodeToString(payload)
	if _, err := db.SQL().Exec("UPDATE certificates SET sealed_material = ? WHERE uid = ?", tampered, created.UID); err != nil {
		t.Fatalf("tamper sealed material: %v", err)
	}
	if _, err := store.GetMaterial(ctx, created.UID); !errors.Is(err, nodedb.ErrDecrypt) {
		t.Fatalf("GetMaterial with tampered envelope error = %v, want ErrDecrypt", err)
	}
}

func TestMaterialJSONTagsMatchCertificateResource(t *testing.T) {
	raw, err := json.Marshal(sampleMaterial())
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	var decoded map[string]json.RawMessage
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	for _, key := range []string{"domain", "private_key", "certificate", "issuerCertificate", "csr"} {
		if _, ok := decoded[key]; !ok {
			t.Errorf("material JSON is missing %q", key)
		}
	}
}

// createSampleCert inserts one sample record.
func createSampleCert(t *testing.T, store *Store, name string) Cert {
	t.Helper()
	created, err := store.Create(context.Background(), sampleCert("", name))
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	return created
}

// readSealedMaterial reads the sealed envelope of one record.
func readSealedMaterial(t *testing.T, db *nodedb.DB, uid string) string {
	t.Helper()
	var sealed string
	if err := db.SQL().QueryRow("SELECT sealed_material FROM certificates WHERE uid = ?", uid).Scan(&sealed); err != nil {
		t.Fatalf("read sealed material: %v", err)
	}
	return sealed
}

// assertNoMaterialInJSON fails when the JSON form of value carries material.
func assertNoMaterialInJSON(t *testing.T, label string, value any, material Material) {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("%s marshal: %v", label, err)
	}
	text := string(encoded)
	fields := map[string][]byte{
		"private_key":        material.PrivateKey,
		"certificate":        material.Certificate,
		"issuer_certificate": material.IssuerCertificate,
		"csr":                material.CSR,
	}
	for field, raw := range fields {
		if len(raw) == 0 {
			continue
		}
		if encodedValue := base64.StdEncoding.EncodeToString(raw); strings.Contains(text, encodedValue) {
			t.Errorf("%s JSON contains the %s material", label, field)
		}
		if strings.Contains(text, string(raw)) {
			t.Errorf("%s JSON contains the %s plaintext", label, field)
		}
	}
}
