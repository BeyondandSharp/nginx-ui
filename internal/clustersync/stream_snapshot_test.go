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

// TestBuildItemsStreamsFromNodeSnapshotWithEmptyControllerTable proves the
// stream enumeration is served by the node snapshot: the controller stream
// table is empty and only the snapshot has the record.
func TestBuildItemsStreamsFromNodeSnapshotWithEmptyControllerTable(t *testing.T) {
	db := withSiteDB(t)
	confDir := withConfDir(t, map[string]string{
		"nginx.conf":                  "events {}\n",
		"streams-available/from-node": "server { listen 9000; }\n",
	})
	streamPath := filepath.Join(confDir, "streams-available", "from-node")

	var controllerStreams int64
	if err := db.Model(&model.Stream{}).Count(&controllerStreams).Error; err != nil {
		t.Fatalf("count controller streams: %v", err)
	}
	if controllerStreams != 0 {
		t.Fatalf("the controller stream table must be empty, got %d rows", controllerStreams)
	}

	stubLocalSnapshot(t, nodesnapshot.Snapshot{Streams: []nodesnapshot.Stream{{
		ID:            9,
		Path:          streamPath,
		NamespaceID:   5,
		SyncNodeIDs:   []uint64{7},
		RemoteEnabled: true,
	}}})

	items, files, err := collectStreamItems(context.Background(), nil, true)
	if err != nil {
		t.Fatalf("collect stream items: %v", err)
	}
	if len(items) != 1 || items[0].kind != KindStream || items[0].name != "from-node" {
		t.Fatalf("expected the node-only stream, got %+v", items)
	}
	if len(files) != 1 || files[0].BaseDir != "streams-available" || files[0].Name != "from-node" {
		t.Fatalf("expected the stream file read from its snapshot path, got %+v", files)
	}
	if files[0].Content != "server { listen 9000; }\n" {
		t.Fatalf("unexpected stream content: %q", files[0].Content)
	}
}

// TestBuildItemsIgnoresControllerStreamsWithoutSnapshot proves the reverse: a
// controller stream row without a node snapshot record is not enumerated.
func TestBuildItemsIgnoresControllerStreamsWithoutSnapshot(t *testing.T) {
	db := withSiteDB(t)
	confDir := withConfDir(t, map[string]string{
		"nginx.conf":                 "events {}\n",
		"streams-available/leftover": "server {}\n",
	})
	if err := db.Create(&model.Stream{
		Path: filepath.Join(confDir, "streams-available", "leftover"),
	}).Error; err != nil {
		t.Fatalf("create controller stream: %v", err)
	}

	stubLocalSnapshot(t, nodesnapshot.Snapshot{})

	items, files, err := collectStreamItems(context.Background(), nil, true)
	if err != nil {
		t.Fatalf("collect stream items: %v", err)
	}
	if len(items) != 0 || len(files) != 0 {
		t.Fatalf("controller stream rows must not be enumerated, got %+v", items)
	}
}

// TestBuildItemsFiltersSnapshotStreamsByNamespaceID checks the namespace filter
// compares the numeric ids carried by the snapshot.
func TestBuildItemsFiltersSnapshotStreamsByNamespaceID(t *testing.T) {
	withSiteDB(t)
	confDir := withConfDir(t, map[string]string{
		"nginx.conf":                 "events {}\n",
		"streams-available/selected": "server {}\n",
		"streams-available/other":    "server {}\n",
	})
	stubLocalSnapshot(t, nodesnapshot.Snapshot{Streams: []nodesnapshot.Stream{
		{ID: 1, Path: filepath.Join(confDir, "streams-available", "selected"), NamespaceID: 5},
		{ID: 2, Path: filepath.Join(confDir, "streams-available", "other"), NamespaceID: 7},
	}})

	items, _, err := collectStreamItems(context.Background(), &model.Namespace{Model: model.Model{ID: 5}}, true)
	if err != nil {
		t.Fatalf("collect stream items: %v", err)
	}
	if len(items) != 1 || items[0].name != "selected" {
		t.Fatalf("expected only the namespace 5 stream, got %+v", items)
	}
}

