package nginxshard

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

// versionPtr returns a pointer to a version for delete guards.
func versionPtr(version uint64) *uint64 {
	return &version
}

func TestSiteCRUD(t *testing.T) {
	store, _ := newTestStore(t)
	ctx := context.Background()

	created, err := store.CreateSite(ctx, Site{
		Path:          "/etc/nginx/sites-available/example",
		NamespaceUID:  " NS-1 ",
		Description:   "example site",
		Advanced:      true,
		RemoteEnabled: true,
		ManagedBy:     "ingress:demo",
		SyncNodeIDs:   []uint64{2, 3},
	})
	if err != nil {
		t.Fatalf("CreateSite: %v", err)
	}
	if created.UID == "" {
		t.Fatal("CreateSite returned an empty uid")
	}
	if created.Version != 1 {
		t.Fatalf("created version = %d, want 1", created.Version)
	}
	if created.NamespaceUID != "ns-1" {
		t.Fatalf("namespace uid = %q, want ns-1", created.NamespaceUID)
	}
	if created.CreatedAt.Location() != time.UTC {
		t.Fatalf("created_at location = %v, want UTC", created.CreatedAt.Location())
	}
	if !created.CreatedAt.Equal(created.UpdatedAt) {
		t.Fatalf("created_at %v != updated_at %v", created.CreatedAt, created.UpdatedAt)
	}

	got, err := store.GetSite(ctx, created.UID)
	if err != nil {
		t.Fatalf("GetSite: %v", err)
	}
	if !reflect.DeepEqual(created, got) {
		t.Fatalf("GetSite = %+v, want %+v", got, created)
	}

	got.Description = "updated description"
	got.SyncNodeIDs = []uint64{4}
	updated, err := store.UpdateSite(ctx, got)
	if err != nil {
		t.Fatalf("UpdateSite: %v", err)
	}
	if updated.Version != 2 {
		t.Fatalf("updated version = %d, want 2", updated.Version)
	}
	if updated.Description != "updated description" || !reflect.DeepEqual(updated.SyncNodeIDs, []uint64{4}) {
		t.Fatalf("updated record = %+v", updated)
	}
	if !updated.CreatedAt.Equal(created.CreatedAt) {
		t.Fatalf("updated created_at = %v, want %v", updated.CreatedAt, created.CreatedAt)
	}
	if updated.UpdatedAt.Before(created.UpdatedAt) {
		t.Fatalf("updated_at moved backwards: %v < %v", updated.UpdatedAt, created.UpdatedAt)
	}

	if err := store.DeleteSite(ctx, updated.UID, versionPtr(1)); !errors.Is(err, ErrVersionConflict) {
		t.Fatalf("stale DeleteSite = %v, want ErrVersionConflict", err)
	}
	if err := store.DeleteSite(ctx, updated.UID, versionPtr(2)); err != nil {
		t.Fatalf("DeleteSite: %v", err)
	}
	if _, err := store.GetSite(ctx, updated.UID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetSite after delete = %v, want ErrNotFound", err)
	}
	if err := store.DeleteSite(ctx, updated.UID, nil); !errors.Is(err, ErrNotFound) {
		t.Fatalf("DeleteSite after delete = %v, want ErrNotFound", err)
	}
}

func TestSiteVersionConflict(t *testing.T) {
	store, _ := newTestStore(t)
	ctx := context.Background()
	created, err := store.CreateSite(ctx, testSite("/a"))
	if err != nil {
		t.Fatalf("CreateSite: %v", err)
	}
	stale := created
	stale.Version = 7
	if _, err := store.UpdateSite(ctx, stale); !errors.Is(err, ErrVersionConflict) {
		t.Fatalf("UpdateSite with stale version = %v, want ErrVersionConflict", err)
	}
	unguarded := created
	unguarded.Version = 0
	if _, err := store.UpdateSite(ctx, unguarded); !errors.Is(err, ErrInvalidRecord) {
		t.Fatalf("UpdateSite without version = %v, want ErrInvalidRecord", err)
	}
	missing := created
	missing.UID = mustUID(t)
	missing.Version = 1
	if _, err := store.UpdateSite(ctx, missing); !errors.Is(err, ErrNotFound) {
		t.Fatalf("UpdateSite of missing record = %v, want ErrNotFound", err)
	}
}

