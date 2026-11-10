package nginxshard

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"sync"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/storageapi"
)

// testCaller is the provider caller for tests.
var testCaller = storageapi.Caller{Module: "test"}

// serve runs one request and fails on a transport error.
func serve(t *testing.T, provider *Provider, req storageapi.Request) storageapi.Response {
	t.Helper()
	resp, err := provider.Serve(context.Background(), testCaller, req)
	if err != nil {
		t.Fatalf("Serve(%s): %v", req.Op, err)
	}
	return resp
}

// mustJSON encodes a value for Record.Data.
func mustJSON(t *testing.T, value any) json.RawMessage {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	return data
}

// wantErrorCode fails unless the response carries the expected contract code.
func wantErrorCode(t *testing.T, resp storageapi.Response, code string) {
	t.Helper()
	if resp.Error == nil {
		t.Fatalf("response has no error, want code %q", code)
	}
	if resp.Error.Code != code {
		t.Fatalf("error code = %q, want %q (%s)", resp.Error.Code, code, resp.Error.Message)
	}
}

// createSite creates one site through the provider and returns its record.
func createSite(t *testing.T, provider *Provider, site Site) storageapi.Record {
	t.Helper()
	resp := serve(t, provider, storageapi.Request{
		Op: storageapi.OpPut,
		Mutations: []storageapi.Mutation{{
			Collection: CollectionSites, Op: storageapi.OpPut,
			Record: &storageapi.Record{Collection: CollectionSites, Data: mustJSON(t, site)},
		}},
	})
	if resp.Error != nil {
		t.Fatalf("create site: %s: %s", resp.Error.Code, resp.Error.Message)
	}
	if resp.Record == nil {
		t.Fatal("create site returned no record")
	}
	return *resp.Record
}

func TestProviderCollectionsAndOperations(t *testing.T) {
	provider := NewProvider(New(nil))
	want := []storageapi.Collection{
		CollectionSites, CollectionStreams, CollectionAccessLists, CollectionUpstreams,
	}
	if got := provider.Collections(); !reflect.DeepEqual(got, want) {
		t.Fatalf("Collections = %v, want %v", got, want)
	}
	operations := make(map[string]bool)
	for _, operation := range provider.Operations() {
		operations[operation] = true
	}
	for _, operation := range []string{storageapi.OpGet, storageapi.OpList, storageapi.OpCount, storageapi.OpPut, storageapi.OpDelete} {
		if !operations[operation] {
			t.Errorf("Operations is missing %s", operation)
		}
	}
	if operations[storageapi.OpBatch] {
		t.Error("Operations advertises batch, which the shard does not implement")
	}
}