// TestStreamItemsResolveControllerNamespacePolicy keeps the pre-migration item
// semantics: a stream whose namespace deploys remotely reports the snapshot's
// remote_enabled flag and the namespace post-sync action.
func TestStreamItemsResolveControllerNamespacePolicy(t *testing.T) {
	db := withSiteDB(t)
	confDir := withConfDir(t, map[string]string{
		"nginx.conf":                      "events {}\n",
		"streams-available/remote-stream": "server { listen 9000; }\n",
	})
	namespace := &model.Namespace{
		Name:           "remote-edge",
		DeployMode:     model.DeployModeRemote,
		PostSyncAction: model.PostSyncActionNone,
	}
	if err := db.Create(namespace).Error; err != nil {
		t.Fatalf("create namespace: %v", err)
	}
	stubLocalSnapshot(t, nodesnapshot.Snapshot{Streams: []nodesnapshot.Stream{{
		ID:            1,
		Path:          filepath.Join(confDir, "streams-available", "remote-stream"),
		NamespaceID:   namespace.ID,
		RemoteEnabled: true,
	}}})

	items, _, err := collectStreamItems(context.Background(), nil, true)
	if err != nil {
		t.Fatalf("collect stream items: %v", err)
	}
	if len(items) != 1 {
		t.Fatalf("expected one stream item, got %+v", items)
	}

	var received sitePayload
	var paths []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		if r.URL.Path == "/api/streams/remote-stream" {
			if err := json.NewDecoder(r.Body).Decode(&received); err != nil {
				t.Errorf("decode stream payload: %v", err)
			}
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	client := resty.New()
	client.SetBaseURL(server.URL)
	if _, err := items[0].execute(context.Background(), nodeRef{id: 1, name: "remote", client: client}); err != nil {
		t.Fatalf("push stream item: %v", err)
	}
	if received.Namespace != "remote-edge" || received.PostAction != model.PostSyncActionNone {
		t.Fatalf("expected the controller namespace policy, got %+v", received)
	}
	foundEnable := false
	for _, path := range paths {
		if path == "/api/streams/remote-stream/enable" {
			foundEnable = true
		}
	}
	if !foundEnable {
		t.Fatalf("remote_enabled must keep the deployment intent, got requests %v", paths)
	}
}

// TestStreamEnabledUsesSnapshotDeploymentIntent covers both ways the enabled
// state is derived: remote namespaces read the snapshot's remote_enabled flag,
// local namespaces read the streams-enabled symlink on the controller host.
func TestStreamEnabledUsesSnapshotDeploymentIntent(t *testing.T) {
	confDir := withConfDir(t, map[string]string{
		"nginx.conf":               "events {}\n",
		"streams-available/linked": "server {}\n",
	})
	if err := os.MkdirAll(filepath.Join(confDir, "streams-enabled"), 0o755); err != nil {
		t.Fatalf("create streams-enabled directory: %v", err)
	}
	if err := os.Symlink(
		filepath.Join(confDir, "streams-available", "linked"),
		filepath.Join(confDir, "streams-enabled", "linked"),
	); err != nil {
		t.Fatalf("enable linked stream: %v", err)
	}

	remote := &model.Namespace{DeployMode: model.DeployModeRemote}
	local := &model.Namespace{DeployMode: model.DeployModeLocal}
	linkedPath := filepath.Join(confDir, "streams-available", "linked")
	unlinkedPath := filepath.Join(confDir, "streams-available", "unlinked")

	tests := []struct {
		name          string
		namespace     *model.Namespace
		path          string
		remoteEnabled bool
		want          bool
	}{
		{"remote namespace uses remote_enabled true", remote, unlinkedPath, true, true},
		{"remote namespace uses remote_enabled false", remote, linkedPath, false, false},
		{"local namespace uses the enabled symlink", local, linkedPath, false, true},
		{"local namespace ignores an absent symlink", local, unlinkedPath, true, false},
		{"no namespace falls back to the local symlink", nil, linkedPath, false, true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := streamEnabled(test.namespace, test.path, test.remoteEnabled); got != test.want {
				t.Fatalf("streamEnabled(%v, %q, %v) = %v, want %v",
					test.namespace, test.path, test.remoteEnabled, got, test.want)
			}
		})
	}
}

// TestCollectStreamItemsPropagatesSnapshotFailure proves a reader error is not
// swallowed and there is no controller fallback.
func TestCollectStreamItemsPropagatesSnapshotFailure(t *testing.T) {
	withSiteDB(t)
	sentinel := errors.New("module unavailable")
	stubLocalSnapshotError(t, sentinel)

	_, _, err := collectStreamItems(context.Background(), nil, true)
	if !errors.Is(err, sentinel) {
		t.Fatalf("expected the snapshot error, got %v", err)
	}
}

// TestStreamSnapshotUsesNodeFilePaths keeps the file handling bound to the node
// snapshot path: a missing file is skipped with the path from the snapshot.
func TestStreamSnapshotUsesNodeFilePaths(t *testing.T) {
	withSiteDB(t)
	missing := filepath.Join(t.TempDir(), "streams-available", "missing")
	stubLocalSnapshot(t, nodesnapshot.Snapshot{Streams: []nodesnapshot.Stream{{ID: 1, Path: missing}}})

	items, files, err := collectStreamItems(context.Background(), nil, true)
	if err != nil {
		t.Fatalf("collect stream items: %v", err)
	}
	if len(items) != 0 || len(files) != 0 {
		t.Fatalf("an unreadable snapshot path must be skipped, got %+v", items)
	}
	if _, err := os.Stat(missing); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("fixture must keep the stream file missing, got %v", err)
	}
}

// TestLocalSnapshotServesSitesAndStreams proves both collectors read the one
// snapshot injected through the seam, which is what production asks for once.
func TestLocalSnapshotServesSitesAndStreams(t *testing.T) {
	withSiteDB(t)
	confDir := withConfDir(t, map[string]string{
		"nginx.conf":               "events {}\n",
		"sites-available/shared":   "server {}\n",
		"streams-available/shared": "server { listen 9000; }\n",
	})
	stubLocalSnapshot(t, nodesnapshot.Snapshot{
		Sites: []nodesnapshot.Site{{
			ID:   1,
			Path: filepath.Join(confDir, "sites-available", "shared"),
		}},
		Streams: []nodesnapshot.Stream{{
			ID:   2,
			Path: filepath.Join(confDir, "streams-available", "shared"),
		}},
	})

	siteItems, _, err := collectSiteItems(context.Background(), nil, true)
	if err != nil {
		t.Fatalf("collect site items: %v", err)
	}
	if len(siteItems) != 1 || siteItems[0].kind != KindSite {
		t.Fatalf("expected the snapshot site, got %+v", siteItems)
	}

	streamItems, _, err := collectStreamItems(context.Background(), nil, true)
	if err != nil {
		t.Fatalf("collect stream items: %v", err)
	}
	if len(streamItems) != 1 || streamItems[0].kind != KindStream {
		t.Fatalf("expected the snapshot stream, got %+v", streamItems)
	}
}
