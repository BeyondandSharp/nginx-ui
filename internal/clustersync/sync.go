package clustersync

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/0xJacky/Nginx-UI/internal/modules/nginxmanagement/nodesnapshot"
	"github.com/0xJacky/Nginx-UI/internal/nginx"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/query"
	"github.com/uozi-tech/cosy/logger"
)

// SyncDirectory replicates every configuration file below dir to the given
// nodes. It is what turns file-by-file deployment into directory deployment.
func SyncDirectory(ctx context.Context, dir string, nodeIDs []uint64, overwrite bool) (*Summary, error) {
	nodes, err := resolveNodes(nodeIDs)
	if err != nil {
		return nil, err
	}
	if len(nodes) == 0 {
		return nil, ErrNoTargetNode
	}

	info, err := os.Stat(dir)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, ErrPathOutsideConfDir
	}

	files, skipped, err := CollectConfigFilesReport(dir)
	if err != nil {
		return nil, err
	}

	// Nothing to send: report what was left out instead of pushing an empty batch
	// that every node would acknowledge as a success.
	if len(files) == 0 {
		return &Summary{Results: []Result{}, Skipped: nonNilSkipped(skipped)}, nil
	}

	relative, err := filepath.Rel(filepath.Clean(nginx.GetConfPath()), filepath.Clean(dir))
	if err != nil || relative == "." {
		relative = "/"
	}

	label := fmt.Sprintf("%s (%d)", filepath.ToSlash(relative), len(files))

	summary := run(ctx, nodes, []item{configBatchItem(label, files, overwrite)})
	summary.Skipped = nonNilSkipped(skipped)

	return summary, nil
}

func nonNilSkipped(skipped []SkippedFile) []SkippedFile {
	if skipped == nil {
		return []SkippedFile{}
	}

	return skipped
}

// SyncNodes replicates the selected kinds of local content to the given nodes.
// A full scope is the one-click "bring this new node up to date" action.
func SyncNodes(ctx context.Context, nodeIDs []uint64, scope Scope) (*Summary, error) {
	if scope.IsEmpty() {
		return nil, ErrEmptyScope
	}

	nodes, err := resolveNodes(nodeIDs)
	if err != nil {
		return nil, err
	}
	if len(nodes) == 0 {
		return nil, ErrNoTargetNode
	}

	items, err := buildItems(ctx, scope, nil)
	if err != nil {
		return nil, err
	}

	return run(ctx, nodes, items), nil
}

// SyncNamespace replicates the namespace record and every site and stream that
// belongs to it onto all of its member nodes, so each node ends up with the same
// namespace content.
func SyncNamespace(ctx context.Context, namespaceID uint64) (*Summary, error) {
	n := query.Namespace
	namespace, err := n.Where(n.ID.Eq(namespaceID)).First()
	if err != nil {
		return nil, err
	}

	nodes, err := resolveNodes(namespace.SyncNodeIds)
	if err != nil {
		return nil, err
	}
	if len(nodes) == 0 {
		return nil, ErrNamespaceHasNoNode
	}

	items, err := buildItems(ctx, Scope{Sites: true, Streams: true, Overwrite: true}, namespace)
	if err != nil {
		return nil, err
	}

	items = append([]item{namespaceItem(namespace)}, items...)

	return run(ctx, nodes, items), nil
}

