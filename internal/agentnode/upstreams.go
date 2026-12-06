package agentnode

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/0xJacky/Nginx-UI/internal/nginx"
	"github.com/0xJacky/Nginx-UI/internal/upstream"
	"github.com/0xJacky/Nginx-UI/internal/upstream/convert"
	"github.com/0xJacky/Nginx-UI/internal/upstream/managed"
	"github.com/0xJacky/Nginx-UI/internal/upstream/serverstate"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/uozi-tech/cosy"
	"github.com/uozi-tech/cosy/logger"
)

// The directories of an agent's nginx configuration tree the upstream pages
// read. Every path handed to the agent is relative to its conf dir, so the
// controller never assumes where that directory is.
const (
	agentSitesDir = "sites-available"
	agentConfDDir = "conf.d"
	// agentConfigsPath lists the files of a directory on the agent.
	agentConfigsPath = "/api/configs"
)

// AgentFile is one configuration file read from a standalone agent node.
type AgentFile struct {
	// Path is the absolute path on the agent. The upstream API reports it to
	// the browser and the controller uses it as the key of reference scans.
	Path string
	// RelPath is the path relative to the agent's conf dir, the form
	// Client.ApplyFiles accepts.
	RelPath string
	// Name is the site name or the conf.d file name.
	Name string
	// Content is the file text.
	Content string
	// SHA256 is the digest of Content and the expected old value of a write.
	SHA256 string
	// Site reports whether the file lives in sites-available.
	Site bool
}

// AgentConfig is the configuration fact set of one agent node that answers the
// upstream endpoints depend on. It is read once per request: the controller
// parses it locally and never asks the agent to parse nginx semantics.
type AgentConfig struct {
	ConfDir string
	Files   []AgentFile
}

// ExternalUpstream is an upstream block defined outside the managed files, for
// example inside a site configuration. Its shape matches the answer of the
// original handler in api/upstream so the frontend types stay unchanged.
type ExternalUpstream struct {
	Name       string               `json:"name"`
	Servers    []serverstate.Server `json:"servers"`
	ConfigPath string               `json:"config_path"`
	Source     serverstate.Source   `json:"source"`
	// Zone holds the parameters of the block's zone directive, which a
	// conversion keeps; empty when the block has none.
	Zone string `json:"zone,omitempty"`
	// ReadOnly is set when the file could not be read back, so the servers
	// cannot be toggled. Every file this controller reports was read, so it
	// stays false; the field exists for the frontend contract.
	ReadOnly bool `json:"read_only"`
}

// UpstreamList is the answer of the managed upstream list.
type UpstreamList struct {
	Data     []*managed.Detail
	External []ExternalUpstream
	// Dir is the agent's conf.d directory, shown in the dialog that creates
	// a managed group.
	Dir string
}

// ReadAgentConfig reads the site and conf.d files of an agent node. Content the
// site list omitted is read back one file at a time; a single unreadable file
// is skipped with a warning so the rest of the page still answers.
func ReadAgentConfig(ctx context.Context, node *model.Node) (*AgentConfig, error) {
	client := ClientFor(node)
	sites, err := client.Sites(ctx, "", true)
	if err != nil {
		return nil, err
	}

	confDir := path.Clean(sites.ConfDir)
	cfg := &AgentConfig{ConfDir: confDir, Files: make([]AgentFile, 0, len(sites.Data))}

	for _, entry := range sites.Data {
		if entry.Name == "" {
			continue
		}
		content, digest := entry.Content, entry.ContentSHA256
		if entry.ContentOmitted || (content == "" && entry.Size > 0) {
			content, digest, err = client.ReadFile(ctx, agentSitesDir+"/"+entry.Name)
			if err != nil {
				logger.Warnf("read site %s of agent node %s: %v", entry.Name, nodeLabel(node), err)
				continue
			}
		}
		if digest == "" {
			digest = contentDigest(content)
		}
		rel := agentSitesDir + "/" + entry.Name
		cfg.Files = append(cfg.Files, AgentFile{
			Path:    joinAgentPath(confDir, rel),
			RelPath: rel,
			Name:    entry.Name,
			Content: content,
			SHA256:  digest,
			Site:    true,
		})
	}

	entries, err := listAgentConfigDir(ctx, client, agentConfDDir)
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		if entry.IsDir || !strings.HasSuffix(entry.Name, ".conf") {
			continue
		}
		rel := agentConfDDir + "/" + entry.Name
		content, digest, err := client.ReadFile(ctx, rel)
		if err != nil {
			logger.Warnf("read %s of agent node %s: %v", rel, nodeLabel(node), err)
			continue
		}
		cfg.Files = append(cfg.Files, AgentFile{
			Path:    joinAgentPath(confDir, rel),
			RelPath: rel,
			Name:    entry.Name,
			Content: content,
			SHA256:  digest,
		})
	}

	return cfg, nil
}

