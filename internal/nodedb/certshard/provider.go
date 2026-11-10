package certshard

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"

	"github.com/0xJacky/Nginx-UI/internal/nodedb"
	"github.com/0xJacky/Nginx-UI/internal/storageapi"
)

// Collection is the storage collection this shard owns. It matches the
// collection name in the node database ownership contract.
const Collection = storageapi.Collection("cert-store/certificates")

// Provider exposes the cert-store node shard through the storage contract. It
// is safe for concurrent use because it delegates to Store.
type Provider struct {
	store *Store
}

// NewProvider returns a provider over an open node database. The caller applies
// Migrations before serving requests.
func NewProvider(db *nodedb.DB) (*Provider, error) {
	store, err := New(db)
	if err != nil {
		return nil, err
	}
	return &Provider{store: store}, nil
}

// Collections implements storageapi.Provider.
func (p *Provider) Collections() []storageapi.Collection {
	return []storageapi.Collection{Collection}
}

// Operations implements storageapi.Provider.
func (p *Provider) Operations() []string {
	return []string{
		storageapi.OpGet,
		storageapi.OpList,
		storageapi.OpCount,
		storageapi.OpPut,
		storageapi.OpDelete,
	}
}

// Serve implements storageapi.Provider. Material is returned only through
// Record.Secrets when the caller holds the secrets grant and the request asks
// for it with query.with_secrets; Record.Data never carries material. The
// certificate key path is metadata rather than a secret, matching the storage
// contract, so it stays in Data next to the other record fields.
func (p *Provider) Serve(ctx context.Context, caller storageapi.Caller, req storageapi.Request) (storageapi.Response, error) {
	switch req.Op {
	case storageapi.OpGet:
		return p.get(ctx, caller, req), nil
	case storageapi.OpList:
		return p.list(ctx, caller, req), nil
	case storageapi.OpCount:
		return p.count(ctx, req), nil
	case storageapi.OpPut:
		return p.put(ctx, caller, req), nil
	case storageapi.OpDelete:
		return p.delete(ctx, req), nil
	default:
		return fail(storageapi.CodeUnsupported, "operation "+req.Op+" is not supported"), nil
	}
}

// owns reports whether the provider serves the collection.
func (p *Provider) owns(collection storageapi.Collection) bool {
	return collection == Collection
}

// get answers one get request.
func (p *Provider) get(ctx context.Context, caller storageapi.Caller, req storageapi.Request) storageapi.Response {
	if req.Query == nil || !p.owns(req.Query.Collection) {
		return fail(storageapi.CodeNotFound, "unknown collection")
	}
	uid, err := NormalizeUID(req.ID)
	if err != nil {
		return fail(storageapi.CodeNotFound, "record not found")
	}
	loaded, err := loadCert(ctx, p.store.db.SQL(), uid)
	if err != nil {
		return recordError(err)
	}
	cert := loaded.cert
	record := storageapi.Record{ID: cert.UID, Collection: Collection, Version: cert.Version}
	data, err := json.Marshal(cert)
	if err != nil {
		return fail(storageapi.CodeUnavailable, "certificate record cannot be encoded")
	}
	record.Data = data
	if caller.Secrets && req.Query.WithSecrets {
		secrets, responseErr := p.secrets(loaded.sealed)
		if responseErr != nil {
			return *responseErr
		}
		record.Secrets = secrets
	}
	return storageapi.Response{Record: &record}
}

