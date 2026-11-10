package nginxshard

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/storageapi"
)

// Collections owned by this provider.
const (
	// CollectionSites is the nginx-management site collection.
	CollectionSites storageapi.Collection = "nginx-management/sites"
	// CollectionStreams is the nginx-management stream collection.
	CollectionStreams storageapi.Collection = "nginx-management/streams"
	// CollectionAccessLists is the nginx-management access list collection.
	CollectionAccessLists storageapi.Collection = "nginx-management/access_lists"
	// CollectionUpstreams is the nginx-management upstream config collection.
	CollectionUpstreams storageapi.Collection = "nginx-management/upstreams"
)

// Provider exposes the node shard through the storage contract. It is
// stateless apart from the Store, so Serve is safe for concurrent use. The
// shard has no secret columns and never returns Secrets.
type Provider struct {
	store *Store
}

// NewProvider returns a provider over store. store must be non-nil and its
// database must have the shard migrations applied before Serve is used.
func NewProvider(store *Store) *Provider {
	return &Provider{store: store}
}

// Collections implements storageapi.Provider.
func (p *Provider) Collections() []storageapi.Collection {
	return []storageapi.Collection{
		CollectionSites, CollectionStreams, CollectionAccessLists, CollectionUpstreams,
	}
}

// Operations implements storageapi.Provider. The shard supports the record
// operations only; batch is not implemented.
func (p *Provider) Operations() []string {
	return []string{
		storageapi.OpGet, storageapi.OpList, storageapi.OpCount,
		storageapi.OpPut, storageapi.OpDelete,
	}
}

// Serve implements storageapi.Provider.
func (p *Provider) Serve(ctx context.Context, _ storageapi.Caller, req storageapi.Request) (storageapi.Response, error) {
	switch req.Op {
	case storageapi.OpGet:
		return p.get(ctx, req)
	case storageapi.OpList:
		return p.list(ctx, req)
	case storageapi.OpCount:
		return p.count(ctx, req)
	case storageapi.OpPut:
		return p.put(ctx, req)
	case storageapi.OpDelete:
		return p.delete(ctx, req)
	default:
		return fail(storageapi.CodeUnsupported, "operation "+req.Op+" is not supported"), nil
	}
}

// siteFilter is the provider-defined Where JSON of the site collection.
// namespace_id is accepted as an alias for namespace_uid because the
// controller API still calls the external namespace key namespace_id; the shard
// stores the uid form. name_like is accepted as an alias for path_like.
type siteQueryFilter struct {
	UID          string `json:"uid"`
	NamespaceID  string `json:"namespace_id"`
	NamespaceUID string `json:"namespace_uid"`
	PathLike     string `json:"path_like"`
	NameLike     string `json:"name_like"`
}

// namespace returns the selected namespace key.
func (f siteQueryFilter) namespace() string {
	if f.NamespaceUID != "" {
		return f.NamespaceUID
	}
	return f.NamespaceID
}

// path returns the selected path filter.
func (f siteQueryFilter) path() string {
	if f.PathLike != "" {
		return f.PathLike
	}
	return f.NameLike
}

// streamFilter is the provider-defined Where JSON of the stream collection.
type streamQueryFilter struct {
	UID          string `json:"uid"`
	NamespaceID  string `json:"namespace_id"`
	NamespaceUID string `json:"namespace_uid"`
	PathLike     string `json:"path_like"`
	NameLike     string `json:"name_like"`
}

// namespace returns the selected namespace key.
func (f streamQueryFilter) namespace() string {
	if f.NamespaceUID != "" {
		return f.NamespaceUID
	}
	return f.NamespaceID
}

// path returns the selected path filter.
func (f streamQueryFilter) path() string {
	if f.PathLike != "" {
		return f.PathLike
	}
	return f.NameLike
}

// accessListFilter is the provider-defined Where JSON of the access list
// collection.
type accessListQueryFilter struct {
	UID      string `json:"uid"`
	NameLike string `json:"name_like"`
}