// agentConfigEntry is one entry of GET /api/configs.
type agentConfigEntry struct {
	Name  string `json:"name"`
	IsDir bool   `json:"is_dir"`
}

// listAgentConfigDir lists the direct children of a directory on the agent.
func listAgentConfigDir(ctx context.Context, client *Client, dir string) ([]agentConfigEntry, error) {
	values := url.Values{}
	values.Set("dir", "/"+dir)
	var response struct {
		Data []agentConfigEntry `json:"data"`
	}
	if err := client.Do(ctx, http.MethodGet, agentConfigsPath, values, nil, &response); err != nil {
		return nil, err
	}
	return response.Data, nil
}

// File returns the file stored under relPath, which is relative to the agent's
// conf dir.
func (c *AgentConfig) File(relPath string) (*AgentFile, bool) {
	relPath = path.Clean(strings.TrimPrefix(relPath, "/"))
	for i := range c.Files {
		if c.Files[i].RelPath == relPath {
			return &c.Files[i], true
		}
	}
	return nil, false
}

// contentMap maps the absolute path of every file to its content, the input of
// managed.FindReferencesIn.
func (c *AgentConfig) contentMap() map[string]string {
	files := make(map[string]string, len(c.Files))
	for _, file := range c.Files {
		files[file.Path] = file.Content
	}
	return files
}

// sourceOf reports the file kind of an upstream block the same way the
// original scanner does: a site by name or a config by its path relative to
// the conf dir.
func (c *AgentConfig) sourceOf(file *AgentFile) serverstate.Source {
	if file.Site {
		return serverstate.Source{Type: serverstate.SourceSite, Name: file.Name}
	}
	return serverstate.Source{Type: serverstate.SourceConfig, Name: file.RelPath}
}

// definedElsewhere returns the file that already defines an http upstream
// called name, ignoring skipRel. nginx rejects duplicate upstream names, so
// this turns a cryptic `nginx -t` failure into a clear one.
func (c *AgentConfig) definedElsewhere(name, skipRel string) string {
	for i := range c.Files {
		file := &c.Files[i]
		if file.RelPath == skipRel {
			continue
		}
		for _, block := range serverstate.ParseBlocks(file.Content) {
			if block.Name != name {
				continue
			}
			// Stream upstreams live in their own namespace and do not clash.
			if block.Parent == "" || block.Parent == nginx.Http {
				return file.Path
			}
		}
	}
	return ""
}

// managedDetail wraps a parsed managed upstream for the API. It resolves the
// availability key of every server and scans the references locally.
func (c *AgentConfig) managedDetail(name string, file *AgentFile, u *managed.Upstream) *managed.Detail {
	detail := &managed.Detail{
		Upstream:   *u,
		Path:       file.Path,
		Content:    file.Content,
		References: managed.FindReferencesIn(c.contentMap(), name),
	}
	detail.Servers = managedServersWithSockets(u.Servers)
	return detail
}