func TestProviderCRUD(t *testing.T) {
	store, _ := newTestStore(t)
	provider := NewProvider(store)

	created := createSite(t, provider, Site{Path: "/provider-a", Description: "one"})
	if created.ID == "" || created.Version != 1 {
		t.Fatalf("created record = %+v", created)
	}
	var createdSite Site
	if err := json.Unmarshal(created.Data, &createdSite); err != nil {
		t.Fatalf("decode created data: %v", err)
	}
	if createdSite.UID != created.ID {
		t.Fatalf("data uid = %q, record id = %q", createdSite.UID, created.ID)
	}

	get := serve(t, provider, storageapi.Request{
		Op: storageapi.OpGet, ID: created.ID,
		Query: &storageapi.Query{Collection: CollectionSites},
	})
	if get.Error != nil || get.Record == nil {
		t.Fatalf("get = %+v", get)
	}
	if get.Record.Version != 1 || get.Record.ID != created.ID {
		t.Fatalf("get record = %+v", get.Record)
	}

	list := serve(t, provider, storageapi.Request{
		Op: storageapi.OpList, Query: &storageapi.Query{Collection: CollectionSites, Limit: 10},
	})
	if list.Error != nil || len(list.Records) != 1 || list.Next != "" {
		t.Fatalf("list = %+v", list)
	}
	count := serve(t, provider, storageapi.Request{
		Op: storageapi.OpCount, Query: &storageapi.Query{Collection: CollectionSites},
	})
	if count.Error != nil || count.Count != 1 {
		t.Fatalf("count = %+v", count)
	}

	updated := serve(t, provider, storageapi.Request{
		Op: storageapi.OpPut,
		Mutations: []storageapi.Mutation{{
			Collection: CollectionSites, Op: storageapi.OpPut,
			Record: &storageapi.Record{
				ID: created.ID, Collection: CollectionSites, Version: 1,
				Data: mustJSON(t, Site{Path: "/provider-a", Description: "two"}),
			},
		}},
	})
	if updated.Error != nil || updated.Record == nil || updated.Record.Version != 2 {
		t.Fatalf("update = %+v", updated)
	}
	var updatedSite Site
	if err := json.Unmarshal(updated.Record.Data, &updatedSite); err != nil {
		t.Fatalf("decode updated data: %v", err)
	}
	if updatedSite.Description != "two" {
		t.Fatalf("updated description = %q", updatedSite.Description)
	}

	stale := serve(t, provider, storageapi.Request{
		Op: storageapi.OpPut,
		Mutations: []storageapi.Mutation{{
			Collection: CollectionSites, Op: storageapi.OpPut,
			Record: &storageapi.Record{
				ID: created.ID, Collection: CollectionSites, Version: 1,
				Data: mustJSON(t, Site{Path: "/provider-a", Description: "stale"}),
			},
		}},
	})
	wantErrorCode(t, stale, storageapi.CodeConflict)

	missing := serve(t, provider, storageapi.Request{
		Op: storageapi.OpGet, ID: mustUID(t),
		Query: &storageapi.Query{Collection: CollectionSites},
	})
	wantErrorCode(t, missing, storageapi.CodeNotFound)

	staleDelete := serve(t, provider, storageapi.Request{
		Op: storageapi.OpDelete,
		Mutations: []storageapi.Mutation{{
			Collection: CollectionSites, Op: storageapi.OpDelete, ID: created.ID,
			IfVersion: versionPtr(1),
		}},
	})
	wantErrorCode(t, staleDelete, storageapi.CodeConflict)
	guard := uint64(2)
	deleted := serve(t, provider, storageapi.Request{
		Op: storageapi.OpDelete,
		Mutations: []storageapi.Mutation{{
			Collection: CollectionSites, Op: storageapi.OpDelete, ID: created.ID, IfVersion: &guard,
		}},
	})
	if deleted.Error != nil || deleted.Record != nil {
		t.Fatalf("delete = %+v", deleted)
	}
	gone := serve(t, provider, storageapi.Request{
		Op: storageapi.OpGet, ID: created.ID,
		Query: &storageapi.Query{Collection: CollectionSites},
	})
	wantErrorCode(t, gone, storageapi.CodeNotFound)

	updateMissing := serve(t, provider, storageapi.Request{
		Op: storageapi.OpPut,
		Mutations: []storageapi.Mutation{{
			Collection: CollectionSites, Op: storageapi.OpPut,
			Record: &storageapi.Record{
				ID: mustUID(t), Collection: CollectionSites, Version: 1,
				Data: mustJSON(t, Site{Path: "/provider-missing"}),
			},
		}},
	})
	wantErrorCode(t, updateMissing, storageapi.CodeNotFound)
}