// upstreamConfigFilter is the provider-defined Where JSON of the upstream
// collection. name_like is accepted as an alias for socket_like.
type upstreamConfigQueryFilter struct {
	UID        string `json:"uid"`
	SocketLike string `json:"socket_like"`
	NameLike   string `json:"name_like"`
	Enabled    *bool  `json:"enabled"`
}

// socket returns the selected socket filter.
func (f upstreamConfigQueryFilter) socket() string {
	if f.SocketLike != "" {
		return f.SocketLike
	}
	return f.NameLike
}

// get answers storageapi.OpGet.
func (p *Provider) get(ctx context.Context, req storageapi.Request) (storageapi.Response, error) {
	if req.Query == nil {
		return fail(storageapi.CodeUnsupported, "get requires a collection"), nil
	}
	switch req.Query.Collection {
	case CollectionSites:
		site, err := p.store.GetSite(ctx, req.ID)
		if err != nil {
			return lookupError(err), nil
		}
		return singleRecord(CollectionSites, site.UID, site.Version, site)
	case CollectionStreams:
		stream, err := p.store.GetStream(ctx, req.ID)
		if err != nil {
			return lookupError(err), nil
		}
		return singleRecord(CollectionStreams, stream.UID, stream.Version, stream)
	case CollectionAccessLists:
		list, err := p.store.GetAccessList(ctx, req.ID)
		if err != nil {
			return lookupError(err), nil
		}
		return singleRecord(CollectionAccessLists, list.UID, list.Version, list)
	case CollectionUpstreams:
		config, err := p.store.GetUpstreamConfig(ctx, req.ID)
		if err != nil {
			return lookupError(err), nil
		}
		return singleRecord(CollectionUpstreams, config.UID, config.Version, config)
	default:
		return fail(storageapi.CodeNotFound, "unknown collection"), nil
	}
}