func TestSiteUniqueKeys(t *testing.T) {
	store, _ := newTestStore(t)
	ctx := context.Background()
	uid := mustUID(t)
	if _, err := store.CreateSite(ctx, Site{UID: uid, Path: "/a"}); err != nil {
		t.Fatalf("CreateSite: %v", err)
	}
	if _, err := store.CreateSite(ctx, Site{UID: uid, Path: "/b"}); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("duplicate uid = %v, want ErrDuplicate", err)
	}
	if _, err := store.CreateSite(ctx, Site{Path: "/a"}); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("duplicate path = %v, want ErrDuplicate", err)
	}
	if _, err := store.CreateSite(ctx, Site{Path: "  "}); !errors.Is(err, ErrInvalidRecord) {
		t.Fatalf("blank path = %v, want ErrInvalidRecord", err)
	}
}

func TestStreamCRUD(t *testing.T) {
	store, _ := newTestStore(t)
	ctx := context.Background()
	created, err := store.CreateStream(ctx, Stream{
		Path: "/etc/nginx/streams/example", NamespaceUID: "NS-2",
		Advanced: true, RemoteEnabled: true, SyncNodeIDs: []uint64{1},
	})
	if err != nil {
		t.Fatalf("CreateStream: %v", err)
	}
	got, err := store.GetStream(ctx, created.UID)
	if err != nil {
		t.Fatalf("GetStream: %v", err)
	}
	if got.NamespaceUID != "ns-2" || got.Version != 1 || !got.Advanced || !got.RemoteEnabled {
		t.Fatalf("GetStream = %+v", got)
	}
	if _, err := store.CreateStream(ctx, Stream{Path: created.Path}); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("duplicate stream path = %v, want ErrDuplicate", err)
	}
	got.Advanced = false
	updated, err := store.UpdateStream(ctx, got)
	if err != nil {
		t.Fatalf("UpdateStream: %v", err)
	}
	if updated.Version != 2 || updated.Advanced {
		t.Fatalf("updated stream = %+v", updated)
	}
	if err := store.DeleteStream(ctx, updated.UID, versionPtr(1)); !errors.Is(err, ErrVersionConflict) {
		t.Fatalf("stale DeleteStream = %v, want ErrVersionConflict", err)
	}
	if err := store.DeleteStream(ctx, updated.UID, versionPtr(2)); err != nil {
		t.Fatalf("DeleteStream: %v", err)
	}
}

