package certshard

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"sync"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/nodedb"
	"github.com/0xJacky/Nginx-UI/internal/storageapi"
)

func TestProviderMetadata(t *testing.T) {
	provider := newTestProviderFor(t)

	collections := provider.Collections()
	if len(collections) != 1 || collections[0] != Collection {
		t.Errorf("Collections = %v", collections)
	}
	operations := provider.Operations()
	for _, want := range []string{storageapi.OpGet, storageapi.OpList, storageapi.OpCount, storageapi.OpPut, storageapi.OpDelete} {
		found := false
		for _, operation := range operations {
			if operation == want {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("Operations is missing %q: %v", want, operations)
		}
	}
}

func TestProviderGetRedactsMaterial(t *testing.T) {
	ctx := context.Background()
	_, store, provider := newTestProvider(t, withSealer(t))
	cert := sampleCert("", "provider")
	cert.Files = []CertFile{{Kind: FileKindPrivateKey, Path: "/etc/nginx/ssl/provider.key", SHA256: "aa", Size: 1}}
	created, err := store.Create(ctx, cert)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	material := sampleMaterial()
	if err := store.SetMaterial(ctx, created.UID, material); err != nil {
		t.Fatalf("SetMaterial: %v", err)
	}

	// No secrets grant: the material is never attempted.
	resp := serveGet(t, provider, created.UID, true, storageapi.Caller{Module: "acme"})
	if resp.Error != nil {
		t.Fatalf("get without grant error = %v", resp.Error)
	}
	if resp.Record == nil {
		t.Fatal("get without grant returned no record")
	}
	if len(resp.Record.Secrets) != 0 {
		t.Errorf("get without grant returned secrets")
	}
	assertDataHasNoMaterial(t, resp.Record.Data, material)

	// Secrets grant but no with_secrets: still redacted.
	resp = serveGet(t, provider, created.UID, false, storageapi.Caller{Module: "acme", Secrets: true})
	if len(resp.Record.Secrets) != 0 {
		t.Errorf("get without with_secrets returned secrets")
	}

	// Secrets grant and with_secrets: material only through Secrets.
	resp = serveGet(t, provider, created.UID, true, storageapi.Caller{Module: "acme", Secrets: true})
	if resp.Error != nil {
		t.Fatalf("get with grant error = %v", resp.Error)
	}
	if len(resp.Record.Secrets) == 0 {
		t.Fatal("get with grant returned no secrets")
	}
	var got Material
	if err := json.Unmarshal(resp.Record.Secrets, &got); err != nil {
		t.Fatalf("decode secrets: %v", err)
	}
	if !material.equalMaterial(got) {
		t.Error("provider secrets do not match the stored material")
	}
	assertDataHasNoMaterial(t, resp.Record.Data, material)

	// A list with the grant and with_secrets carries secrets per record.
	listed := serveList(t, provider, storageapi.Query{Collection: Collection, WithSecrets: true}, storageapi.Caller{Module: "acme", Secrets: true})
	if listed.Error != nil {
		t.Fatalf("list error = %v", listed.Error)
	}
	if len(listed.Records) != 1 || len(listed.Records[0].Secrets) == 0 {
		t.Fatalf("list records without secrets: %+v", listed.Records)
	}
	assertDataHasNoMaterial(t, listed.Records[0].Data, material)
}

func TestProviderListPaginationAndFilters(t *testing.T) {
	ctx := context.Background()
	_, store, provider := newTestProvider(t)
	for _, spec := range []struct {
		uid    string
		name   string
		status string
	}{
		{testUIDA, "alpha", "success"},
		{testUIDB, "bravo", "failure"},
		{testUIDC, "charlie", "success"},
	} {
		cert := sampleCert(spec.uid, spec.name)
		cert.Status = spec.status
		cert.Files = nil
		if _, err := store.Create(ctx, cert); err != nil {
			t.Fatalf("Create %s: %v", spec.name, err)
		}
	}

	seen := make(map[string]bool)
	cursor := ""
	for page := 0; page < 4; page++ {
		resp := serveList(t, provider, storageapi.Query{Collection: Collection, Limit: 1, Cursor: cursor}, storageapi.Caller{Module: "acme"})
		if resp.Error != nil {
			t.Fatalf("list page error = %v", resp.Error)
		}
		for _, record := range resp.Records {
			if seen[record.ID] {
				t.Errorf("duplicate record %q across pages", record.ID)
			}
			seen[record.ID] = true
		}
		if resp.Next == "" {
			break
		}
		cursor = resp.Next
	}
	if len(seen) != 3 {
		t.Errorf("paginated records = %d, want 3", len(seen))
	}

	filtered := serveList(t, provider, storageapi.Query{
		Collection: Collection,
		Where:      json.RawMessage(`{"status":"success"}`),
	}, storageapi.Caller{Module: "acme"})
	if filtered.Error != nil {
		t.Fatalf("filtered list error = %v", filtered.Error)
	}
	if len(filtered.Records) != 2 {
		t.Errorf("filtered records = %d, want 2", len(filtered.Records))
	}

	countResp := serveCount(t, provider, storageapi.Query{
		Collection: Collection,
		Where:      json.RawMessage(`{"status":"success"}`),
	}, storageapi.Caller{Module: "acme"})
	if countResp.Error != nil {
		t.Fatalf("count error = %v", countResp.Error)
	}
	if countResp.Count != 2 {
		t.Errorf("count = %d, want 2", countResp.Count)
	}

	invalidFilter := serveList(t, provider, storageapi.Query{
		Collection: Collection,
		Where:      json.RawMessage(`[1, 2]`),
	}, storageapi.Caller{Module: "acme"})
	if invalidFilter.Error == nil || invalidFilter.Error.Code != storageapi.CodeUnsupported {
		t.Errorf("invalid filter error = %v", invalidFilter.Error)
	}

	invalidCursor := serveList(t, provider, storageapi.Query{Collection: Collection, Cursor: "!!!"}, storageapi.Caller{Module: "acme"})
	if invalidCursor.Error == nil || invalidCursor.Error.Code != storageapi.CodeUnsupported {
		t.Errorf("invalid cursor error = %v", invalidCursor.Error)
	}

	unknown := serveList(t, provider, storageapi.Query{Collection: "other/x"}, storageapi.Caller{Module: "acme"})
	if unknown.Error == nil || unknown.Error.Code != storageapi.CodeNotFound {
		t.Errorf("unknown collection error = %v", unknown.Error)
	}
}

func TestProviderPutUpdateDelete(t *testing.T) {
	ctx := context.Background()
	_, store, provider := newTestProvider(t, withSealer(t))

	createData, err := json.Marshal(Cert{Name: "provider", Filename: "provider.conf", Status: "pending"})
	if err != nil {
		t.Fatalf("marshal create data: %v", err)
	}
	created := servePut(t, provider, storageapi.Caller{Module: "acme"}, storageapi.Record{Collection: Collection, Data: createData})
	if created.Error != nil {
		t.Fatalf("create error = %v", created.Error)
	}
	if created.Record == nil || created.Record.ID == "" {
		t.Fatal("create returned no record id")
	}
	if created.Record.Version != 1 {
		t.Errorf("created version = %d, want 1", created.Record.Version)
	}
	uid := created.Record.ID
	if _, err := NormalizeUID(uid); err != nil {
		t.Errorf("provider created an invalid uid: %v", err)
	}

	var stored Cert
	if err := json.Unmarshal(created.Record.Data, &stored); err != nil {
		t.Fatalf("decode created data: %v", err)
	}
	if stored.Name != "provider" || stored.Status != "pending" {
		t.Errorf("created record = %+v", stored)
	}

	updateData, err := json.Marshal(Cert{Name: "provider-updated", Filename: "provider.conf", Status: "success"})
	if err != nil {
		t.Fatalf("marshal update data: %v", err)
	}
	updated := servePut(t, provider, storageapi.Caller{Module: "acme"}, storageapi.Record{
		ID: uid, Collection: Collection, Version: 1, Data: updateData,
	})
	if updated.Error != nil {
		t.Fatalf("update error = %v", updated.Error)
	}
	if updated.Record.Version != 2 {
		t.Errorf("updated version = %d, want 2", updated.Record.Version)
	}
	stale := servePut(t, provider, storageapi.Caller{Module: "acme"}, storageapi.Record{
		ID: uid, Collection: Collection, Version: 1, Data: updateData,
	})
	if stale.Error == nil || stale.Error.Code != storageapi.CodeConflict {
		t.Errorf("stale update error = %v", stale.Error)
	}

	// Material requires the secrets grant.
	material := sampleMaterial()
	secrets, err := json.Marshal(material)
	if err != nil {
		t.Fatalf("marshal material: %v", err)
	}
	denied := servePut(t, provider, storageapi.Caller{Module: "acme"}, storageapi.Record{
		ID: uid, Collection: Collection, Version: 2, Data: updateData, Secrets: secrets,
	})
	if denied.Error == nil || denied.Error.Code != storageapi.CodeDenied {
		t.Errorf("put secrets without grant error = %v", denied.Error)
	}

	withSecrets := servePut(t, provider, storageapi.Caller{Module: "acme", Secrets: true}, storageapi.Record{
		ID: uid, Collection: Collection, Version: 2, Data: updateData, Secrets: secrets,
	})
	if withSecrets.Error != nil {
		t.Fatalf("put secrets error = %v", withSecrets.Error)
	}
	gotSecrets := serveGet(t, provider, uid, true, storageapi.Caller{Module: "acme", Secrets: true})
	if gotSecrets.Error != nil {
		t.Fatalf("get secrets error = %v", gotSecrets.Error)
	}
	var got Material
	if err := json.Unmarshal(gotSecrets.Record.Secrets, &got); err != nil {
		t.Fatalf("decode secrets: %v", err)
	}
	if !material.equalMaterial(got) {
		t.Error("provider put did not persist the material")
	}

	// Create with a version is rejected; invalid payloads are rejected.
	withVersion := servePut(t, provider, storageapi.Caller{Module: "acme"}, storageapi.Record{
		Collection: Collection, Version: 1, Data: createData,
	})
	if withVersion.Error == nil || withVersion.Error.Code != storageapi.CodeUnsupported {
		t.Errorf("create with version error = %v", withVersion.Error)
	}
	invalidData := servePut(t, provider, storageapi.Caller{Module: "acme"}, storageapi.Record{
		Collection: Collection, Data: json.RawMessage(`{"name": 7}`),
	})
	if invalidData.Error == nil || invalidData.Error.Code != storageapi.CodeUnsupported {
		t.Errorf("invalid data error = %v", invalidData.Error)
	}
	missingRecord := serveRequest(t, provider, storageapi.Request{
		Op: storageapi.OpPut, Mutations: []storageapi.Mutation{{Collection: Collection, Op: storageapi.OpPut}},
	}, storageapi.Caller{Module: "acme"})
	if missingRecord.Error == nil || missingRecord.Error.Code != storageapi.CodeUnsupported {
		t.Errorf("put without record error = %v", missingRecord.Error)
	}

	// Delete uses the version guard.
	_ = ctx
	if err := deleteViaProvider(provider, uid, uint64Pointer(1), storageapi.Caller{Module: "acme"}); !isStorageCode(t, err, storageapi.CodeConflict) {
		t.Fatalf("stale delete error = %v, want conflict", err)
	}
	current, err := store.Get(context.Background(), uid)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if err := deleteViaProvider(provider, uid, &current.Version, storageapi.Caller{Module: "acme"}); err != nil {
		t.Fatalf("delete: %v", err)
	}
	gone := serveGet(t, provider, uid, false, storageapi.Caller{Module: "acme"})
	if gone.Error == nil || gone.Error.Code != storageapi.CodeNotFound {
		t.Errorf("get after delete error = %v", gone.Error)
	}
	if err := deleteViaProvider(provider, testUIDE, nil, storageapi.Caller{Module: "acme"}); !isStorageCode(t, err, storageapi.CodeNotFound) {
		t.Fatalf("delete missing error = %v, want not_found", err)
	}
}

func TestProviderRejectsUnsupportedRequests(t *testing.T) {
	provider := newTestProviderFor(t)
	batch := serveRequest(t, provider, storageapi.Request{Op: storageapi.OpBatch}, storageapi.Caller{Module: "acme"})
	if batch.Error == nil || batch.Error.Code != storageapi.CodeUnsupported {
		t.Errorf("batch error = %v", batch.Error)
	}
	noQuery := serveRequest(t, provider, storageapi.Request{Op: storageapi.OpGet, ID: testUIDA}, storageapi.Caller{Module: "acme"})
	if noQuery.Error == nil || noQuery.Error.Code != storageapi.CodeNotFound {
		t.Errorf("get without query error = %v", noQuery.Error)
	}
	deleteEmpty := serveRequest(t, provider, storageapi.Request{Op: storageapi.OpDelete}, storageapi.Caller{Module: "acme"})
	if deleteEmpty.Error == nil || deleteEmpty.Error.Code != storageapi.CodeUnsupported {
		t.Errorf("delete without mutation error = %v", deleteEmpty.Error)
	}
}

func TestProviderSecretsWithoutKey(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "node.db")
	seedDB := openShardDBAt(t, path, withSealer(t))
	seedStore, err := New(seedDB)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	seedStore.now = testNow
	created := createSampleCert(t, seedStore, "no-key")
	if err := seedStore.SetMaterial(ctx, created.UID, sampleMaterial()); err != nil {
		t.Fatalf("SetMaterial: %v", err)
	}

	noKeyDB := openShardDBAt(t, path)
	noKeyProvider, err := NewProvider(noKeyDB)
	if err != nil {
		t.Fatalf("NewProvider: %v", err)
	}
	resp := serveGet(t, noKeyProvider, created.UID, true, storageapi.Caller{Module: "acme", Secrets: true})
	if resp.Error == nil || resp.Error.Code != storageapi.CodeUnavailable {
		t.Errorf("get with secrets and no key error = %v, want unavailable", resp.Error)
	}
}