// list answers storageapi.OpList.
func (p *Provider) list(ctx context.Context, req storageapi.Request) (storageapi.Response, error) {
	if req.Query == nil {
		return fail(storageapi.CodeUnsupported, "list requires a collection"), nil
	}
	switch req.Query.Collection {
	case CollectionSites:
		var filter siteQueryFilter
		if err := decodeFilter(req.Query.Where, &filter); err != nil {
			return listError(err), nil
		}
		descending, storageErr := sortDescending(req.Query.Sort, "path")
		if storageErr != nil {
			return storageapi.Response{Error: storageErr}, nil
		}
		page, err := p.store.ListSites(ctx, SiteListOptions{
			UID: filter.UID, NamespaceUID: filter.namespace(), PathLike: filter.path(),
			Limit: req.Query.Limit, Cursor: req.Query.Cursor, Descending: descending,
		})
		if err != nil {
			return listError(err), nil
		}
		records := make([]storageapi.Record, 0, len(page.Items))
		for _, item := range page.Items {
			record, err := jsonRecord(CollectionSites, item.UID, item.Version, item)
			if err != nil {
				return fail(storageapi.CodeUnavailable, err.Error()), nil
			}
			records = append(records, record)
		}
		return storageapi.Response{Records: records, Next: page.Next}, nil
	case CollectionStreams:
		var filter streamQueryFilter
		if err := decodeFilter(req.Query.Where, &filter); err != nil {
			return listError(err), nil
		}
		descending, storageErr := sortDescending(req.Query.Sort, "path")
		if storageErr != nil {
			return storageapi.Response{Error: storageErr}, nil
		}
		page, err := p.store.ListStreams(ctx, StreamListOptions{
			UID: filter.UID, NamespaceUID: filter.namespace(), PathLike: filter.path(),
			Limit: req.Query.Limit, Cursor: req.Query.Cursor, Descending: descending,
		})
		if err != nil {
			return listError(err), nil
		}
		records := make([]storageapi.Record, 0, len(page.Items))
		for _, item := range page.Items {
			record, err := jsonRecord(CollectionStreams, item.UID, item.Version, item)
			if err != nil {
				return fail(storageapi.CodeUnavailable, err.Error()), nil
			}
			records = append(records, record)
		}
		return storageapi.Response{Records: records, Next: page.Next}, nil
	case CollectionAccessLists:
		var filter accessListQueryFilter
		if err := decodeFilter(req.Query.Where, &filter); err != nil {
			return listError(err), nil
		}
		descending, storageErr := sortDescending(req.Query.Sort, "slug")
		if storageErr != nil {
			return storageapi.Response{Error: storageErr}, nil
		}
		page, err := p.store.ListAccessLists(ctx, AccessListListOptions{
			UID: filter.UID, NameLike: filter.NameLike,
			Limit: req.Query.Limit, Cursor: req.Query.Cursor, Descending: descending,
		})
		if err != nil {
			return listError(err), nil
		}
		records := make([]storageapi.Record, 0, len(page.Items))
		for _, item := range page.Items {
			record, err := jsonRecord(CollectionAccessLists, item.UID, item.Version, item)
			if err != nil {
				return fail(storageapi.CodeUnavailable, err.Error()), nil
			}
			records = append(records, record)
		}
		return storageapi.Response{Records: records, Next: page.Next}, nil
	case CollectionUpstreams:
		var filter upstreamConfigQueryFilter
		if err := decodeFilter(req.Query.Where, &filter); err != nil {
			return listError(err), nil
		}
		descending, storageErr := sortDescending(req.Query.Sort, "socket")
		if storageErr != nil {
			return storageapi.Response{Error: storageErr}, nil
		}
		page, err := p.store.ListUpstreamConfigs(ctx, UpstreamConfigListOptions{
			UID: filter.UID, Enabled: filter.Enabled, SocketLike: filter.socket(),
			Limit: req.Query.Limit, Cursor: req.Query.Cursor, Descending: descending,
		})
		if err != nil {
			return listError(err), nil
		}
		records := make([]storageapi.Record, 0, len(page.Items))
		for _, item := range page.Items {
			record, err := jsonRecord(CollectionUpstreams, item.UID, item.Version, item)
			if err != nil {
				return fail(storageapi.CodeUnavailable, err.Error()), nil
			}
			records = append(records, record)
		}
		return storageapi.Response{Records: records, Next: page.Next}, nil
	default:
		return fail(storageapi.CodeNotFound, "unknown collection"), nil
	}
}

// count answers storageapi.OpCount.
func (p *Provider) count(ctx context.Context, req storageapi.Request) (storageapi.Response, error) {
	if req.Query == nil {
		return fail(storageapi.CodeUnsupported, "count requires a collection"), nil
	}
	switch req.Query.Collection {
	case CollectionSites:
		var filter siteQueryFilter
		if err := decodeFilter(req.Query.Where, &filter); err != nil {
			return listError(err), nil
		}
		count, err := p.store.CountSites(ctx, SiteListOptions{
			UID: filter.UID, NamespaceUID: filter.namespace(), PathLike: filter.path(),
		})
		if err != nil {
			return listError(err), nil
		}
		return storageapi.Response{Count: count}, nil
	case CollectionStreams:
		var filter streamQueryFilter
		if err := decodeFilter(req.Query.Where, &filter); err != nil {
			return listError(err), nil
		}
		count, err := p.store.CountStreams(ctx, StreamListOptions{
			UID: filter.UID, NamespaceUID: filter.namespace(), PathLike: filter.path(),
		})
		if err != nil {
			return listError(err), nil
		}
		return storageapi.Response{Count: count}, nil
	case CollectionAccessLists:
		var filter accessListQueryFilter
		if err := decodeFilter(req.Query.Where, &filter); err != nil {
			return listError(err), nil
		}
		count, err := p.store.CountAccessLists(ctx, AccessListListOptions{
			UID: filter.UID, NameLike: filter.NameLike,
		})
		if err != nil {
			return listError(err), nil
		}
		return storageapi.Response{Count: count}, nil
	case CollectionUpstreams:
		var filter upstreamConfigQueryFilter
		if err := decodeFilter(req.Query.Where, &filter); err != nil {
			return listError(err), nil
		}
		count, err := p.store.CountUpstreamConfigs(ctx, UpstreamConfigListOptions{
			UID: filter.UID, Enabled: filter.Enabled, SocketLike: filter.socket(),
		})
		if err != nil {
			return listError(err), nil
		}
		return storageapi.Response{Count: count}, nil
	default:
		return fail(storageapi.CodeNotFound, "unknown collection"), nil
	}
}