func TestProviderAllCollections(t *testing.T) {
	store, _ := newTestStore(t)
	provider := NewProvider(store)

	cases := []struct {
		name       string
		collection storageapi.Collection
		data       any
	}{
		{"streams", CollectionStreams, Stream{Path: "/provider-stream"}},
		{"access lists", CollectionAccessLists, AccessList{Name: "admins", Slug: "admins"}},
		{"upstreams", CollectionUpstreams, UpstreamConfig{Socket: "10.0.0.9:80", Enabled: true}},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			created := serve(t, provider, storageapi.Request{
				Op: storageapi.OpPut,
				Mutations: []storageapi.Mutation{{
					Collection: testCase.collection, Op: storageapi.OpPut,
					Record: &storageapi.Record{Collection: testCase.collection, Data: mustJSON(t, testCase.data)},
				}},
			})
			if created.Error != nil || created.Record == nil || created.Record.Version != 1 {
				t.Fatalf("create = %+v", created)
			}
			get := serve(t, provider, storageapi.Request{
				Op: storageapi.OpGet, ID: created.Record.ID,
				Query: &storageapi.Query{Collection: testCase.collection},
			})
			if get.Error != nil || get.Record == nil || get.Record.ID != created.Record.ID {
				t.Fatalf("get = %+v", get)
			}
			count := serve(t, provider, storageapi.Request{
				Op: storageapi.OpCount, Query: &storageapi.Query{Collection: testCase.collection},
			})
			if count.Error != nil || count.Count != 1 {
				t.Fatalf("count = %+v", count)
			}
			deleted := serve(t, provider, storageapi.Request{
				Op: storageapi.OpDelete,
				Mutations: []storageapi.Mutation{{
					Collection: testCase.collection, Op: storageapi.OpDelete, ID: created.Record.ID,
				}},
			})
			if deleted.Error != nil {
				t.Fatalf("delete = %+v", deleted)
			}
		})
	}
}

func TestProviderRejectsForeignCollection(t *testing.T) {
	store, _ := newTestStore(t)
	provider := NewProvider(store)
	foreign := storageapi.Collection("nginx-management/unknown")

	for _, op := range []string{storageapi.OpGet, storageapi.OpList, storageapi.OpCount} {
		resp := serve(t, provider, storageapi.Request{
			Op: op, ID: mustUID(t), Query: &storageapi.Query{Collection: foreign},
		})
		wantErrorCode(t, resp, storageapi.CodeNotFound)
	}
	resp := serve(t, provider, storageapi.Request{
		Op: storageapi.OpPut,
		Mutations: []storageapi.Mutation{{
			Collection: foreign, Op: storageapi.OpPut,
			Record: &storageapi.Record{Collection: foreign, Data: json.RawMessage("{}")},
		}},
	})
	wantErrorCode(t, resp, storageapi.CodeNotFound)
	resp = serve(t, provider, storageapi.Request{
		Op:        storageapi.OpDelete,
		Mutations: []storageapi.Mutation{{Collection: foreign, Op: storageapi.OpDelete, ID: mustUID(t)}},
	})
	wantErrorCode(t, resp, storageapi.CodeNotFound)

	resp = serve(t, provider, storageapi.Request{Op: storageapi.OpBatch})
	wantErrorCode(t, resp, storageapi.CodeUnsupported)
	resp = serve(t, provider, storageapi.Request{Op: "frobnicate"})
	wantErrorCode(t, resp, storageapi.CodeUnsupported)
	resp = serve(t, provider, storageapi.Request{Op: storageapi.OpGet, ID: mustUID(t)})
	wantErrorCode(t, resp, storageapi.CodeUnsupported)
	resp = serve(t, provider, storageapi.Request{
		Op:    storageapi.OpList,
		Query: &storageapi.Query{Collection: CollectionSites, Where: json.RawMessage("{bad")},
	})
	wantErrorCode(t, resp, storageapi.CodeUnsupported)
	resp = serve(t, provider, storageapi.Request{
		Op: storageapi.OpList,
		Query: &storageapi.Query{
			Collection: CollectionSites,
			Sort:       []storageapi.Sort{{Field: "description"}},
		},
	})
	wantErrorCode(t, resp, storageapi.CodeUnsupported)
	resp = serve(t, provider, storageapi.Request{
		Op: storageapi.OpList,
		Query: &storageapi.Query{
			Collection: CollectionSites, Cursor: "not-a-cursor!",
		},
	})
	wantErrorCode(t, resp, storageapi.CodeUnsupported)
}