// ListUpstreams returns the managed upstream groups and the upstream blocks
// found elsewhere in the agent configuration.
func ListUpstreams(ctx context.Context, node *model.Node) (*UpstreamList, error) {
	cfg, err := ReadAgentConfig(ctx, node)
	if err != nil {
		return nil, err
	}

	list := &UpstreamList{
		Data:     make([]*managed.Detail, 0),
		External: make([]ExternalUpstream, 0),
		Dir:      joinAgentPath(cfg.ConfDir, agentConfDDir),
	}

	// Files that follow the managed naming scheme but were edited into
	// something managed.Parse does not accept are not managed; their blocks
	// still show up as regular upstream definitions below.
	managedFiles := make(map[string]bool, len(cfg.Files))
	for i := range cfg.Files {
		file := &cfg.Files[i]
		if file.Site {
			continue
		}
		name, ok := managed.NameFromFile(file.Name)
		if !ok {
			continue
		}
		u, err := managed.Parse(name, file.Content)
		if err != nil {
			logger.Debugf("skip upstream file %s of agent node %s: %v", file.RelPath, nodeLabel(node), err)
			continue
		}
		managedFiles[file.RelPath] = true
		list.Data = append(list.Data, cfg.managedDetail(name, file, u))
	}
	sort.Slice(list.Data, func(i, j int) bool { return list.Data[i].Name < list.Data[j].Name })

	for i := range cfg.Files {
		file := &cfg.Files[i]
		if managedFiles[file.RelPath] {
			continue
		}
		source := cfg.sourceOf(file)
		for _, block := range serverstate.ParseBlocks(file.Content) {
			if block.End == 0 {
				continue
			}
			list.External = append(list.External, ExternalUpstream{
				Name:       block.Name,
				Servers:    serversFromBlock(block),
				ConfigPath: file.Path,
				Source:     source,
				Zone:       zoneParams(block),
			})
		}
	}
	sort.SliceStable(list.External, func(i, j int) bool {
		if list.External[i].Name != list.External[j].Name {
			return list.External[i].Name < list.External[j].Name
		}
		return list.External[i].ConfigPath < list.External[j].ConfigPath
	})

	return list, nil
}

// GetUpstream returns one managed upstream with its references.
func GetUpstream(ctx context.Context, node *model.Node, name string) (*managed.Detail, error) {
	if err := managed.ValidateName(name); err != nil {
		return nil, err
	}
	cfg, err := ReadAgentConfig(ctx, node)
	if err != nil {
		return nil, err
	}
	file, ok := cfg.File(agentConfDDir + "/" + managed.FileName(name))
	if !ok {
		return nil, cosy.WrapErrorWithParams(managed.ErrUpstreamNotFound, name)
	}
	u, err := managed.Parse(name, file.Content)
	if err != nil {
		return nil, err
	}
	return cfg.managedDetail(name, file, u), nil
}

// CreateUpstream generates the managed file locally and writes it to the agent
// in one transaction. The answer is built from the content that was sent, so a
// successful write never costs a read-back.
func CreateUpstream(ctx context.Context, node *model.Node, u *managed.Upstream) (*managed.Detail, error) {
	content, err := managed.Prepare(u)
	if err != nil {
		return nil, err
	}
	if err := managed.CheckUserName(u.Name); err != nil {
		return nil, err
	}

	cfg, err := ReadAgentConfig(ctx, node)
	if err != nil {
		return nil, err
	}
	rel := agentConfDDir + "/" + managed.FileName(u.Name)
	if _, ok := cfg.File(rel); ok {
		return nil, cosy.WrapErrorWithParams(managed.ErrUpstreamExists, u.Name)
	}
	if other := cfg.definedElsewhere(u.Name, rel); other != "" {
		return nil, cosy.WrapErrorWithParams(managed.ErrUpstreamNameConflict, other)
	}

	if err := applyFileWrite(ctx, node, rel, content, "absent", "reload"); err != nil {
		return nil, err
	}

	file := &AgentFile{
		Path:    joinAgentPath(cfg.ConfDir, rel),
		RelPath: rel,
		Name:    managed.FileName(u.Name),
		Content: content,
		SHA256:  contentDigest(content),
	}
	parsed, err := managed.Parse(u.Name, content)
	if err != nil {
		return nil, err
	}
	return cfg.managedDetail(u.Name, file, parsed), nil
}