// list answers one list request with an opaque uid cursor.
func (p *Provider) list(ctx context.Context, caller storageapi.Caller, req storageapi.Request) storageapi.Response {
	if req.Query == nil || !p.owns(req.Query.Collection) {
		return fail(storageapi.CodeNotFound, "unknown collection")
	}
	var filters Filters
	if len(req.Query.Where) > 0 {
		if err := json.Unmarshal(req.Query.Where, &filters); err != nil {
			return fail(storageapi.CodeUnsupported, "invalid certificate filter")
		}
	}
	after := ""
	if req.Query.Cursor != "" {
		decoded, err := base64.RawURLEncoding.DecodeString(req.Query.Cursor)
		if err != nil {
			return fail(storageapi.CodeUnsupported, "invalid cursor")
		}
		after, err = NormalizeUID(string(decoded))
		if err != nil {
			return fail(storageapi.CodeUnsupported, "invalid cursor")
		}
	}
	limit := storageapi.NormalizeLimit(req.Query.Limit)
	rows, err := p.store.listRows(ctx, p.store.db.SQL(), filters, OrderByUID, false, limit+1, 0, after)
	if err != nil {
		return fail(storageapi.CodeUnavailable, "certificate records are unavailable")
	}
	next := ""
	if len(rows) > limit {
		next = base64.RawURLEncoding.EncodeToString([]byte(rows[limit-1].cert.UID))
		rows = rows[:limit]
	}
	files, err := loadFiles(ctx, p.store.db.SQL(), uidsOf(rows))
	if err != nil {
		return fail(storageapi.CodeUnavailable, "certificate files are unavailable")
	}
	records := make([]storageapi.Record, 0, len(rows))
	for _, row := range rows {
		row.cert.Files = files[row.cert.UID]
		data, err := json.Marshal(row.cert)
		if err != nil {
			return fail(storageapi.CodeUnavailable, "certificate record cannot be encoded")
		}
		record := storageapi.Record{ID: row.cert.UID, Collection: Collection, Version: row.cert.Version, Data: data}
		if caller.Secrets && req.Query.WithSecrets && row.sealed != "" {
			secrets, responseErr := p.secrets(row.sealed)
			if responseErr != nil {
				return *responseErr
			}
			record.Secrets = secrets
		}
		records = append(records, record)
	}
	return storageapi.Response{Records: records, Next: next}
}

// count answers one count request.
func (p *Provider) count(ctx context.Context, req storageapi.Request) storageapi.Response {
	if req.Query == nil || !p.owns(req.Query.Collection) {
		return fail(storageapi.CodeNotFound, "unknown collection")
	}
	var filters Filters
	if len(req.Query.Where) > 0 {
		if err := json.Unmarshal(req.Query.Where, &filters); err != nil {
			return fail(storageapi.CodeUnsupported, "invalid certificate filter")
		}
	}
	count, err := p.store.Count(ctx, filters)
	if err != nil {
		return fail(storageapi.CodeUnavailable, "certificate records are unavailable")
	}
	return storageapi.Response{Count: count}
}

// put answers one put request. An empty record id creates a record; a non-empty
// record id updates with a required optimistic version.
func (p *Provider) put(ctx context.Context, caller storageapi.Caller, req storageapi.Request) storageapi.Response {
	if len(req.Mutations) != 1 || req.Mutations[0].Record == nil {
		return fail(storageapi.CodeUnsupported, "put requires exactly one record")
	}
	mutation := req.Mutations[0]
	if !p.owns(mutation.Collection) {
		return fail(storageapi.CodeNotFound, "unknown collection")
	}
	record := mutation.Record
	var cert Cert
	if len(record.Data) > 0 {
		if err := json.Unmarshal(record.Data, &cert); err != nil {
			return fail(storageapi.CodeUnsupported, "invalid certificate payload")
		}
	}
	var material *Material
	if len(record.Secrets) > 0 {
		if !caller.Secrets {
			return fail(storageapi.CodeDenied, "certificate material requires the secrets permission")
		}
		var decoded Material
		if err := json.Unmarshal(record.Secrets, &decoded); err != nil {
			return fail(storageapi.CodeUnsupported, "invalid certificate material")
		}
		material = &decoded
	}
	if record.ID == "" {
		if record.Version != 0 || mutation.IfVersion != nil {
			return fail(storageapi.CodeUnsupported, "create does not take a version")
		}
		created, err := p.store.create(ctx, cert, material)
		if err != nil {
			return writeError(err)
		}
		return p.recordResponse(created, material, caller)
	}
	uid, err := NormalizeUID(record.ID)
	if err != nil {
		return fail(storageapi.CodeNotFound, "record not found")
	}
	guard := record.Version
	if mutation.IfVersion != nil {
		if guard != 0 && guard != *mutation.IfVersion {
			return fail(storageapi.CodeConflict, "stale version")
		}
		guard = *mutation.IfVersion
	}
	if guard == 0 {
		return fail(storageapi.CodeConflict, "an update requires the current version")
	}
	cert.UID = uid
	cert.Version = guard
	updated, err := p.store.update(ctx, cert, material)
	if err != nil {
		return writeError(err)
	}
	return p.recordResponse(updated, material, caller)
}

