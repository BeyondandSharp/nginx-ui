package agentnode

import (
	"context"
	"strings"

	"github.com/0xJacky/Nginx-UI/internal/access_list"
	"github.com/0xJacky/Nginx-UI/internal/config"
	"github.com/0xJacky/Nginx-UI/internal/nginx_log/utils"
	"github.com/0xJacky/Nginx-UI/internal/site"
	"github.com/0xJacky/Nginx-UI/internal/upstream"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/uozi-tech/cosy/logger"
)

// SiteListOptions mirrors the query parameters of GET /api/sites. A standalone
// agent has no search index and no namespaces, so search matches the site name
// and its content, and namespace filtering does not exist.
type SiteListOptions struct {
	Search  string
	Name    string
	Status  string
	OrderBy string
	Sort    string
}

// ListSites reads the site facts of a node and turns them into the records of
// GET /api/sites. The content is fetched in the same request so the controller
// can build URLs, proxy targets, access summaries and log paths without
// touching the node again.
func ListSites(ctx context.Context, node *model.Node, info *Info, options SiteListOptions) ([]config.Config, error) {
	response, err := ClientFor(node).Sites(ctx, "", true)
	if err != nil {
		return nil, err
	}
	metadata, err := agentSiteMetadata(ctx, node.ID)
	if err != nil {
		return nil, err
	}

	resolver := newProxyTargetResolver(ctx, node)
	var records []config.Config
	for _, entry := range response.Data {
		if !agentSiteMatches(entry, options) {
			continue
		}
		records = append(records, buildAgentSiteRecord(entry, metadata[entry.Name], info, resolver))
	}

	order := options.Sort
	if order == "" {
		order = "desc"
	}
	records = config.Sort(options.OrderBy, order, records)
	for index := range records {
		records[index].Index = uint64(index + 1)
	}
	return records, nil
}

// agentSiteMatches applies the list filters of the local site list. The local
// implementation uses a fuzzy search index over names and contents; like the
// fallback it already has when the index is unavailable, the controller does a
// case-insensitive substring match instead.
func agentSiteMatches(entry SiteEntry, options SiteListOptions) bool {
	if options.Name != "" && !strings.Contains(entry.Name, options.Name) {
		return false
	}
	if options.Status != "" && entry.Status != options.Status {
		return false
	}
	if options.Search != "" {
		needle := strings.ToLower(options.Search)
		if !strings.Contains(strings.ToLower(entry.Name), needle) &&
			!strings.Contains(strings.ToLower(entry.Content), needle) {
			return false
		}
	}
	return true
}

// buildAgentSiteRecord builds one row of the site list from the facts of one
// site file. A site whose metadata could not be read still appears with its
// status; the fields that would require a successful parse stay empty, which is
// how the local list shows a broken configuration instead of failing the page.
func buildAgentSiteRecord(entry SiteEntry, meta SiteMeta, info *Info, resolver *proxyTargetResolver) config.Config {
	record := config.Config{
		Name:        entry.Name,
		Description: meta.Description,
		ModifiedAt:  entry.ModifiedAt,
		Size:        entry.Size,
		Status:      config.Status(entry.Status),
	}
	if entry.Error != "" {
		logger.Warnf("Agent site %q could not be inspected: %s", entry.Name, entry.Error)
		return record
	}

	content := []byte(entry.Content)
	index := site.BuildIndex(entry.AvailablePath, content)
	record.Urls = index.Urls
	record.ProxyTargets = resolver.expand(index.ProxyTargets)
	record.AccessMode, record.AccessList = access_list.Summarize(entry.Content)

	// BuildIndex scans the log directives against the controller's nginx
	// prefix; on a node they must be resolved against the prefix the agent
	// reported, so they are scanned again here.
	directives := utils.ScanLogDirectives(info.LogDefaults.Prefix, content)
	logPaths := resolveAgentSiteLogPaths(directives, info.LogDefaults, utils.IsValidLogPath)
	record.AccessLogPath = logPaths.accessPath
	record.AccessLogInherited = logPaths.accessInherited
	record.ErrorLogPath = logPaths.errorPath
	record.ErrorLogInherited = logPaths.errorInherited

	return record
}

// agentSiteLogPaths is the subset of site.LogPaths the list and the log
// endpoint need. It is kept local because internal/site does not export the
// resolver: only the file-system based GetLogs is exported, and the controller
// must resolve the defaults from the agent instead of its own nginx.
type agentSiteLogPaths struct {
	accessPath      string
	accessInherited bool
	errorPath       string
	errorInherited  bool
}

// buildAgentSiteLogEntries mirrors internal/site.buildLogEntries: directives
// are deduplicated, and a type the site declares no file directive for falls
// back to the agent's default log path and is marked as inherited.
func buildAgentSiteLogEntries(directives []utils.LogDirective, defaults LogDefaults, isValid func(string) bool) []site.LogEntry {
	entries := make([]site.LogEntry, 0, len(directives))
	seen := make(map[string]bool)
	hasAccess := false
	hasError := false

	for _, directive := range directives {
		key := directive.Type + "|" + directive.Path
		if seen[key] {
			continue
		}
		seen[key] = true

		switch directive.Type {
		case "access":
			hasAccess = true
		case "error":
			hasError = true
		}

		entries = append(entries, site.LogEntry{
			Type:  directive.Type,
			Path:  directive.Path,
			Valid: isValid(directive.Path),
		})
	}

	if !hasAccess && defaults.Access != "" {
		entries = append(entries, site.LogEntry{
			Type:      "access",
			Path:      defaults.Access,
			Inherited: true,
			Valid:     isValid(defaults.Access),
		})
	}
	if !hasError && defaults.Error != "" {
		entries = append(entries, site.LogEntry{
			Type:      "error",
			Path:      defaults.Error,
			Inherited: true,
			Valid:     isValid(defaults.Error),
		})
	}

	return entries
}