// UpdateUpstream replaces a managed upstream. The file must exist and must be
// one the controller generated; a hand-written file that merely matches the
// naming scheme is refused instead of being silently rewritten.
func UpdateUpstream(ctx context.Context, node *model.Node, u *managed.Upstream) (*managed.Detail, error) {
	content, err := managed.Prepare(u)
	if err != nil {
		return nil, err
	}

	cfg, err := ReadAgentConfig(ctx, node)
	if err != nil {
		return nil, err
	}
	rel := agentConfDDir + "/" + managed.FileName(u.Name)
	file, ok := cfg.File(rel)
	if !ok {
		return nil, cosy.WrapErrorWithParams(managed.ErrUpstreamNotFound, u.Name)
	}
	if _, err := managed.Parse(u.Name, file.Content); err != nil {
		return nil, err
	}
	if other := cfg.definedElsewhere(u.Name, rel); other != "" {
		return nil, cosy.WrapErrorWithParams(managed.ErrUpstreamNameConflict, other)
	}

	if err := applyFileWrite(ctx, node, rel, content, file.SHA256, "reload"); err != nil {
		return nil, err
	}

	file.Content = content
	file.SHA256 = contentDigest(content)
	parsed, err := managed.Parse(u.Name, content)
	if err != nil {
		return nil, err
	}
	return cfg.managedDetail(u.Name, file, parsed), nil
}

// DeleteUpstream removes a managed upstream unless a site or config still
// proxies to it: nginx could no longer resolve the name, so every later
// `nginx -t` would fail.
func DeleteUpstream(ctx context.Context, node *model.Node, name string) error {
	if err := managed.ValidateName(name); err != nil {
		return err
	}

	cfg, err := ReadAgentConfig(ctx, node)
	if err != nil {
		return err
	}
	rel := agentConfDDir + "/" + managed.FileName(name)
	file, ok := cfg.File(rel)
	if !ok {
		return cosy.WrapErrorWithParams(managed.ErrUpstreamNotFound, name)
	}
	if _, err := managed.Parse(name, file.Content); err != nil {
		return err
	}

	references := managed.FindReferencesIn(cfg.contentMap(), name)
	if len(references) > 0 {
		names := make([]string, 0, len(references))
		for _, reference := range references {
			names = append(names, reference.Name)
		}
		return cosy.WrapErrorWithParams(managed.ErrUpstreamInUse, strings.Join(names, ", "))
	}

	_, err = ClientFor(node).ApplyFiles(ctx, ApplyRequest{
		Ops:   []FileOp{{Op: "remove", Path: rel}},
		Apply: "reload",
	})
	return err
}

// IsUpstreamInUse reports whether err is the refusal to delete a managed
// upstream that is still referenced. It is the code of
// managed.ErrUpstreamInUse; the API answers those with 409 Conflict.
func IsUpstreamInUse(err error) bool {
	return cosyErrorCode(err) == upstreamInUseCode
}

// upstreamInUseCode is the code of managed.ErrUpstreamInUse. cosy errors carry
// no identity after a wrap, so the code is the stable part to match.
const upstreamInUseCode int32 = 40903

// cosyErrorCode returns the code of a cosy error, or 0 for anything else.
func cosyErrorCode(err error) int32 {
	var cosyErr *cosy.Error
	if errors.As(err, &cosyErr) && cosyErr != nil {
		return cosyErr.Code
	}
	return 0
}

// PreviewUpstream validates an upstream and returns the configuration it would
// be saved as. It never touches the network.
func PreviewUpstream(u *managed.Upstream) (content string, fileName string, err error) {
	content, err = managed.Prepare(u)
	if err != nil {
		return "", "", err
	}
	return content, managed.FileName(u.Name), nil
}