// delete answers one delete request.
func (p *Provider) delete(ctx context.Context, req storageapi.Request) storageapi.Response {
	if len(req.Mutations) != 1 {
		return fail(storageapi.CodeUnsupported, "delete requires exactly one mutation")
	}
	mutation := req.Mutations[0]
	if !p.owns(mutation.Collection) {
		return fail(storageapi.CodeNotFound, "unknown collection")
	}
	if err := p.store.Delete(ctx, mutation.ID, mutation.IfVersion); err != nil {
		switch {
		case errors.Is(err, ErrNotFound), errors.Is(err, ErrInvalidUID):
			return fail(storageapi.CodeNotFound, "record not found")
		case errors.Is(err, ErrVersionConflict):
			return fail(storageapi.CodeConflict, "stale version")
		default:
			return fail(storageapi.CodeUnavailable, "certificate record cannot be deleted")
		}
	}
	return storageapi.Response{}
}

// recordResponse encodes a written record and echoes the material the caller
// supplied when the caller holds the secrets grant.
func (p *Provider) recordResponse(cert Cert, material *Material, caller storageapi.Caller) storageapi.Response {
	data, err := json.Marshal(cert)
	if err != nil {
		return fail(storageapi.CodeUnavailable, "certificate record cannot be encoded")
	}
	record := storageapi.Record{ID: cert.UID, Collection: Collection, Version: cert.Version, Data: data}
	if caller.Secrets && material != nil {
		secrets, err := json.Marshal(material)
		if err != nil {
			return fail(storageapi.CodeUnavailable, "certificate material cannot be encoded")
		}
		record.Secrets = secrets
	}
	return storageapi.Response{Record: &record}
}

// secrets opens one sealed envelope and encodes it as Record.Secrets. The
// failure message is deliberately generic so a key or ciphertext error is never
// echoed to a consumer.
func (p *Provider) secrets(sealed string) (json.RawMessage, *storageapi.Response) {
	if sealed == "" {
		return nil, nil
	}
	material, err := p.store.openMaterial(sealed)
	if err != nil {
		response := fail(storageapi.CodeUnavailable, "certificate material cannot be decrypted")
		return nil, &response
	}
	raw, err := json.Marshal(material)
	if err != nil {
		response := fail(storageapi.CodeUnavailable, "certificate material cannot be encoded")
		return nil, &response
	}
	return raw, nil
}

// recordError maps a Store read failure to a storage response.
func recordError(err error) storageapi.Response {
	switch {
	case errors.Is(err, ErrNotFound), errors.Is(err, ErrInvalidUID):
		return fail(storageapi.CodeNotFound, "record not found")
	case errors.Is(err, ErrNoSealer):
		return fail(storageapi.CodeUnavailable, "certificate sealing key is unavailable")
	default:
		return fail(storageapi.CodeUnavailable, "certificate record is unavailable")
	}
}

// writeError maps a Store write failure to a storage response without echoing
// internal state.
func writeError(err error) storageapi.Response {
	switch {
	case errors.Is(err, ErrVersionConflict):
		return fail(storageapi.CodeConflict, "stale version")
	case errors.Is(err, ErrNotFound):
		return fail(storageapi.CodeNotFound, "record not found")
	case errors.Is(err, ErrInvalidUID):
		return fail(storageapi.CodeUnsupported, "invalid certificate uid")
	case errors.Is(err, ErrAlreadyExists):
		return fail(storageapi.CodeConflict, "record already exists")
	case errors.Is(err, ErrNoSealer):
		return fail(storageapi.CodeUnavailable, "certificate sealing key is unavailable")
	case errors.Is(err, ErrInvalidRecord), errors.Is(err, ErrMaterialInPayload):
		return fail(storageapi.CodeUnsupported, "invalid certificate record")
	default:
		return fail(storageapi.CodeUnavailable, "certificate record cannot be written")
	}
}

// fail builds a semantic storage error.
func fail(code, message string) storageapi.Response {
	return storageapi.Response{Error: &storageapi.Error{Code: code, Message: message}}
}