func TestProviderConcurrentReads(t *testing.T) {
	ctx := context.Background()
	_, store, provider := newTestProvider(t)
	for _, uid := range []string{testUIDA, testUIDB, testUIDC} {
		if _, err := store.Create(ctx, sampleCert(uid, uid)); err != nil {
			t.Fatalf("Create: %v", err)
		}
	}
	var wait sync.WaitGroup
	for worker := 0; worker < 8; worker++ {
		wait.Add(1)
		go func() {
			defer wait.Done()
			for iteration := 0; iteration < 10; iteration++ {
				resp, err := provider.Serve(ctx, storageapi.Caller{Module: "acme"}, storageapi.Request{
					Op: storageapi.OpGet, ID: testUIDA,
					Query: &storageapi.Query{Collection: Collection},
				})
				if err != nil {
					t.Errorf("Serve get: %v", err)
					return
				}
				if resp.Error != nil || resp.Record == nil {
					t.Errorf("Serve get response = %+v", resp)
					return
				}
				list, err := provider.Serve(ctx, storageapi.Caller{Module: "acme"}, storageapi.Request{
					Op: storageapi.OpList, Query: &storageapi.Query{Collection: Collection},
				})
				if err != nil {
					t.Errorf("Serve list: %v", err)
					return
				}
				if list.Error != nil || len(list.Records) != 3 {
					t.Errorf("Serve list response = %+v", list)
					return
				}
			}
		}()
	}
	wait.Wait()
}

