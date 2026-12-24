package agentnode

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/0xJacky/Nginx-UI/internal/config"
	"github.com/0xJacky/Nginx-UI/internal/nginx"
	"github.com/0xJacky/Nginx-UI/internal/nginx_log/utils"
	"github.com/0xJacky/Nginx-UI/internal/site"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/uozi-tech/cosy/logger"
)

const (
	// agentSitesAvailableDir and agentSitesEnabledDir are the node directories
	// the controller writes through the files/apply primitive. Paths are
	// relative to the agent's conf_dir; the agent validates the whitelist.
	agentSitesAvailableDir = "sites-available"
	agentSitesEnabledDir   = "sites-enabled"
	// agentEnabledLinkSuffix is the suffix a Windows node needs on an enabled
	// link because its nginx.conf includes sites-enabled/*.conf (a bare
	// wildcard matches "." and ".." with FindFirstFile).
	agentEnabledLinkSuffix = ".conf"
	// agentMaintenanceSuffix is the marker the full binary uses for the
	// maintenance mode the standalone agent does not offer.
	agentMaintenanceSuffix = "_nginx_ui_maintenance"
	// agentSiteFileMode is the mode of a written site file (0644).
	agentSiteFileMode = 0o644
	// agentMaxApplyOps mirrors the agent's per-transaction operation limit so
	// a batch that cannot be one transaction gets a clear error instead of a
	// 413 from the node.
	agentMaxApplyOps = 32
)

// SiteSaveInput is the part of a site save the controller acts on. The
// namespace, sync and DNS fields of the local request are accepted for wire
// compatibility and ignored: a standalone agent has no node database.
type SiteSaveInput struct {
	Content     string
	Description string
	Overwrite   bool
	PostAction  string
}