func TestProviderFiltersSortAndCursor(t *testing.T) {
	store, _ := newTestStore(t)
	provider := NewProvider(store)
	for _, item := range []struct{ path, namespace string }{
		{"/c", "ns-2"}, {"/a", "ns-1"}, {"/b", "ns-1"}, {"/d", "ns-2"},
	} {
		createSite(t, provider, Site{Path: item.path, NamespaceUID: item.namespace})
	}

	namespaceWhere := mustJSON(t, map[string]string{"namespace_id": "NS-1"})
	page := serve(t, provider, storageapi.Request{
		Op: storageapi.OpList,
		Query: &storageapi.Query{
			Collection: CollectionSites, Where: namespaceWhere, Limit: 10,
		},
	})
	if page.Error != nil || len(page.Records) != 2 {
		t.Fatalf("namespace list = %+v", page)
	}
	firstPath := decodeSitePath(t, page.Records[0])
	if firstPath != "/a" {
		t.Fatalf("first namespace path = %q, want /a", firstPath)
	}
	count := serve(t, provider, storageapi.Request{
		Op:    storageapi.OpCount,
		Query: &storageapi.Query{Collection: CollectionSites, Where: namespaceWhere},
	})
	if count.Error != nil || count.Count != 2 {
		t.Fatalf("namespace count = %+v", count)
	}

	pathWhere := mustJSON(t, map[string]string{"path_like": "/c"})
	page = serve(t, provider, storageapi.Request{
		Op:    storageapi.OpList,
		Query: &storageapi.Query{Collection: CollectionSites, Where: pathWhere},
	})
	if page.Error != nil || len(page.Records) != 1 {
		t.Fatalf("path list = %+v", page)
	}
	uidWhere := mustJSON(t, map[string]string{"uid": page.Records[0].ID})
	page = serve(t, provider, storageapi.Request{
		Op:    storageapi.OpList,
		Query: &storageapi.Query{Collection: CollectionSites, Where: uidWhere},
	})
	if page.Error != nil || len(page.Records) != 1 || page.Records[0].ID != decodeSiteUID(t, page.Records[0]) {
		t.Fatalf("uid list = %+v", page)
	}

	descending := serve(t, provider, storageapi.Request{
		Op: storageapi.OpList,
		Query: &storageapi.Query{
			Collection: CollectionSites, Limit: 2,
			Sort: []storageapi.Sort{{Field: "path", Desc: true}},
		},
	})
	if descending.Error != nil || len(descending.Records) != 2 || descending.Next == "" {
		t.Fatalf("descending page 1 = %+v", descending)
	}
	if got := decodeSitePath(t, descending.Records[0]); got != "/d" {
		t.Fatalf("descending first path = %q, want /d", got)
	}
	next := serve(t, provider, storageapi.Request{
		Op: storageapi.OpList,
		Query: &storageapi.Query{
			Collection: CollectionSites, Limit: 2, Cursor: descending.Next,
			Sort: []storageapi.Sort{{Field: "path", Desc: true}},
		},
	})
	if next.Error != nil || len(next.Records) != 2 || next.Next != "" {
		t.Fatalf("descending page 2 = %+v", next)
	}
	if got := decodeSitePath(t, next.Records[0]); got != "/b" {
		t.Fatalf("descending second page first path = %q, want /b", got)
	}
}

func TestProviderConcurrentWrites(t *testing.T) {
	store, _ := newTestStore(t)
	provider := NewProvider(store)
	const workers = 8
	var wait sync.WaitGroup
	errs := make([]error, workers)
	payloads := make([]json.RawMessage, workers)
	for index := 0; index < workers; index++ {
		payloads[index] = mustJSON(t, Site{Path: fmt.Sprintf("/concurrent-%d", index)})
	}
	for index := 0; index < workers; index++ {
		wait.Add(1)
		go func(index int) {
			defer wait.Done()
			resp, err := provider.Serve(context.Background(), testCaller, storageapi.Request{
				Op: storageapi.OpPut,
				Mutations: []storageapi.Mutation{{
					Collection: CollectionSites, Op: storageapi.OpPut,
					Record: &storageapi.Record{
						Collection: CollectionSites,
						Data:       payloads[index],
					},
				}},
			})
			if err != nil {
				errs[index] = err
				return
			}
			if resp.Error != nil {
				errs[index] = fmt.Errorf("%s: %s", resp.Error.Code, resp.Error.Message)
			}
		}(index)
	}
	wait.Wait()
	for index, err := range errs {
		if err != nil {
			t.Fatalf("concurrent write %d: %v", index, err)
		}
	}
	count := serve(t, provider, storageapi.Request{
		Op: storageapi.OpCount, Query: &storageapi.Query{Collection: CollectionSites},
	})
	if count.Error != nil || count.Count != workers {
		t.Fatalf("count after concurrent writes = %+v", count)
	}
}

