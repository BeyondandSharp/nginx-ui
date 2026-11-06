// Package nodescope filters controller resources for a selected runtime node.
// The controller remains the source of truth; a runtime node page shows the
// resources that are configured to be deployed to that node.
package nodescope

import (
	"fmt"
	"slices"
	"strings"

	"github.com/0xJacky/Nginx-UI/internal/nodecontext"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/gin-gonic/gin"
)

// RuntimeNodeID returns the selected runtime node id, or false for the local
// controller and full peers.
func RuntimeNodeID(c *gin.Context) (uint64, bool) {
	node, ok := nodecontext.Node(c)
	if !ok || node.Kind != model.NodeKindRuntime {
		return 0, false
	}
	return node.ID, true
}

// SiteTargetedAt reports whether a site or its namespace deploys to nodeID.
func SiteTargetedAt(site *model.Site, nodeID uint64) bool {
	if site == nil {
		return false
	}
	if slices.Contains(site.SyncNodeIDs, nodeID) {
		return true
	}
	return site.Namespace != nil && slices.Contains(site.Namespace.SyncNodeIds, nodeID)
}

// StreamTargetedAt reports whether a stream or its namespace deploys to nodeID.
func StreamTargetedAt(stream *model.Stream, nodeID uint64) bool {
	if stream == nil {
		return false
	}
	if slices.Contains(stream.SyncNodeIDs, nodeID) {
		return true
	}
	return stream.Namespace != nil && slices.Contains(stream.Namespace.SyncNodeIds, nodeID)
}

// FilterSites keeps the sites deployed to nodeID.
func FilterSites(sites []*model.Site, nodeID uint64) []*model.Site {
	filtered := make([]*model.Site, 0, len(sites))
	for _, site := range sites {
		if SiteTargetedAt(site, nodeID) {
			filtered = append(filtered, site)
		}
	}
	return filtered
}

// FilterStreams keeps the streams deployed to nodeID.
func FilterStreams(streams []*model.Stream, nodeID uint64) []*model.Stream {
	filtered := make([]*model.Stream, 0, len(streams))
	for _, stream := range streams {
		if StreamTargetedAt(stream, nodeID) {
			filtered = append(filtered, stream)
		}
	}
	return filtered
}

// AllowedSiteIDs returns the site ids a view may show. The local view excludes
// sites owned by remote-deploy namespaces; a runtime node view keeps only the
// sites deployed to that node.
func AllowedSiteIDs(nodeID uint64, runtime bool) map[uint64]struct{} {
	allowed := make(map[uint64]struct{})
	db := model.UseDB()
	if db == nil {
		return allowed
	}
	var sites []*model.Site
	if err := db.Preload("Namespace").Find(&sites).Error; err != nil {
		return allowed
	}
	for _, site := range sites {
		if runtime {
			if SiteTargetedAt(site, nodeID) {
				allowed[site.ID] = struct{}{}
			}
			continue
		}
		if !site.Namespace.IsRemoteDeploy() {
			allowed[site.ID] = struct{}{}
		}
	}
	return allowed
}

// EnsureRuntimeNamespace returns a remote-deploy namespace for nodeID, creating
// one when the node has no remote namespace yet. New sites authored from a
// runtime node page use it so they are deployed to that node and hidden from
// the controller-local view.
func EnsureRuntimeNamespace(nodeID uint64) (*model.Namespace, error) {
	db := model.UseDB()
	if db == nil {
		return nil, fmt.Errorf("database is not initialized")
	}
	var node model.Node
	if err := db.First(&node, nodeID).Error; err != nil {
		return nil, err
	}

	var namespaces []*model.Namespace
	if err := db.Where("deploy_mode = ?", model.DeployModeRemote).Find(&namespaces).Error; err != nil {
		return nil, err
	}
	for _, namespace := range namespaces {
		if slices.Contains(namespace.SyncNodeIds, nodeID) {
			return namespace, nil
		}
	}

	base := strings.TrimSpace(node.Name)
	if base == "" {
		base = fmt.Sprintf("node-%d", nodeID)
	}
	base = "runtime-" + sanitizeNamespaceName(base)
	name := base
	for suffix := 2; ; suffix++ {
		var count int64
		if err := db.Model(&model.Namespace{}).Where("name = ?", name).Count(&count).Error; err != nil {
			return nil, err
		}
		if count == 0 {
			break
		}
		name = fmt.Sprintf("%s-%d", base, suffix)
	}

	namespace := &model.Namespace{
		Name:                name,
		SyncNodeIds:         []uint64{nodeID},
		DeployMode:          model.DeployModeRemote,
		PostSyncAction:      model.PostSyncActionReloadNginx,
		UpstreamTestType:    model.UpstreamTestLocal,
		SyncStrategy:        model.SyncStrategyManual,
		SyncIntervalMinutes: model.DefaultSyncIntervalMinutes,
	}
	if err := db.Create(namespace).Error; err != nil {
		return nil, err
	}
	return namespace, nil
}

func sanitizeNamespaceName(name string) string {
	mapped := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
			return r
		default:
			return '-'
		}
	}, name)
	mapped = strings.Trim(mapped, "-_")
	if mapped == "" {
		return "node"
	}
	return mapped
}