// ValidateSiteName rejects a name that could escape the sites-available or
// sites-enabled directory once joined into a path. It mirrors the local site
// API, so both node kinds answer an invalid name the same way.
func ValidateSiteName(name string) *Error {
	if name == "" || name == "." || strings.ContainsAny(name, `/\`) || strings.Contains(name, "..") {
		return &Error{Status: http.StatusBadRequest, Message: "invalid site name"}
	}
	return nil
}

func agentSiteAvailablePath(name string) string {
	return agentSitesAvailableDir + "/" + name
}

// agentSiteEnabledPath returns the path of the enabled link of a site. Only a
// Windows node gets the .conf suffix; every other operating system keeps the
// extensionless link it has always used.
func agentSiteEnabledPath(name string, goos string) string {
	if goos == nodeOSWindows {
		return agentSitesEnabledDir + "/" + name + agentEnabledLinkSuffix
	}
	return agentSitesEnabledDir + "/" + name
}

// agentSiteMaintenancePath returns the path of the maintenance marker of a
// site, with the same Windows .conf suffix rule as agentSiteEnabledPath.
func agentSiteMaintenancePath(name string, goos string) string {
	if goos == nodeOSWindows {
		return agentSitesEnabledDir + "/" + name + agentMaintenanceSuffix + agentEnabledLinkSuffix
	}
	return agentSitesEnabledDir + "/" + name + agentMaintenanceSuffix
}

// agentSiteRemoveLinkOps returns the remove_link operations for the enabled
// link of a site, or for its maintenance marker when maintenance is true. On a
// Windows node it also removes the extensionless legacy name an older restore
// or a hand edit may have left behind: nginx for Windows only includes the
// .conf link, and the agent treats a missing path as a no-op. Every other OS
// keeps removing only the single name it always used.
func agentSiteRemoveLinkOps(name string, goos string, maintenance bool) []FileOp {
	path := agentSiteEnabledPath(name, goos)
	legacy := agentSitesEnabledDir + "/" + name
	if maintenance {
		path = agentSiteMaintenancePath(name, goos)
		legacy = agentSitesEnabledDir + "/" + name + agentMaintenanceSuffix
	}
	ops := []FileOp{{Op: "remove_link", Path: path}}
	if goos == nodeOSWindows {
		ops = append(ops, FileOp{Op: "remove_link", Path: legacy})
	}
	return ops
}

// agentSiteEntry reads the facts of one site, reporting false when the node
// does not have it.
func agentSiteEntry(ctx context.Context, node *model.Node, name string, withContent bool) (SiteEntry, bool, error) {
	response, err := ClientFor(node).Sites(ctx, name, withContent)
	if err != nil {
		return SiteEntry{}, false, err
	}
	for _, entry := range response.Data {
		if entry.Name == name {
			return entry, true, nil
		}
	}
	return SiteEntry{}, false, nil
}

// agentSiteContent returns the current content of a site. The list carries the
// content when the node could include it; a large or omitted file is read back
// through the config endpoint so a save never starts from a truncated copy.
func agentSiteContent(ctx context.Context, node *model.Node, entry SiteEntry) (string, error) {
	if entry.ContentSHA256 != "" && !entry.ContentOmitted {
		return entry.Content, nil
	}
	content, _, err := ClientFor(node).ReadFile(ctx, agentSiteAvailablePath(entry.Name))
	return content, err
}

// agentSiteContentSHA256 returns the digest of the current site file, the
// if_match a write must send.
func agentSiteContentSHA256(ctx context.Context, node *model.Node, entry SiteEntry) (string, error) {
	if entry.ContentSHA256 != "" {
		return entry.ContentSHA256, nil
	}
	_, sha256, err := ClientFor(node).ReadFile(ctx, agentSiteAvailablePath(entry.Name))
	return sha256, err
}

// GetSite builds the answer of GET /api/sites/:name, whose shape is
// site.Site. A basic-mode site is parsed and tokenized on the controller; an
// advanced-mode site is returned verbatim, exactly like the local handler.
func GetSite(ctx context.Context, node *model.Node, name string) (*site.Site, error) {
	if err := ValidateSiteName(name); err != nil {
		return nil, err
	}
	entry, exists, err := agentSiteEntry(ctx, node, name, true)
	if err != nil {
		return nil, err
	}
	if !exists {
		return nil, &Error{Status: http.StatusNotFound, Message: "file not found"}
	}
	if entry.Error != "" {
		return nil, &Error{Status: http.StatusInternalServerError, Message: "the site file could not be read on the agent node"}
	}

	content, err := agentSiteContent(ctx, node, entry)
	if err != nil {
		return nil, err
	}
	meta, err := SiteMetaFor(ctx, node.ID, name)
	if err != nil {
		return nil, err
	}

	siteModel := &model.Site{
		Path:          entry.AvailablePath,
		Description:   meta.Description,
		Advanced:      meta.Advanced,
		SyncNodeIDs:   []uint64{},
		Namespace:     nil,
		NamespaceID:   0,
		RemoteEnabled: false,
	}

	detail := &site.Site{
		Site:       siteModel,
		Name:       entry.Name,
		ModifiedAt: entry.ModifiedAt,
		Status:     site.Status(entry.Status),
		Filepath:   entry.AvailablePath,
	}
	resolver := newProxyTargetResolver(ctx, node)
	detail.ProxyTargets = resolver.expand(site.BuildIndex(entry.AvailablePath, []byte(content)).ProxyTargets)

	if meta.Advanced {
		detail.Config = content
		return detail, nil
	}

	ngxConfig, err := nginx.ParseNgxConfigByContent(content)
	if err != nil {
		return nil, err
	}
	// The site editor keeps the name of the tokenized configuration and uses it
	// for the next save and for the file it re-reads after a failed one. A
	// content-only parse has no file name and would leave "." there, so the
	// editor would save to "sites-available/." instead of this site. Name it
	// exactly like the local handler does.
	ngxConfig.Name = entry.Name
	ngxConfig.FileName = entry.AvailablePath
	detail.Config = ngxConfig.FmtCode()
	detail.Tokenized = ngxConfig
	return detail, nil
}

// SaveSite validates a site on the controller and writes it through one file
// transaction. The content is generated on the controller; the node only
// writes, tests and reloads. A site that already exists is written with the
// digest the controller read as if_match, so a concurrent change is refused
// with a 409 instead of being overwritten.
func SaveSite(ctx context.Context, node *model.Node, name string, input SiteSaveInput) (*site.Site, error) {
	if err := ValidateSiteName(name); err != nil {
		return nil, err
	}

	// The controller runs the same directive policy as the node before reading
	// or writing anything: a restricted js_*, perl*, user root or restricted
	// load_module statement is rejected here and never sent. The node always
	// enforces the same denylist, regardless of allow_restricted_directives.
	if err := config.ValidateConfigContent(input.Content); err != nil {
		return nil, err
	}

	entry, exists, err := agentSiteEntry(ctx, node, name, true)
	if err != nil {
		return nil, err
	}
	if exists && !input.Overwrite {
		return nil, &Error{Status: http.StatusConflict, Message: "destination file already exists"}
	}

	ifMatch := "absent"
	if exists {
		ifMatch, err = agentSiteContentSHA256(ctx, node, entry)
		if err != nil {
			return nil, err
		}
	}

	mode := agentSiteFileMode
	request := ApplyRequest{
		Ops: []FileOp{{
			Op:      "write",
			Path:    agentSiteAvailablePath(name),
			Content: input.Content,
			Mode:    &mode,
			IfMatch: ifMatch,
		}},
		Apply: agentSiteSaveApply(exists, entry.Status, input.PostAction),
	}
	if _, err := ClientFor(node).ApplyFiles(ctx, request); err != nil {
		return nil, err
	}

	if err := agentSaveSiteDescription(ctx, node.ID, name, input.Description); err != nil {
		logger.Warnf("Site %q was saved on node #%d but its description was not stored: %v", name, node.ID, err)
	}

	return GetSite(ctx, node, name)
}

// agentSiteSaveApply picks the apply mode of a site save, matching the local
// handler: a draft that is not enabled is not tested, an enabled site is tested
// and reloaded only when the caller asked for it, and otherwise only tested.
func agentSiteSaveApply(exists bool, status string, postAction string) string {
	if !exists || status != string(site.StatusEnabled) {
		return "none"
	}
	if postAction == model.PostSyncActionReloadNginx {
		return "reload"
	}
	return "test"
}

// agentSaveSiteDescription stores the description of one site, keeping the
// advanced-mode flag the editor already chose.
func agentSaveSiteDescription(ctx context.Context, nodeID uint64, name string, description string) error {
	meta, err := SiteMetaFor(ctx, nodeID, name)
	if err != nil {
		return err
	}
	meta.Description = strings.TrimSpace(description)
	return SaveSiteMeta(ctx, nodeID, name, meta)
}

// EnableSite links the site into sites-enabled through one transaction. It is
// idempotent: an enabled site answers ok without touching the node.
func EnableSite(ctx context.Context, node *model.Node, name string) error {
	if err := ValidateSiteName(name); err != nil {
		return err
	}
	entry, exists, err := agentSiteEntry(ctx, node, name, false)
	if err != nil {
		return err
	}
	if !exists {
		return &Error{Status: http.StatusNotFound, Message: "site not found"}
	}
	if entry.Status == string(site.StatusEnabled) {
		return nil
	}

	goos := nodeOperatingSystem(ctx, node)
	var ops []FileOp
	// The standalone agent never creates the maintenance marker, but a node
	// that was managed by the full binary may still have one.
	if entry.Status == string(site.StatusMaintenance) {
		ops = append(ops, FileOp{
			Op:   "remove_link",
			Path: agentSiteMaintenancePath(name, goos),
		})
	}
	ops = append(ops, FileOp{
		Op:     "symlink",
		Path:   agentSiteEnabledPath(name, goos),
		Target: "../" + agentSiteAvailablePath(name),
	})
	if _, err := ClientFor(node).ApplyFiles(ctx, ApplyRequest{Ops: ops, Apply: "reload"}); err != nil {
		return err
	}
	return nil
}

// DisableSite removes the site from sites-enabled. It also clears a leftover
// maintenance marker, which the standalone agent does not create itself.
func DisableSite(ctx context.Context, node *model.Node, name string) error {
	if err := ValidateSiteName(name); err != nil {
		return err
	}
	entry, exists, err := agentSiteEntry(ctx, node, name, false)
	if err != nil {
		return err
	}
	if !exists {
		return &Error{Status: http.StatusNotFound, Message: "site not found"}
	}

	var ops []FileOp
	switch entry.Status {
	case string(site.StatusEnabled):
		ops = agentSiteRemoveLinkOps(name, nodeOperatingSystem(ctx, node), false)
	case string(site.StatusMaintenance):
		ops = agentSiteRemoveLinkOps(name, nodeOperatingSystem(ctx, node), true)
	default:
		// Already disabled: keep the operation idempotent so a cluster sync
		// can converge a node without an unnecessary reload.
		return nil
	}

	if _, err := ClientFor(node).ApplyFiles(ctx, ApplyRequest{Ops: ops, Apply: "reload"}); err != nil {
		return err
	}
	return nil
}

// DeleteSite removes a disabled site. The local API refuses to delete an
// enabled or maintenance site, so the node is never asked to drop a file nginx
// still loads.
func DeleteSite(ctx context.Context, node *model.Node, name string) error {
	if err := ValidateSiteName(name); err != nil {
		return err
	}
	entry, exists, err := agentSiteEntry(ctx, node, name, false)
	if err != nil {
		return err
	}
	if !exists {
		return &Error{Status: http.StatusNotFound, Message: "site not found"}
	}
	switch entry.Status {
	case string(site.StatusEnabled):
		return &Error{Status: http.StatusConflict, Message: "site is enabled"}
	case string(site.StatusMaintenance):
		return &Error{Status: http.StatusConflict, Message: "site is in maintenance mode"}
	}

	request := ApplyRequest{
		Ops:   []FileOp{{Op: "remove", Path: agentSiteAvailablePath(name)}},
		Apply: "none",
	}
	if _, err := ClientFor(node).ApplyFiles(ctx, request); err != nil {
		return err
	}

	// The file is gone; a metadata cleanup failure must not turn the delete
	// into an error the caller would retry.
	if err := agentDeleteSiteMeta(ctx, node.ID, name); err != nil {
		logger.Warnf("Site %q was deleted on node #%d but its metadata was not removed: %v", name, node.ID, err)
	}
	return nil
}

// RenameSite renames a site and recreates its enabled link. The rename and the
// relink are one transaction, so a failed node test restores both.
func RenameSite(ctx context.Context, node *model.Node, oldName string, newName string) error {
	if err := ValidateSiteName(oldName); err != nil {
		return err
	}
	if err := ValidateSiteName(newName); err != nil {
		return err
	}
	if oldName == newName {
		return nil
	}

	entry, exists, err := agentSiteEntry(ctx, node, oldName, true)
	if err != nil {
		return err
	}
	if !exists {
		return &Error{Status: http.StatusNotFound, Message: "site not found"}
	}
	if entry.Status == string(site.StatusMaintenance) {
		return &Error{Status: http.StatusConflict, Message: "site is in maintenance mode"}
	}

	_, destinationExists, err := agentSiteEntry(ctx, node, newName, false)
	if err != nil {
		return err
	}
	if destinationExists {
		return &Error{Status: http.StatusConflict, Message: "destination file already exists"}
	}

	ifMatch, err := agentSiteContentSHA256(ctx, node, entry)
	if err != nil {
		return err
	}

	ops := []FileOp{{
		Op:      "rename",
		From:    agentSiteAvailablePath(oldName),
		To:      agentSiteAvailablePath(newName),
		IfMatch: ifMatch,
	}}
	relinked := false
	if entry.Status == string(site.StatusEnabled) {
		goos := nodeOperatingSystem(ctx, node)
		ops = append(ops, agentSiteRemoveLinkOps(oldName, goos, false)...)
		ops = append(ops, FileOp{
			Op:     "symlink",
			Path:   agentSiteEnabledPath(newName, goos),
			Target: "../" + agentSiteAvailablePath(newName),
		})
		relinked = true
	}

	apply := "none"
	if relinked {
		apply = "reload"
	}
	if _, err := ClientFor(node).ApplyFiles(ctx, ApplyRequest{Ops: ops, Apply: apply}); err != nil {
		return err
	}

	if err := agentMoveSiteMeta(ctx, node.ID, oldName, newName); err != nil {
		logger.Warnf("Site %q was renamed to %q on node #%d but its metadata was not migrated: %v",
			oldName, newName, node.ID, err)
	}
	return nil
}

// DuplicateSite copies a site to a new name without enabling or testing it,
// matching the local duplicate.
func DuplicateSite(ctx context.Context, node *model.Node, source string, destination string) error {
	if err := ValidateSiteName(source); err != nil {
		return err
	}
	if err := ValidateSiteName(destination); err != nil {
		return err
	}

	entry, exists, err := agentSiteEntry(ctx, node, source, true)
	if err != nil {
		return err
	}
	if !exists {
		return &Error{Status: http.StatusNotFound, Message: "site not found"}
	}
	_, destinationExists, err := agentSiteEntry(ctx, node, destination, false)
	if err != nil {
		return err
	}
	if destinationExists {
		return &Error{Status: http.StatusConflict, Message: "destination file already exists"}
	}

	content, err := agentSiteContent(ctx, node, entry)
	if err != nil {
		return err
	}
	if err := config.ValidateConfigContent(content); err != nil {
		return err
	}

	mode := agentSiteFileMode
	request := ApplyRequest{
		Ops: []FileOp{{
			Op:      "write",
			Path:    agentSiteAvailablePath(destination),
			Content: content,
			Mode:    &mode,
			IfMatch: "absent",
		}},
		Apply: "none",
	}
	_, err = ClientFor(node).ApplyFiles(ctx, request)
	return err
}

// AdvanceSite stores the basic/advanced editor mode on the controller. It never
// touches the node.
func AdvanceSite(ctx context.Context, node *model.Node, name string, advanced bool) error {
	if err := ValidateSiteName(name); err != nil {
		return err
	}
	meta, err := SiteMetaFor(ctx, node.ID, name)
	if err != nil {
		return err
	}
	meta.Advanced = advanced
	return SaveSiteMeta(ctx, node.ID, name, meta)
}

// SetSitesEnabled enables or disables several sites in one file transaction:
// either every change is applied and the node reloads once, or nothing
// changes. The local implementation applies the sites one by one; the
// controller-side batch is deliberately all-or-nothing, see
// design/sites-upstream.md §6.1.
func SetSitesEnabled(ctx context.Context, node *model.Node, names []string, enabled bool) error {
	unique := make([]string, 0, len(names))
	seen := make(map[string]bool, len(names))
	for _, name := range names {
		if err := ValidateSiteName(name); err != nil {
			return err
		}
		if seen[name] {
			continue
		}
		seen[name] = true
		unique = append(unique, name)
	}
	if len(unique) == 0 {
		return &Error{Status: http.StatusBadRequest, Message: "the batch is empty"}
	}

	response, err := ClientFor(node).Sites(ctx, "", false)
	if err != nil {
		return err
	}
	entries := make(map[string]SiteEntry, len(response.Data))
	for _, entry := range response.Data {
		entries[entry.Name] = entry
	}

	// Every name is checked before any operation is built, so a batch that
	// names a missing site writes nothing.
	for _, name := range unique {
		if _, ok := entries[name]; !ok {
			return &Error{
				Status:  http.StatusNotFound,
				Message: fmt.Sprintf("site %s not found", name),
			}
		}
	}

	var ops []FileOp
	goos := nodeOperatingSystem(ctx, node)
	for _, name := range unique {
		entry := entries[name]
		if enabled {
			if entry.Status == string(site.StatusEnabled) {
				continue
			}
			if entry.Status == string(site.StatusMaintenance) {
				ops = append(ops, agentSiteRemoveLinkOps(name, goos, true)...)
			}
			ops = append(ops, FileOp{
				Op:     "symlink",
				Path:   agentSiteEnabledPath(name, goos),
				Target: "../" + agentSiteAvailablePath(name),
			})
			continue
		}

		switch entry.Status {
		case string(site.StatusEnabled):
			ops = append(ops, agentSiteRemoveLinkOps(name, goos, false)...)
		case string(site.StatusMaintenance):
			ops = append(ops, agentSiteRemoveLinkOps(name, goos, true)...)
		}
	}

	if len(ops) == 0 {
		return nil
	}
	if len(ops) > agentMaxApplyOps {
		return &Error{
			Status:  http.StatusBadRequest,
			Message: "too many sites in one batch; enable or disable fewer sites at once",
		}
	}
	_, err = ClientFor(node).ApplyFiles(ctx, ApplyRequest{Ops: ops, Apply: "reload"})
	return err
}

// SiteLogs resolves the access and error log paths of a site. Missing types
// fall back to the log defaults the agent reported, and the whitelist verdict
// is the controller's own, exactly like the local log endpoint.
func SiteLogs(ctx context.Context, node *model.Node, info *Info, name string) ([]site.LogEntry, error) {
	if err := ValidateSiteName(name); err != nil {
		return nil, err
	}
	entry, exists, err := agentSiteEntry(ctx, node, name, true)
	if err != nil {
		return nil, err
	}
	if !exists {
		return nil, &Error{Status: http.StatusNotFound, Message: "site not found"}
	}
	content, err := agentSiteContent(ctx, node, entry)
	if err != nil {
		return nil, err
	}
	directives := utils.ScanLogDirectives(info.LogDefaults.Prefix, []byte(content))
	return buildAgentSiteLogEntries(directives, info.LogDefaults, utils.IsValidLogPath), nil
}

// agentDeleteSiteMeta removes the controller-side metadata of a deleted site.
// It is hard-deleted: a soft-deleted row would keep the unique (node, name)
// pair and swallow the metadata of a site created later under the same name.
func agentDeleteSiteMeta(ctx context.Context, nodeID uint64, name string) error {
	db, err := metaDatabase()
	if err != nil {
		return err
	}
	if nodeID == 0 || name == "" {
		return nil
	}
	err = db.WithContext(ctx).
		Unscoped().
		Where("node_id = ? AND name = ?", nodeID, name).
		Delete(&model.AgentSiteMeta{}).Error
	if err != nil {
		return fmt.Errorf("delete site metadata: %w", err)
	}
	return nil
}

// agentMoveSiteMeta carries the metadata of a renamed site to its new name.
// A site without a stored row migrates the zero value, which is the same as no
// metadata, and still removes the old row so a later site created under the
// old name does not inherit it.
func agentMoveSiteMeta(ctx context.Context, nodeID uint64, oldName string, newName string) error {
	meta, err := SiteMetaFor(ctx, nodeID, oldName)
	if err != nil {
		return err
	}
	if err := SaveSiteMeta(ctx, nodeID, newName, meta); err != nil {
		return err
	}
	return agentDeleteSiteMeta(ctx, nodeID, oldName)
}