// buildItems collects the local content matching the scope. When namespace is
// set only its members are collected and they are tagged with its name.
func buildItems(ctx context.Context, scope Scope, namespace *model.Namespace) ([]item, error) {
	var items []item
	var managedFiles []ConfigFile
	var managedItems []item

	if scope.Configs {
		files, err := CollectConfigFiles(nginx.GetConfPath())
		if err != nil {
			return nil, err
		}
		if len(files) > 0 {
			items = append(items, configBatchItem(fmt.Sprintf("/ (%d)", len(files)), files, scope.Overwrite))
		}
	}

	if scope.Sites {
		siteItems, siteFiles, err := collectSiteItems(ctx, namespace, scope.Overwrite)
		if err != nil {
			return nil, err
		}
		managedFiles = append(managedFiles, siteFiles...)
		managedItems = append(managedItems, siteItems...)
	}

	if scope.Streams {
		streamItems, streamFiles, err := collectStreamItems(ctx, namespace, scope.Overwrite)
		if err != nil {
			return nil, err
		}
		managedFiles = append(managedFiles, streamFiles...)
		managedItems = append(managedItems, streamItems...)
	}

	// Sites and streams may include access lists. A full config sync already
	// carries them; otherwise they go first, since a node without them rejects
	// every site that includes one in its Nginx test.
	if !scope.Configs {
		if accessItem, ok := accessListItem(includedAccessLists(managedFiles)); ok {
			items = append(items, accessItem)
		}
		if snippetsItem, ok := snippetItem(includedSnippets(managedFiles)); ok {
			items = append(items, snippetsItem)
		}
	}

	// Certificates never travel with a config sync, so they always go ahead
	// of the sites and streams that load them.
	if certItem, ok := certificateItem(referencedCertificates(managedFiles)); ok {
		items = append(items, certItem)
	}

	// Staging creates the destination files before the resource endpoints see
	// them, so it is only compatible with overwrite syncs. A non-overwrite sync
	// must leave the existing per-resource create-or-reject semantics untouched.
	if len(managedFiles) > 0 && scope.Overwrite {
		items = append(items, managedConfigBatchItem(
			fmt.Sprintf("managed configurations (%d)", len(managedFiles)),
			managedFiles,
			scope.Overwrite,
		))
	}
	items = append(items, managedItems...)

	return items, nil
}

// localNodeSnapshot reads the local full core's node-owned records from the
// node database. It is a variable so tests can supply a fake snapshot without a
// module host; the production value asks the nginx-management-node module and
// never reads the controller tables. Both collectors use this one seam, so a
// test injects a single snapshot for sites and streams.
var localNodeSnapshot = func(ctx context.Context) (nodesnapshot.Snapshot, error) {
	node, client := nodesnapshot.LocalNode()
	return nodesnapshot.Default().Snapshot(ctx, node, client)
}

// collectSiteItems enumerates the local full core's sites from the node
// snapshot and reads their files from the paths the same host owns. A site
// belongs to the selected namespace when the numeric namespace ids match.
func collectSiteItems(ctx context.Context, namespace *model.Namespace, overwrite bool) ([]item, []ConfigFile, error) {
	snapshot, err := localNodeSnapshot(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("read local node site snapshot: %w", err)
	}
	sites := snapshot.Sites

	var namespaces map[uint64]*model.Namespace
	items := make([]item, 0, len(sites))
	files := make([]ConfigFile, 0, len(sites))
	for _, site := range sites {
		if namespace != nil && site.NamespaceID != namespace.ID {
			continue
		}
		siteNamespace := namespace
		if siteNamespace == nil && site.NamespaceID != 0 {
			if namespaces == nil {
				namespaces, err = loadNamespacePolicies(ctx)
				if err != nil {
					return nil, nil, fmt.Errorf("read namespace policy: %w", err)
				}
			}
			siteNamespace = namespaces[site.NamespaceID]
		}
		content, err := os.ReadFile(site.Path)
		if err != nil {
			logger.Debugf("cluster sync skips unreadable site %s: %v", site.Path, err)
			continue
		}

		name := filepath.Base(site.Path)
		files = append(files, ConfigFile{
			BaseDir: "sites-available",
			Name:    name,
			Content: string(content),
		})
		items = append(items, siteItem(
			name,
			string(content),
			namespaceName(siteNamespace),
			postSyncAction(siteNamespace),
			siteEnabled(siteNamespace, site.Path, site.RemoteEnabled),
			overwrite,
		))
	}

	return items, files, nil
}