func TestAccessListCRUD(t *testing.T) {
	store, _ := newTestStore(t)
	ctx := context.Background()
	first, err := store.CreateAccessList(ctx, AccessList{
		Name: " admins ", Slug: " admins ",
		Rules: []AccessRule{{Type: AccessRuleAllow, Value: "127.0.0.1"}},
	})
	if err != nil {
		t.Fatalf("CreateAccessList: %v", err)
	}
	if first.Name != "admins" || first.Slug != "admins" {
		t.Fatalf("normalized list = %+v", first)
	}
	if first.Fallback != FallbackDeny {
		t.Fatalf("fallback = %q, want %q", first.Fallback, FallbackDeny)
	}
	second, err := store.CreateAccessList(ctx, AccessList{
		Name: "users", Slug: "users",
		Rules: []AccessRule{{Type: AccessRuleRef, RefUID: first.UID}},
	})
	if err != nil {
		t.Fatalf("CreateAccessList with ref rule: %v", err)
	}
	got, err := store.GetAccessList(ctx, second.UID)
	if err != nil {
		t.Fatalf("GetAccessList: %v", err)
	}
	if len(got.Rules) != 1 || got.Rules[0].RefUID != first.UID {
		t.Fatalf("ref rule = %+v", got.Rules)
	}
	if _, err := store.CreateAccessList(ctx, AccessList{
		Name: "bad", Slug: "bad", Rules: []AccessRule{{Type: "drop"}},
	}); !errors.Is(err, ErrInvalidRecord) {
		t.Fatalf("invalid rule type = %v, want ErrInvalidRecord", err)
	}
	if _, err := store.CreateAccessList(ctx, AccessList{
		Name: "bad", Slug: "bad-2", Rules: []AccessRule{{Type: AccessRuleRef}},
	}); !errors.Is(err, ErrInvalidRecord) {
		t.Fatalf("ref rule without ref_uid = %v, want ErrInvalidRecord", err)
	}
	if _, err := store.CreateAccessList(ctx, AccessList{
		Name: "bad", Slug: "bad-3", Rules: []AccessRule{{Type: AccessRuleRef, RefUID: "not-a-uuid"}},
	}); !errors.Is(err, ErrInvalidUID) {
		t.Fatalf("ref rule with invalid ref_uid = %v, want ErrInvalidUID", err)
	}
	if _, err := store.CreateAccessList(ctx, AccessList{Name: "other", Slug: "admins"}); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("duplicate slug = %v, want ErrDuplicate", err)
	}

	first.Fallback = FallbackAllow
	first.Rules = append(first.Rules, AccessRule{Type: AccessRuleDeny, Value: "10.0.0.1"})
	updated, err := store.UpdateAccessList(ctx, first)
	if err != nil {
		t.Fatalf("UpdateAccessList: %v", err)
	}
	if updated.Version != 2 || updated.Fallback != FallbackAllow || len(updated.Rules) != 2 {
		t.Fatalf("updated list = %+v", updated)
	}
	if err := store.DeleteAccessList(ctx, updated.UID, versionPtr(updated.Version)); err != nil {
		t.Fatalf("DeleteAccessList: %v", err)
	}
}

func TestUpstreamConfigCRUD(t *testing.T) {
	store, _ := newTestStore(t)
	ctx := context.Background()
	created, err := store.CreateUpstreamConfig(ctx, UpstreamConfig{Socket: "10.0.0.1:80", Enabled: true})
	if err != nil {
		t.Fatalf("CreateUpstreamConfig: %v", err)
	}
	if _, err := store.CreateUpstreamConfig(ctx, UpstreamConfig{Socket: "10.0.0.1:80"}); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("duplicate socket = %v, want ErrDuplicate", err)
	}
	got, err := store.GetUpstreamConfig(ctx, created.UID)
	if err != nil {
		t.Fatalf("GetUpstreamConfig: %v", err)
	}
	got.Enabled = false
	updated, err := store.UpdateUpstreamConfig(ctx, got)
	if err != nil {
		t.Fatalf("UpdateUpstreamConfig: %v", err)
	}
	if updated.Version != 2 || updated.Enabled {
		t.Fatalf("updated config = %+v", updated)
	}
	if err := store.DeleteUpstreamConfig(ctx, updated.UID, versionPtr(1)); !errors.Is(err, ErrVersionConflict) {
		t.Fatalf("stale DeleteUpstreamConfig = %v, want ErrVersionConflict", err)
	}
	if err := store.DeleteUpstreamConfig(ctx, updated.UID, nil); err != nil {
		t.Fatalf("DeleteUpstreamConfig: %v", err)
	}
}