// SetServerState switches one server of an upstream block on or off by adding
// or removing its `down` parameter. Only that token is rewritten, so comments
// and formatting of a hand-written file stay as they were; the file is then
// written back through the agent's file transaction, which tests and reloads
// nginx and rolls back on failure.
func SetServerState(ctx context.Context, node *model.Node, req serverstate.Request) (*serverstate.Group, error) {
	req.Upstream = strings.TrimSpace(req.Upstream)
	req.Address = strings.TrimSpace(req.Address)
	req.ConfigPath = strings.TrimSpace(req.ConfigPath)
	if req.Upstream == "" || req.Address == "" || req.ConfigPath == "" {
		return nil, serverstate.ErrInvalidServerToggle
	}

	cfg, err := ReadAgentConfig(ctx, node)
	if err != nil {
		return nil, err
	}
	rel, err := cfg.relativePath(req.ConfigPath)
	if err != nil {
		return nil, err
	}
	file, ok := cfg.File(rel)
	if !ok {
		return nil, cosy.WrapErrorWithParams(serverstate.ErrUpstreamNotInConfig, req.Upstream, req.ConfigPath)
	}
	if !hasBlock(file.Content, req.Upstream) {
		return nil, cosy.WrapErrorWithParams(serverstate.ErrUpstreamNotInConfig, req.Upstream, file.Path)
	}

	updated, matched, changed := serverstate.SetDown(file.Content, req.Upstream, req.Address, !req.Enabled)
	if matched == 0 {
		return nil, cosy.WrapErrorWithParams(serverstate.ErrServerNotFound, req.Address, req.Upstream)
	}
	if changed {
		if err := applyFileWrite(ctx, node, file.RelPath, updated, file.SHA256, "reload"); err != nil {
			return nil, err
		}
	}
	return groupFromContent(updated, req.Upstream, file.Path, cfg.sourceOf(file))
}