// loadNamespacePolicies reads the controller namespace policy the item builder
// needs to render the post-sync action and the deployment intent of a site.
// Namespaces stay controller-owned; the node snapshot carries only their ids.
func loadNamespacePolicies(ctx context.Context) (map[uint64]*model.Namespace, error) {
	n := query.Namespace
	namespaces, err := n.WithContext(ctx).Find()
	if err != nil {
		return nil, err
	}
	byID := make(map[uint64]*model.Namespace, len(namespaces))
	for _, namespace := range namespaces {
		byID[namespace.ID] = namespace
	}
	return byID, nil
}

// collectStreamItems enumerates the local full core's streams from the same
// node snapshot as the site collector and reads their files from the paths the
// same host owns. A stream belongs to the selected namespace when the numeric
// namespace ids match; the namespace name and post-sync action still come from
// the controller namespace policy.
func collectStreamItems(ctx context.Context, namespace *model.Namespace, overwrite bool) ([]item, []ConfigFile, error) {
	snapshot, err := localNodeSnapshot(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("read local node stream snapshot: %w", err)
	}

	var namespaces map[uint64]*model.Namespace
	items := make([]item, 0, len(snapshot.Streams))
	files := make([]ConfigFile, 0, len(snapshot.Streams))
	for _, stream := range snapshot.Streams {
		if namespace != nil && stream.NamespaceID != namespace.ID {
			continue
		}
		streamNamespace := namespace
		if streamNamespace == nil && stream.NamespaceID != 0 {
			if namespaces == nil {
				namespaces, err = loadNamespacePolicies(ctx)
				if err != nil {
					return nil, nil, fmt.Errorf("read namespace policy: %w", err)
				}
			}
			streamNamespace = namespaces[stream.NamespaceID]
		}
		content, err := os.ReadFile(stream.Path)
		if err != nil {
			logger.Debugf("cluster sync skips unreadable stream %s: %v", stream.Path, err)
			continue
		}

		name := filepath.Base(stream.Path)
		files = append(files, ConfigFile{
			BaseDir: "streams-available",
			Name:    name,
			Content: string(content),
		})
		items = append(items, streamItem(
			name,
			string(content),
			namespaceName(streamNamespace),
			postSyncAction(streamNamespace),
			streamEnabled(streamNamespace, stream.Path, stream.RemoteEnabled),
			overwrite,
		))
	}

	return items, files, nil
}

func namespaceName(namespace *model.Namespace) string {
	if namespace == nil {
		return ""
	}
	return namespace.Name
}

func postSyncAction(namespace *model.Namespace) string {
	if namespace == nil || namespace.PostSyncAction == "" {
		return model.PostSyncActionReloadNginx
	}
	return namespace.PostSyncAction
}

// siteEnabled reports the deployment intent: remote namespaces keep it in the
// database, local ones in the sites-enabled directory.
func siteEnabled(namespace *model.Namespace, path string, remoteEnabled bool) bool {
	if namespace.IsRemoteDeploy() {
		return remoteEnabled
	}

	return enabledLinkExists("sites-enabled", filepath.Base(path))
}

// streamEnabled reports the deployment intent with the same rules as
// siteEnabled: remote namespaces keep it in the node record, local ones in the
// streams-enabled directory of the controller host, which is the local node.
func streamEnabled(namespace *model.Namespace, path string, remoteEnabled bool) bool {
	if namespace.IsRemoteDeploy() {
		return remoteEnabled
	}

	return enabledLinkExists("streams-enabled", filepath.Base(path))
}

func enabledLinkExists(dir, name string) bool {
	_, err := os.Stat(filepath.Join(nginx.GetConfPath(dir), name))
	return err == nil
}

// ResolveNamespaceIDByName maps a namespace name onto a local namespace id,
// creating the namespace when the node does not know it yet. It is used by the
// receiving side of a sync where namespace ids differ between nodes.
func ResolveNamespaceIDByName(name string) uint64 {
	if name == "" {
		return 0
	}

	n := query.Namespace
	namespace, err := n.Where(n.Name.Eq(name)).FirstOrCreate()
	if err != nil {
		logger.Errorf("cluster sync could not resolve namespace %s: %v", name, err)
		return 0
	}

	return namespace.ID
}