func TestListSitesOrderingFiltersPagination(t *testing.T) {
	store, _ := newTestStore(t)
	ctx := context.Background()
	for _, item := range []struct{ path, namespace string }{
		{"/c", "ns-2"}, {"/a", "ns-1"}, {"/e", "ns-2"}, {"/b", "ns-1"}, {"/d", "ns-1"},
	} {
		if _, err := store.CreateSite(ctx, Site{Path: item.path, NamespaceUID: item.namespace}); err != nil {
			t.Fatalf("CreateSite(%s): %v", item.path, err)
		}
	}

	first, err := store.ListSites(ctx, SiteListOptions{Limit: 2})
	if err != nil {
		t.Fatalf("ListSites page 1: %v", err)
	}
	if got := paths(first.Items); !reflect.DeepEqual(got, []string{"/a", "/b"}) {
		t.Fatalf("page 1 paths = %v", got)
	}
	if first.Next == "" {
		t.Fatal("page 1 has no next cursor")
	}
	second, err := store.ListSites(ctx, SiteListOptions{Limit: 2, Cursor: first.Next})
	if err != nil {
		t.Fatalf("ListSites page 2: %v", err)
	}
	if got := paths(second.Items); !reflect.DeepEqual(got, []string{"/c", "/d"}) {
		t.Fatalf("page 2 paths = %v", got)
	}
	third, err := store.ListSites(ctx, SiteListOptions{Limit: 2, Cursor: second.Next})
	if err != nil {
		t.Fatalf("ListSites page 3: %v", err)
	}
	if got := paths(third.Items); !reflect.DeepEqual(got, []string{"/e"}) {
		t.Fatalf("page 3 paths = %v", got)
	}
	if third.Next != "" {
		t.Fatalf("page 3 next = %q, want empty", third.Next)
	}
	descending, err := store.ListSites(ctx, SiteListOptions{Limit: 2, Descending: true})
	if err != nil {
		t.Fatalf("ListSites descending: %v", err)
	}
	if got := paths(descending.Items); !reflect.DeepEqual(got, []string{"/e", "/d"}) {
		t.Fatalf("descending paths = %v", got)
	}
	filtered, err := store.ListSites(ctx, SiteListOptions{NamespaceUID: "NS-1"})
	if err != nil {
		t.Fatalf("ListSites namespace filter: %v", err)
	}
	if got := paths(filtered.Items); !reflect.DeepEqual(got, []string{"/a", "/b", "/d"}) {
		t.Fatalf("namespace filtered paths = %v", got)
	}
	contains, err := store.ListSites(ctx, SiteListOptions{PathLike: "c"})
	if err != nil {
		t.Fatalf("ListSites path filter: %v", err)
	}
	if got := paths(contains.Items); !reflect.DeepEqual(got, []string{"/c"}) {
		t.Fatalf("path filtered paths = %v", got)
	}
	count, err := store.CountSites(ctx, SiteListOptions{})
	if err != nil {
		t.Fatalf("CountSites: %v", err)
	}
	if count != 5 {
		t.Fatalf("CountSites = %d, want 5", count)
	}
	count, err = store.CountSites(ctx, SiteListOptions{NamespaceUID: "ns-1"})
	if err != nil {
		t.Fatalf("CountSites namespace: %v", err)
	}
	if count != 3 {
		t.Fatalf("CountSites namespace = %d, want 3", count)
	}
}

func TestListAccessListsOrderingAndNameFilter(t *testing.T) {
	store, _ := newTestStore(t)
	ctx := context.Background()
	for _, item := range []struct{ name, slug string }{
		{"Zeta", "zeta"}, {"Alpha list", "alpha"}, {"Middle", "mid"},
	} {
		if _, err := store.CreateAccessList(ctx, AccessList{Name: item.name, Slug: item.slug}); err != nil {
			t.Fatalf("CreateAccessList(%s): %v", item.slug, err)
		}
	}
	first, err := store.ListAccessLists(ctx, AccessListListOptions{Limit: 2})
	if err != nil {
		t.Fatalf("ListAccessLists: %v", err)
	}
	if got := slugs(first.Items); !reflect.DeepEqual(got, []string{"alpha", "mid"}) {
		t.Fatalf("access list slugs = %v", got)
	}
	if first.Next == "" {
		t.Fatal("access list page has no next cursor")
	}
	second, err := store.ListAccessLists(ctx, AccessListListOptions{Cursor: first.Next})
	if err != nil {
		t.Fatalf("ListAccessLists page 2: %v", err)
	}
	if got := slugs(second.Items); !reflect.DeepEqual(got, []string{"zeta"}) {
		t.Fatalf("access list page 2 slugs = %v", got)
	}
	filtered, err := store.ListAccessLists(ctx, AccessListListOptions{NameLike: "zeta"})
	if err != nil {
		t.Fatalf("ListAccessLists name filter: %v", err)
	}
	if len(filtered.Items) != 1 || filtered.Items[0].Name != "Zeta" {
		t.Fatalf("name filtered lists = %+v", filtered.Items)
	}
}

