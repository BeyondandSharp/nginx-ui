package clustersync

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/modules/nginxmanagement/nodesnapshot"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/go-resty/resty/v2"
)

// TestBuildItemsSitesFromNodeSnapshotWithEmptyControllerTable proves the site
// enumeration is served by the node snapshot: the controller site table is
// empty and only the snapshot has the record.
func TestBuildItemsSitesFromNodeSnapshotWithEmptyControllerTable(t *testing.T) {
	db := withSiteDB(t)
	confDir := withConfDir(t, map[string]string{
		"nginx.conf":                "events {}\n",
		"sites-available/from-node": "server { server_name from-node; }\n",
	})
	sitePath := filepath.Join(confDir, "sites-available", "from-node")

	var controllerSites int64
	if err := db.Model(&model.Site{}).Count(&controllerSites).Error; err != nil {
		t.Fatalf("count controller sites: %v", err)
	}
	if controllerSites != 0 {
		t.Fatalf("the controller site table must be empty, got %d rows", controllerSites)
	}

	stubLocalSiteSnapshot(t, []nodesnapshot.Site{{
		ID:            9,
		Path:          sitePath,
		NamespaceID:   5,
		SyncNodeIDs:   []uint64{7},
		RemoteEnabled: true,
		ManagedBy:     "ingress:demo",
	}})

	items, files, err := collectSiteItems(context.Background(), nil, true)
	if err != nil {
		t.Fatalf("collect site items: %v", err)
	}
	if len(items) != 1 || items[0].kind != KindSite || items[0].name != "from-node" {
		t.Fatalf("expected the node-only site, got %+v", items)
	}
	if len(files) != 1 || files[0].BaseDir != "sites-available" || files[0].Name != "from-node" {
		t.Fatalf("expected the site file read from its snapshot path, got %+v", files)
	}
	if files[0].Content != "server { server_name from-node; }\n" {
		t.Fatalf("unexpected site content: %q", files[0].Content)
	}
}

// TestBuildItemsIgnoresControllerSitesWithoutSnapshot proves the reverse: a
// controller site row without a node snapshot record is not enumerated.
func TestBuildItemsIgnoresControllerSitesWithoutSnapshot(t *testing.T) {
	db := withSiteDB(t)
	confDir := withConfDir(t, map[string]string{
		"nginx.conf":               "events {}\n",
		"sites-available/leftover": "server {}\n",
	})
	if err := db.Create(&model.Site{
		Path: filepath.Join(confDir, "sites-available", "leftover"),
	}).Error; err != nil {
		t.Fatalf("create controller site: %v", err)
	}

	stubLocalSiteSnapshot(t, nil)

	items, files, err := collectSiteItems(context.Background(), nil, true)
	if err != nil {
		t.Fatalf("collect site items: %v", err)
	}
	if len(items) != 0 || len(files) != 0 {
		t.Fatalf("controller site rows must not be enumerated, got %+v", items)
	}
}

// TestBuildItemsFiltersSnapshotSitesByNamespaceID checks the namespace filter
// compares the numeric ids carried by the snapshot.
func TestBuildItemsFiltersSnapshotSitesByNamespaceID(t *testing.T) {
	withSiteDB(t)
	confDir := withConfDir(t, map[string]string{
		"nginx.conf":               "events {}\n",
		"sites-available/selected": "server {}\n",
		"sites-available/other":    "server {}\n",
	})
	stubLocalSiteSnapshot(t, []nodesnapshot.Site{
		{ID: 1, Path: filepath.Join(confDir, "sites-available", "selected"), NamespaceID: 5},
		{ID: 2, Path: filepath.Join(confDir, "sites-available", "other"), NamespaceID: 7},
	})

	items, _, err := collectSiteItems(context.Background(), &model.Namespace{Model: model.Model{ID: 5}}, true)
	if err != nil {
		t.Fatalf("collect site items: %v", err)
	}
	if len(items) != 1 || items[0].name != "selected" {
		t.Fatalf("expected only the namespace 5 site, got %+v", items)
	}
}

// TestSiteItemsResolveControllerNamespacePolicy keeps the pre-migration item
// semantics: a site whose namespace deploys remotely reports the snapshot's
// remote_enabled flag and the namespace post-sync action.
func TestSiteItemsResolveControllerNamespacePolicy(t *testing.T) {
	db := withSiteDB(t)
	confDir := withConfDir(t, map[string]string{
		"nginx.conf":                  "events {}\n",
		"sites-available/remote-site": "server {}\n",
	})
	namespace := &model.Namespace{
		Name:           "remote-edge",
		DeployMode:     model.DeployModeRemote,
		PostSyncAction: model.PostSyncActionNone,
	}
	if err := db.Create(namespace).Error; err != nil {
		t.Fatalf("create namespace: %v", err)
	}
	stubLocalSiteSnapshot(t, []nodesnapshot.Site{{
		ID:            1,
		Path:          filepath.Join(confDir, "sites-available", "remote-site"),
		NamespaceID:   namespace.ID,
		RemoteEnabled: true,
	}})

	items, _, err := collectSiteItems(context.Background(), nil, true)
	if err != nil {
		t.Fatalf("collect site items: %v", err)
	}
	if len(items) != 1 {
		t.Fatalf("expected one site item, got %+v", items)
	}

	var received sitePayload
	var paths []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		if r.URL.Path == "/api/sites/remote-site" {
			if err := json.NewDecoder(r.Body).Decode(&received); err != nil {
				t.Errorf("decode site payload: %v", err)
			}
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	client := resty.New()
	client.SetBaseURL(server.URL)
	if _, err := items[0].execute(context.Background(), nodeRef{id: 1, name: "remote", client: client}); err != nil {
		t.Fatalf("push site item: %v", err)
	}
	if received.Namespace != "remote-edge" || received.PostAction != model.PostSyncActionNone {
		t.Fatalf("expected the controller namespace policy, got %+v", received)
	}
	foundEnable := false
	for _, path := range paths {
		if path == "/api/sites/remote-site/enable" {
			foundEnable = true
		}
	}
	if !foundEnable {
		t.Fatalf("remote_enabled must keep the deployment intent, got requests %v", paths)
	}
}

// TestCollectSiteItemsPropagatesSnapshotFailure proves a reader error is not
// swallowed and there is no controller fallback.
func TestCollectSiteItemsPropagatesSnapshotFailure(t *testing.T) {
	withSiteDB(t)
	sentinel := errors.New("module unavailable")
	stubLocalSiteSnapshotError(t, sentinel)

	_, _, err := collectSiteItems(context.Background(), nil, true)
	if !errors.Is(err, sentinel) {
		t.Fatalf("expected the snapshot error, got %v", err)
	}
}

// TestSiteSnapshotUsesNodeFilePaths keeps the file handling bound to the node
// snapshot path: a missing file is skipped with the path from the snapshot.
func TestSiteSnapshotUsesNodeFilePaths(t *testing.T) {
	withSiteDB(t)
	missing := filepath.Join(t.TempDir(), "sites-available", "missing")
	stubLocalSiteSnapshot(t, []nodesnapshot.Site{{ID: 1, Path: missing}})

	items, files, err := collectSiteItems(context.Background(), nil, true)
	if err != nil {
		t.Fatalf("collect site items: %v", err)
	}
	if len(items) != 0 || len(files) != 0 {
		t.Fatalf("an unreadable snapshot path must be skipped, got %+v", items)
	}
	if _, err := os.Stat(missing); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("fixture must keep the site file missing, got %v", err)
	}
}