// resolveAgentSiteLogPaths picks the log a per-site action should use: the
// first valid directive of the site itself, else the agent's default log when
// it is valid.
func resolveAgentSiteLogPaths(directives []utils.LogDirective, defaults LogDefaults, isValid func(string) bool) agentSiteLogPaths {
	entries := buildAgentSiteLogEntries(directives, defaults, isValid)

	pick := func(logType string) (string, bool) {
		var inherited *site.LogEntry
		for i := range entries {
			entry := &entries[i]
			if entry.Type != logType || !entry.Valid {
				continue
			}
			if !entry.Inherited {
				return entry.Path, false
			}
			if inherited == nil {
				inherited = entry
			}
		}
		if inherited != nil {
			return inherited.Path, true
		}
		return "", false
	}

	var paths agentSiteLogPaths
	paths.accessPath, paths.accessInherited = pick("access")
	paths.errorPath, paths.errorInherited = pick("error")
	return paths
}

// agentSiteMetadata returns the controller-side metadata of every site of a
// node in one query.
func agentSiteMetadata(ctx context.Context, nodeID uint64) (map[string]SiteMeta, error) {
	metadata := make(map[string]SiteMeta)
	db, err := metaDatabase()
	if err != nil {
		return nil, err
	}
	if nodeID == 0 {
		return metadata, nil
	}
	var records []model.AgentSiteMeta
	if err := db.WithContext(ctx).Where("node_id = ?", nodeID).Find(&records).Error; err != nil {
		return nil, err
	}
	for _, record := range records {
		metadata[record.Name] = SiteMeta{
			Description: record.Description,
			Advanced:    record.Advanced,
		}
	}
	return metadata, nil
}

// proxyTargetResolver expands the upstream groups a site references into the
// server addresses of the node. The definitions live in the node's conf.d, so
// they are read on demand and cached for the lifetime of one controller
// request; a group the controller cannot find is left as the site wrote it.
type proxyTargetResolver struct {
	ctx    context.Context
	client *Client
	groups map[string][]site.ProxyTarget
}

func newProxyTargetResolver(ctx context.Context, node *model.Node) *proxyTargetResolver {
	return &proxyTargetResolver{
		ctx:    ctx,
		client: ClientFor(node),
		groups: make(map[string][]site.ProxyTarget),
	}
}

// expand replaces a proxy target that names an upstream group with that
// group's servers, matching internal/site and api/sites.
func (r *proxyTargetResolver) expand(targets []site.ProxyTarget) []site.ProxyTarget {
	if len(targets) == 0 {
		return targets
	}
	expanded := make([]site.ProxyTarget, 0, len(targets))
	for _, target := range targets {
		if servers := r.serversFor(target.Host); len(servers) > 0 {
			for _, server := range servers {
				expanded = append(expanded, site.ProxyTarget{
					Host: server.Host,
					Port: server.Port,
					Type: server.Type,
				})
			}
			continue
		}
		expanded = append(expanded, site.ProxyTarget{
			Host: target.Host,
			Port: target.Port,
			Type: target.Type,
		})
	}
	return expanded
}

// serversFor returns the servers of one upstream group, or nil when the group
// is not a managed upstream of the node. Managed upstreams are stored in
// conf.d/upstream-<name>.conf (see api/agentnode upstream creation), so the
// controller can resolve a reference with one targeted read instead of
// listing the whole configuration tree for every list request.
func (r *proxyTargetResolver) serversFor(host string) []site.ProxyTarget {
	if servers, ok := r.groups[host]; ok {
		return servers
	}
	r.groups[host] = nil
	if !agentUpstreamGroupCandidate(host) {
		return nil
	}
	content, _, err := r.client.ReadFile(r.ctx, "conf.d/upstream-"+host+".conf")
	if err != nil {
		return nil
	}
	parsed := upstream.ParseProxyTargetsAndUpstreamsFromRawContent(content)
	servers := parsed.Upstreams[host]
	if len(servers) == 0 {
		return nil
	}
	r.groups[host] = servers
	return servers
}

// agentUpstreamGroupCandidate reports whether host can name a managed upstream
// group. Addresses (a port, IPv4/IPv6), Unix sockets and paths cannot, which
// keeps the controller from issuing a read for every proxy_pass host without
// losing a realistic group name.
func agentUpstreamGroupCandidate(host string) bool {
	if host == "" || host == "localhost" || strings.ContainsAny(host, ".:/\\$") {
		return false
	}
	for _, char := range host {
		switch {
		case char >= 'a' && char <= 'z',
			char >= 'A' && char <= 'Z',
			char >= '0' && char <= '9',
			char == '_', char == '-':
			continue
		default:
			return false
		}
	}
	return true
}