// decodeSitePath returns the path field of a site record.
func decodeSitePath(t *testing.T, record storageapi.Record) string {
	t.Helper()
	var site Site
	if err := json.Unmarshal(record.Data, &site); err != nil {
		t.Fatalf("decode site: %v", err)
	}
	return site.Path
}

// decodeSiteUID returns the uid field of a site record.
func decodeSiteUID(t *testing.T, record storageapi.Record) string {
	t.Helper()
	var site Site
	if err := json.Unmarshal(record.Data, &site); err != nil {
		t.Fatalf("decode site: %v", err)
	}
	return site.UID
}
func TestProviderFiltersOnOtherCollections(t *testing.T) {
	store, _ := newTestStore(t)
	provider := NewProvider(store)

	for _, item := range []struct {
		socket  string
		enabled bool
	}{
		{"10.0.0.1:80", true}, {"10.0.0.2:80", true}, {"10.0.0.3:80", false},
	} {
		resp := serve(t, provider, storageapi.Request{
			Op: storageapi.OpPut,
			Mutations: []storageapi.Mutation{{
				Collection: CollectionUpstreams, Op: storageapi.OpPut,
				Record: &storageapi.Record{
					Collection: CollectionUpstreams,
					Data:       mustJSON(t, UpstreamConfig{Socket: item.socket, Enabled: item.enabled}),
				},
			}},
		})
		if resp.Error != nil {
			t.Fatalf("create upstream %s: %+v", item.socket, resp)
		}
	}
	enabledWhere := mustJSON(t, map[string]any{"enabled": true})
	page := serve(t, provider, storageapi.Request{
		Op:    storageapi.OpList,
		Query: &storageapi.Query{Collection: CollectionUpstreams, Where: enabledWhere},
	})
	if page.Error != nil || len(page.Records) != 2 {
		t.Fatalf("enabled upstream list = %+v", page)
	}
	if got := decodeSocket(t, page.Records[0]); got != "10.0.0.1:80" {
		t.Fatalf("first enabled socket = %q, want 10.0.0.1:80", got)
	}
	count := serve(t, provider, storageapi.Request{
		Op:    storageapi.OpCount,
		Query: &storageapi.Query{Collection: CollectionUpstreams, Where: enabledWhere},
	})
	if count.Error != nil || count.Count != 2 {
		t.Fatalf("enabled upstream count = %+v", count)
	}

	for _, item := range []struct{ name, slug string }{
		{"Admins", "admins"}, {"Users", "users"},
	} {
		resp := serve(t, provider, storageapi.Request{
			Op: storageapi.OpPut,
			Mutations: []storageapi.Mutation{{
				Collection: CollectionAccessLists, Op: storageapi.OpPut,
				Record: &storageapi.Record{
					Collection: CollectionAccessLists,
					Data:       mustJSON(t, AccessList{Name: item.name, Slug: item.slug}),
				},
			}},
		})
		if resp.Error != nil {
			t.Fatalf("create access list %s: %+v", item.slug, resp)
		}
	}
	nameWhere := mustJSON(t, map[string]string{"name_like": "admin"})
	page = serve(t, provider, storageapi.Request{
		Op:    storageapi.OpList,
		Query: &storageapi.Query{Collection: CollectionAccessLists, Where: nameWhere},
	})
	if page.Error != nil || len(page.Records) != 1 {
		t.Fatalf("access list name filter = %+v", page)
	}
}

// decodeSocket returns the socket field of an upstream record.
func decodeSocket(t *testing.T, record storageapi.Record) string {
	t.Helper()
	var config UpstreamConfig
	if err := json.Unmarshal(record.Data, &config); err != nil {
		t.Fatalf("decode upstream config: %v", err)
	}
	return config.Socket
}