// put answers storageapi.OpPut. A nil guard with a zero record version creates;
// a non-zero guard updates with the optimistic version check.
func (p *Provider) put(ctx context.Context, req storageapi.Request) (storageapi.Response, error) {
	if len(req.Mutations) != 1 || req.Mutations[0].Record == nil {
		return fail(storageapi.CodeUnsupported, "put requires exactly one mutation with a record"), nil
	}
	mutation := req.Mutations[0]
	guard := mutation.IfVersion
	if guard == nil && mutation.Record.Version > 0 {
		version := mutation.Record.Version
		guard = &version
	}
	switch mutation.Collection {
	case CollectionSites:
		site, err := decodeSiteRecord(*mutation.Record)
		if err != nil {
			return writeError(err), nil
		}
		if guard == nil {
			created, err := p.store.CreateSite(ctx, site)
			if err != nil {
				return writeError(err), nil
			}
			return singleRecord(CollectionSites, created.UID, created.Version, created)
		}
		site.Version = *guard
		updated, err := p.store.UpdateSite(ctx, site)
		if err != nil {
			return writeError(err), nil
		}
		return singleRecord(CollectionSites, updated.UID, updated.Version, updated)
	case CollectionStreams:
		stream, err := decodeStreamRecord(*mutation.Record)
		if err != nil {
			return writeError(err), nil
		}
		if guard == nil {
			created, err := p.store.CreateStream(ctx, stream)
			if err != nil {
				return writeError(err), nil
			}
			return singleRecord(CollectionStreams, created.UID, created.Version, created)
		}
		stream.Version = *guard
		updated, err := p.store.UpdateStream(ctx, stream)
		if err != nil {
			return writeError(err), nil
		}
		return singleRecord(CollectionStreams, updated.UID, updated.Version, updated)
	case CollectionAccessLists:
		list, err := decodeAccessListRecord(*mutation.Record)
		if err != nil {
			return writeError(err), nil
		}
		if guard == nil {
			created, err := p.store.CreateAccessList(ctx, list)
			if err != nil {
				return writeError(err), nil
			}
			return singleRecord(CollectionAccessLists, created.UID, created.Version, created)
		}
		list.Version = *guard
		updated, err := p.store.UpdateAccessList(ctx, list)
		if err != nil {
			return writeError(err), nil
		}
		return singleRecord(CollectionAccessLists, updated.UID, updated.Version, updated)
	case CollectionUpstreams:
		config, err := decodeUpstreamConfigRecord(*mutation.Record)
		if err != nil {
			return writeError(err), nil
		}
		if guard == nil {
			created, err := p.store.CreateUpstreamConfig(ctx, config)
			if err != nil {
				return writeError(err), nil
			}
			return singleRecord(CollectionUpstreams, created.UID, created.Version, created)
		}
		config.Version = *guard
		updated, err := p.store.UpdateUpstreamConfig(ctx, config)
		if err != nil {
			return writeError(err), nil
		}
		return singleRecord(CollectionUpstreams, updated.UID, updated.Version, updated)
	default:
		return fail(storageapi.CodeNotFound, "unknown collection"), nil
	}
}