// newTestProvider returns a database, a fixed-clock store and a provider.
func newTestProvider(t *testing.T, tune ...func(*nodedb.Config)) (*nodedb.DB, *Store, *Provider) {
	t.Helper()
	db, store := newTestStore(t, tune...)
	provider, err := NewProvider(db)
	if err != nil {
		t.Fatalf("NewProvider: %v", err)
	}
	return db, store, provider
}

// newTestProviderFor returns only a provider over a fresh empty shard.
func newTestProviderFor(t *testing.T) *Provider {
	t.Helper()
	_, _, provider := newTestProvider(t)
	return provider
}

// serveRequest serves one provider request.
func serveRequest(t *testing.T, provider *Provider, req storageapi.Request, caller storageapi.Caller) storageapi.Response {
	t.Helper()
	resp, err := provider.Serve(context.Background(), caller, req)
	if err != nil {
		t.Fatalf("Serve: %v", err)
	}
	return resp
}

// serveGet serves one get request.
func serveGet(t *testing.T, provider *Provider, uid string, withSecrets bool, caller storageapi.Caller) storageapi.Response {
	t.Helper()
	return serveRequest(t, provider, storageapi.Request{
		Op: storageapi.OpGet, ID: uid,
		Query: &storageapi.Query{Collection: Collection, WithSecrets: withSecrets},
	}, caller)
}