// ConvertUpstream moves an upstream block out of a site into a managed group.
// The new group file and the site without the block are written in one
// transaction, so nginx tests and reloads once and both files are restored on
// failure.
func ConvertUpstream(ctx context.Context, node *model.Node, req convert.Request) (*managed.Detail, error) {
	siteName := strings.TrimSpace(req.Site)
	name := strings.TrimSpace(req.Upstream)
	if siteName == "" || name == "" {
		return nil, convert.ErrInvalidRequest
	}
	if err := managed.ValidateName(name); err != nil {
		return nil, err
	}
	if err := managed.CheckUserName(name); err != nil {
		return nil, err
	}
	if siteName == "." || siteName == ".." ||
		strings.ContainsAny(siteName, `/\`) || !filepath.IsLocal(siteName) {
		return nil, cosy.WrapErrorWithParams(convert.ErrInvalidSiteName, siteName)
	}

	cfg, err := ReadAgentConfig(ctx, node)
	if err != nil {
		return nil, err
	}
	siteRel := agentSitesDir + "/" + siteName
	siteFile, ok := cfg.File(siteRel)
	if !ok {
		return nil, cosy.WrapErrorWithParams(convert.ErrSiteNotFound, siteName)
	}
	rel := agentConfDDir + "/" + managed.FileName(name)
	if _, ok := cfg.File(rel); ok {
		return nil, cosy.WrapErrorWithParams(convert.ErrGroupExists, name)
	}

	block, err := convertBlock(siteFile.Content, name, siteFile.Path)
	if err != nil {
		return nil, err
	}
	// The block being converted is defined in the site itself, so the site is
	// not an "elsewhere" definition.
	if other := cfg.definedElsewhere(name, siteRel); other != "" {
		return nil, cosy.WrapErrorWithParams(managed.ErrUpstreamNameConflict, other)
	}
	u, err := upstreamFromBlock(name, block)
	if err != nil {
		return nil, err
	}
	applyConvertZone(u, req)
	managedContent, err := managed.Prepare(u)
	if err != nil {
		return nil, err
	}
	siteContent := convert.RemoveBlock(siteFile.Content, block.Start, block.End)

	_, err = ClientFor(node).ApplyFiles(ctx, ApplyRequest{
		Ops: []FileOp{
			{Op: "write", Path: rel, Content: managedContent, IfMatch: "absent"},
			{Op: "write", Path: siteRel, Content: siteContent, IfMatch: siteFile.SHA256},
		},
		Apply: "reload",
	})
	if err != nil {
		return nil, err
	}

	file := &AgentFile{
		Path:    joinAgentPath(cfg.ConfDir, rel),
		RelPath: rel,
		Name:    managed.FileName(name),
		Content: managedContent,
		SHA256:  contentDigest(managedContent),
	}
	parsed, err := managed.Parse(name, managedContent)
	if err != nil {
		return nil, err
	}
	return cfg.managedDetail(name, file, parsed), nil
}

// convertBlock returns the only upstream block called name in content.
func convertBlock(content, name, filePath string) (serverstate.Block, error) {
	var found []serverstate.Block
	for _, block := range serverstate.ParseBlocks(content) {
		if block.Name == name && block.End > 0 {
			found = append(found, block)
		}
	}
	switch len(found) {
	case 0:
		return serverstate.Block{}, cosy.WrapErrorWithParams(serverstate.ErrUpstreamNotInConfig, name, filePath)
	case 1:
	default:
		return serverstate.Block{}, cosy.WrapErrorWithParams(convert.ErrUpstreamDefinedTwice, name, filePath)
	}

	block := found[0]
	if block.Parent != "" && block.Parent != nginx.Http {
		return serverstate.Block{}, cosy.WrapErrorWithParams(convert.ErrUnsupportedContext, name, block.Parent)
	}
	if len(block.NestedBlocks) > 0 {
		return serverstate.Block{}, cosy.WrapErrorWithParams(convert.ErrNestedBlock, name, block.NestedBlocks[0])
	}
	return block, nil
}

// upstreamFromBlock maps a site upstream block onto the managed model,
// mirroring what convert.Convert builds on the node: directives without a form
// field are kept verbatim and the block's comments are carried over.
func upstreamFromBlock(name string, block serverstate.Block) (*managed.Upstream, error) {
	directives := make([]managed.Directive, 0, len(block.Directives))
	for _, directive := range block.Directives {
		args := make([]string, 0, len(directive.Args))
		for i, value := range directive.Args {
			raw := directive.RawArgs[i]
			if strings.ContainsAny(raw, "\r\n") {
				return nil, cosy.WrapErrorWithParams(convert.ErrMultilineValue, directive.Name, name)
			}
			// A quoted value that needs no quotes is the same value to nginx;
			// keep the raw form only when the quotes or escapes matter.
			if plainValue(value) {
				args = append(args, value)
			} else {
				args = append(args, raw)
			}
		}
		directives = append(directives, managed.Directive{Name: directive.Name, Params: strings.Join(args, " ")})
	}

	u := managed.FromDirectives(name, directives)
	if len(block.Comments) > 0 {
		lines := make([]string, 0, len(block.Comments)+1)
		if u.ExtraDirectives != "" {
			lines = append(lines, u.ExtraDirectives)
		}
		for _, comment := range block.Comments {
			if strings.ContainsAny(comment, "{}") {
				return nil, cosy.WrapErrorWithParams(convert.ErrCommentWithBraces, name)
			}
			lines = append(lines, strings.TrimSpace(comment))
		}
		u.ExtraDirectives = strings.Join(lines, "\n")
	}
	return u, nil
}

// plainValue reports whether value can be written without quotes or escapes.
func plainValue(value string) bool {
	return value != "" && !strings.ContainsAny(value, " \t\r\n;{}#\"'\\")
}

// applyConvertZone gives a block without a zone directive the shared memory
// zone new groups get, unless the request turned it off. A block with a zone
// directive of its own keeps it either way.
func applyConvertZone(u *managed.Upstream, req convert.Request) {
	if u.Zone || managed.HasZoneDirective(u.ExtraDirectives) {
		return
	}
	if req.Zone != nil && !*req.Zone {
		return
	}
	u.Zone = true
	// managed.Prepare fills in the default size when this is empty.
	u.ZoneSize = strings.TrimSpace(req.ZoneSize)
}

// applyFileWrite writes one file through the agent's file transaction.
func applyFileWrite(ctx context.Context, node *model.Node, relPath, content, ifMatch, apply string) error {
	_, err := ClientFor(node).ApplyFiles(ctx, ApplyRequest{
		Ops:   []FileOp{{Op: "write", Path: relPath, Content: content, IfMatch: ifMatch}},
		Apply: apply,
	})
	return err
}

// groupFromContent re-parses the upstream block called name and returns its
// state after an edit.
func groupFromContent(content, name, filePath string, source serverstate.Source) (*serverstate.Group, error) {
	for _, block := range serverstate.ParseBlocks(content) {
		if block.Name != name {
			continue
		}
		return &serverstate.Group{
			Name:       name,
			ConfigPath: filePath,
			Source:     source,
			Servers:    serversFromBlock(block),
			Zone:       zoneParams(block),
		}, nil
	}
	return nil, cosy.WrapErrorWithParams(serverstate.ErrUpstreamNotInConfig, name, filePath)
}

// hasBlock reports whether content defines an upstream block called name.
func hasBlock(content, name string) bool {
	for _, block := range serverstate.ParseBlocks(content) {
		if block.Name == name {
			return true
		}
	}
	return false
}

// serversFromBlock maps the server lines of a parsed block onto the state the
// upstream API reports.
func serversFromBlock(block serverstate.Block) []serverstate.Server {
	servers := make([]serverstate.Server, 0, len(block.Servers))
	for _, line := range block.Servers {
		servers = append(servers, serverstate.Server{
			Address: line.Address,
			Socket:  upstream.SocketAddress(serverLine(line.Address, line.Params)),
			Down:    line.Down(),
			Backup:  line.Backup(),
			Weight:  line.Weight(),
			Params:  line.OtherParams(),
		})
	}
	return servers
}

// zoneParams returns the parameters of the first zone directive of block, as
// written.
func zoneParams(block serverstate.Block) string {
	for _, directive := range block.Directives {
		if directive.Name == "zone" {
			return strings.Join(directive.RawArgs, " ")
		}
	}
	return ""
}

// managedServersWithSockets resolves the availability key of every managed
// server: the same parsing the config scanner registers targets with, so the
// upstream list looks health up by the right key.
func managedServersWithSockets(servers []managed.Server) []managed.Server {
	out := make([]managed.Server, len(servers))
	copy(out, servers)
	for i := range out {
		server := &out[i]
		server.Socket = upstream.SocketAddress(serverLine(server.Address, strings.Fields(server.Params)))
	}
	return out
}

// serverLine joins an upstream server address and its parameters the way the
// line appears in the file, which is what upstream.SocketAddress parses.
func serverLine(address string, params []string) string {
	return strings.TrimSpace(strings.Join(append([]string{address}, params...), " "))
}

// relativePath maps an absolute path reported by the agent back to a path
// relative to its conf dir. A path outside the conf dir is refused with 403,
// mirroring the agent's own path guard.
func (c *AgentConfig) relativePath(absPath string) (string, error) {
	clean := path.Clean(absPath)
	if !path.IsAbs(clean) {
		return "", &Error{
			Status:  http.StatusForbidden,
			Message: fmt.Sprintf("path %s is not an absolute path under the agent's nginx configuration directory", absPath),
		}
	}
	rel, err := filepath.Rel(c.ConfDir, clean)
	if err != nil || rel == "." || rel == ".." ||
		strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", &Error{
			Status:  http.StatusForbidden,
			Message: fmt.Sprintf("path %s is not under the agent's nginx configuration directory", absPath),
		}
	}
	return filepath.ToSlash(rel), nil
}

// joinAgentPath joins a path relative to the agent's conf dir onto it. Agent
// paths always use slashes, whatever the controller runs on.
func joinAgentPath(confDir, rel string) string {
	return path.Join(confDir, rel)
}

// contentDigest is the SHA-256 files/apply compares if_match against.
func contentDigest(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}