// delete answers storageapi.OpDelete.
func (p *Provider) delete(ctx context.Context, req storageapi.Request) (storageapi.Response, error) {
	if len(req.Mutations) != 1 {
		return fail(storageapi.CodeUnsupported, "delete requires exactly one mutation"), nil
	}
	mutation := req.Mutations[0]
	switch mutation.Collection {
	case CollectionSites:
		if err := p.store.DeleteSite(ctx, mutation.ID, mutation.IfVersion); err != nil {
			return lookupError(err), nil
		}
		return storageapi.Response{}, nil
	case CollectionStreams:
		if err := p.store.DeleteStream(ctx, mutation.ID, mutation.IfVersion); err != nil {
			return lookupError(err), nil
		}
		return storageapi.Response{}, nil
	case CollectionAccessLists:
		if err := p.store.DeleteAccessList(ctx, mutation.ID, mutation.IfVersion); err != nil {
			return lookupError(err), nil
		}
		return storageapi.Response{}, nil
	case CollectionUpstreams:
		if err := p.store.DeleteUpstreamConfig(ctx, mutation.ID, mutation.IfVersion); err != nil {
			return lookupError(err), nil
		}
		return storageapi.Response{}, nil
	default:
		return fail(storageapi.CodeNotFound, "unknown collection"), nil
	}
}

// decodeSiteRecord turns a storage record into a site input. The record ID is
// the external uid; node-local version and timestamps are always owned by the
// store.
func decodeSiteRecord(record storageapi.Record) (Site, error) {
	var site Site
	if len(record.Data) > 0 {
		if err := json.Unmarshal(record.Data, &site); err != nil {
			return Site{}, fmt.Errorf("%w: decode site: %v", ErrInvalidRecord, err)
		}
	}
	uid, err := recordUID(record, site.UID)
	if err != nil {
		return Site{}, err
	}
	site.UID = uid
	site.Version = 0
	site.CreatedAt = time.Time{}
	site.UpdatedAt = time.Time{}
	return site, nil
}

// decodeStreamRecord turns a storage record into a stream input.
func decodeStreamRecord(record storageapi.Record) (Stream, error) {
	var stream Stream
	if len(record.Data) > 0 {
		if err := json.Unmarshal(record.Data, &stream); err != nil {
			return Stream{}, fmt.Errorf("%w: decode stream: %v", ErrInvalidRecord, err)
		}
	}
	uid, err := recordUID(record, stream.UID)
	if err != nil {
		return Stream{}, err
	}
	stream.UID = uid
	stream.Version = 0
	stream.CreatedAt = time.Time{}
	stream.UpdatedAt = time.Time{}
	return stream, nil
}

// decodeAccessListRecord turns a storage record into an access list input.
func decodeAccessListRecord(record storageapi.Record) (AccessList, error) {
	var list AccessList
	if len(record.Data) > 0 {
		if err := json.Unmarshal(record.Data, &list); err != nil {
			return AccessList{}, fmt.Errorf("%w: decode access list: %v", ErrInvalidRecord, err)
		}
	}
	uid, err := recordUID(record, list.UID)
	if err != nil {
		return AccessList{}, err
	}
	list.UID = uid
	list.Version = 0
	list.CreatedAt = time.Time{}
	list.UpdatedAt = time.Time{}
	return list, nil
}

// decodeUpstreamConfigRecord turns a storage record into an upstream config
// input.
func decodeUpstreamConfigRecord(record storageapi.Record) (UpstreamConfig, error) {
	var config UpstreamConfig
	if len(record.Data) > 0 {
		if err := json.Unmarshal(record.Data, &config); err != nil {
			return UpstreamConfig{}, fmt.Errorf("%w: decode upstream config: %v", ErrInvalidRecord, err)
		}
	}
	uid, err := recordUID(record, config.UID)
	if err != nil {
		return UpstreamConfig{}, err
	}
	config.UID = uid
	config.Version = 0
	config.CreatedAt = time.Time{}
	config.UpdatedAt = time.Time{}
	return config, nil
}