func TestListUpstreamConfigsEnabledFilter(t *testing.T) {
	store, _ := newTestStore(t)
	ctx := context.Background()
	for _, item := range []struct {
		socket  string
		enabled bool
	}{
		{"10.0.0.3:80", true}, {"10.0.0.1:80", true}, {"10.0.0.2:80", false},
	} {
		if _, err := store.CreateUpstreamConfig(ctx, UpstreamConfig{Socket: item.socket, Enabled: item.enabled}); err != nil {
			t.Fatalf("CreateUpstreamConfig(%s): %v", item.socket, err)
		}
	}
	enabled := true
	page, err := store.ListUpstreamConfigs(ctx, UpstreamConfigListOptions{Enabled: &enabled})
	if err != nil {
		t.Fatalf("ListUpstreamConfigs: %v", err)
	}
	if got := sockets(page.Items); !reflect.DeepEqual(got, []string{"10.0.0.1:80", "10.0.0.3:80"}) {
		t.Fatalf("enabled sockets = %v", got)
	}
	disabled := false
	count, err := store.CountUpstreamConfigs(ctx, UpstreamConfigListOptions{Enabled: &disabled})
	if err != nil {
		t.Fatalf("CountUpstreamConfigs: %v", err)
	}
	if count != 1 {
		t.Fatalf("disabled count = %d, want 1", count)
	}
	page, err = store.ListUpstreamConfigs(ctx, UpstreamConfigListOptions{SocketLike: "10.0.0."})
	if err != nil {
		t.Fatalf("ListUpstreamConfigs socket filter: %v", err)
	}
	if len(page.Items) != 3 {
		t.Fatalf("socket filtered count = %d, want 3", len(page.Items))
	}
}

func TestUIDNormalization(t *testing.T) {
	store, _ := newTestStore(t)
	ctx := context.Background()
	lower := "123e4567-e89b-42d3-a456-426614174000"
	created, err := store.CreateSite(ctx, Site{UID: strings.ToUpper(lower), Path: "/upper"})
	if err != nil {
		t.Fatalf("CreateSite with upper-case uid: %v", err)
	}
	if created.UID != lower {
		t.Fatalf("uid = %q, want %q", created.UID, lower)
	}
	if _, err := store.GetSite(ctx, strings.ToUpper(lower)); err != nil {
		t.Fatalf("GetSite with upper-case uid: %v", err)
	}
	if _, err := store.CreateSite(ctx, Site{UID: "not-a-uuid", Path: "/invalid"}); !errors.Is(err, ErrInvalidUID) {
		t.Fatalf("invalid uid = %v, want ErrInvalidUID", err)
	}
	generated, err := NewUID()
	if err != nil {
		t.Fatalf("NewUID: %v", err)
	}
	if len(generated) != 36 || generated[14] != '4' {
		t.Fatalf("generated uid %q is not a version 4 UUID", generated)
	}
}

// paths returns the paths of a site page.
func paths(items []Site) []string {
	out := make([]string, len(items))
	for index, item := range items {
		out[index] = item.Path
	}
	return out
}

// slugs returns the slugs of an access list page.
func slugs(items []AccessList) []string {
	out := make([]string, len(items))
	for index, item := range items {
		out[index] = item.Slug
	}
	return out
}

// sockets returns the sockets of an upstream page.
func sockets(items []UpstreamConfig) []string {
	out := make([]string, len(items))
	for index, item := range items {
		out[index] = item.Socket
	}
	return out
}