// serveList serves one list request.
func serveList(t *testing.T, provider *Provider, query storageapi.Query, caller storageapi.Caller) storageapi.Response {
	t.Helper()
	return serveRequest(t, provider, storageapi.Request{Op: storageapi.OpList, Query: &query}, caller)
}

// serveCount serves one count request.
func serveCount(t *testing.T, provider *Provider, query storageapi.Query, caller storageapi.Caller) storageapi.Response {
	t.Helper()
	return serveRequest(t, provider, storageapi.Request{Op: storageapi.OpCount, Query: &query}, caller)
}

// servePut serves one single-record put request.
func servePut(t *testing.T, provider *Provider, caller storageapi.Caller, record storageapi.Record) storageapi.Response {
	t.Helper()
	return serveRequest(t, provider, storageapi.Request{
		Op: storageapi.OpPut,
		Mutations: []storageapi.Mutation{{
			Collection: record.Collection, Op: storageapi.OpPut, Record: &record,
		}},
	}, caller)
}

// deleteViaProvider serves one delete request and returns the semantic error.
func deleteViaProvider(provider *Provider, uid string, ifVersion *uint64, caller storageapi.Caller) error {
	resp, err := provider.Serve(context.Background(), caller, storageapi.Request{
		Op: storageapi.OpDelete,
		Mutations: []storageapi.Mutation{{
			Collection: Collection, Op: storageapi.OpDelete, ID: uid, IfVersion: ifVersion,
		}},
	})
	if err != nil {
		return err
	}
	if resp.Error != nil {
		return resp.Error
	}
	return nil
}

// isStorageCode reports whether err is a storage error with the given code.
func isStorageCode(t *testing.T, err error, code string) bool {
	t.Helper()
	if err == nil {
		return false
	}
	var storageErr *storageapi.Error
	if !errors.As(err, &storageErr) {
		return false
	}
	return storageErr.Code == code
}

// assertDataHasNoMaterial fails when Record.Data carries material.
func assertDataHasNoMaterial(t *testing.T, data json.RawMessage, material Material) {
	t.Helper()
	assertNoMaterialInJSON(t, "provider Data", data, material)
	var decoded map[string]json.RawMessage
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("decode provider Data: %v", err)
	}
	for _, key := range []string{"private_key", "certificate", "issuerCertificate", "csr", "sealed_material"} {
		if _, ok := decoded[key]; ok {
			t.Errorf("provider Data exposes the material field %q", key)
		}
	}
}