// recordUID resolves the external identity of a write. An empty record ID and
// empty payload uid means the store generates one. A disagreement between the
// two is a payload error.
func recordUID(record storageapi.Record, payloadUID string) (string, error) {
	if record.ID == "" {
		if payloadUID == "" {
			return "", nil
		}
		return normalizeUID(payloadUID)
	}
	recordUID, err := normalizeUID(record.ID)
	if err != nil {
		return "", err
	}
	if payloadUID == "" {
		return recordUID, nil
	}
	normalizedPayload, err := normalizeUID(payloadUID)
	if err != nil {
		return "", err
	}
	if normalizedPayload != recordUID {
		return "", fmt.Errorf("%w: record id %q does not match payload uid %q", ErrInvalidRecord, record.ID, payloadUID)
	}
	return recordUID, nil
}

// singleRecord renders one record response.
func singleRecord(collection storageapi.Collection, uid string, version uint64, value any) (storageapi.Response, error) {
	record, err := jsonRecord(collection, uid, version, value)
	if err != nil {
		return fail(storageapi.CodeUnavailable, err.Error()), nil
	}
	return storageapi.Response{Record: &record}, nil
}

// jsonRecord encodes a typed record as the provider's Data JSON.
func jsonRecord(collection storageapi.Collection, uid string, version uint64, value any) (storageapi.Record, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return storageapi.Record{}, fmt.Errorf("nginxshard: encode %s record: %w", collection, err)
	}
	return storageapi.Record{ID: uid, Collection: collection, Version: version, Data: data}, nil
}

// decodeFilter decodes a provider-defined Where document. Unknown fields are
// ignored, as the storage contract requires.
func decodeFilter(where json.RawMessage, target any) error {
	if len(where) == 0 {
		return nil
	}
	if err := json.Unmarshal(where, target); err != nil {
		return fmt.Errorf("%w: decode filter: %v", ErrInvalidRecord, err)
	}
	return nil
}

// sortDescending validates the contract's sort list against a collection's
// single stable ordering field.
func sortDescending(sorts []storageapi.Sort, field string) (bool, *storageapi.Error) {
	if len(sorts) == 0 {
		return false, nil
	}
	if len(sorts) > 1 {
		return false, &storageapi.Error{Code: storageapi.CodeUnsupported, Message: "only one sort field is supported"}
	}
	if sorts[0].Field != field {
		return false, &storageapi.Error{
			Code:    storageapi.CodeUnsupported,
			Message: "sort field " + sorts[0].Field + " is not supported",
		}
	}
	return sorts[0].Desc, nil
}

// lookupError maps a store error from a get or delete to the contract code.
func lookupError(err error) storageapi.Response {
	switch {
	case errors.Is(err, ErrNotFound), errors.Is(err, ErrInvalidUID):
		return fail(storageapi.CodeNotFound, "record not found")
	case errors.Is(err, ErrVersionConflict), errors.Is(err, ErrDuplicate):
		return fail(storageapi.CodeConflict, err.Error())
	case errors.Is(err, ErrInvalidRecord):
		return fail(storageapi.CodeUnsupported, err.Error())
	default:
		return fail(storageapi.CodeUnavailable, err.Error())
	}
}

// writeError maps a store error from a put to the contract code.
func writeError(err error) storageapi.Response {
	switch {
	case errors.Is(err, ErrNotFound):
		return fail(storageapi.CodeNotFound, "record not found")
	case errors.Is(err, ErrVersionConflict), errors.Is(err, ErrDuplicate):
		return fail(storageapi.CodeConflict, err.Error())
	case errors.Is(err, ErrInvalidUID), errors.Is(err, ErrInvalidRecord):
		return fail(storageapi.CodeUnsupported, err.Error())
	default:
		return fail(storageapi.CodeUnavailable, err.Error())
	}
}

// listError maps a store error from a list or count to the contract code.
func listError(err error) storageapi.Response {
	switch {
	case errors.Is(err, ErrInvalidUID), errors.Is(err, ErrInvalidRecord), errors.Is(err, ErrInvalidCursor):
		return fail(storageapi.CodeUnsupported, err.Error())
	default:
		return fail(storageapi.CodeUnavailable, err.Error())
	}
}

// fail returns a semantic failure response.
func fail(code, message string) storageapi.Response {
	return storageapi.Response{Error: &storageapi.Error{Code: code, Message: message}}
}
