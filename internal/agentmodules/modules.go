// Package agentmodules installs and drives optional collector modules on a
// runtime agent. The agent executes the module; this package signs the manifest
// with the paired node credential and keeps the artifact on the controller.
package agentmodules

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/0xJacky/Nginx-UI/internal/agentclient"
	"github.com/0xJacky/Nginx-UI/internal/collectorapi"
	"github.com/0xJacky/Nginx-UI/internal/nodeauth"
	"github.com/0xJacky/Nginx-UI/model"
)

// ModuleVersion is bumped whenever the collector artifact contract changes.
const ModuleVersion = "1.1.0"

const TerminalModuleVersion = "1.0.0"

type moduleSpec struct {
	Features     []string
	Pages        []string
	Settings     []agentapi.ModuleSetting
	Dependencies []string
	Provides     []string
	Capabilities []string
	Permissions  []string
	Routes       []agentapi.ModuleRoute
	LegacyRoutes []agentapi.ModuleLegacyRoute
	Menu         []agentapi.ModuleMenu
	Runtime      string
	Workers      int
	Name         string
	Version      string
	APIVersion   string
	Entry        string
	Artifact     string
}

var collectorSpec = moduleSpec{
	Runtime: "worker", Name: collectorapi.ModuleName, Version: ModuleVersion, APIVersion: collectorapi.APIVersion,
	Entry: collectorapi.Entry, Artifact: "nginx-performance-collector", Provides: []string{"metrics"},
}

var logSpec = moduleSpec{
	Runtime: "worker", Name: "log-display", Version: "1.0.1", APIVersion: "action.v1",
	Entry: "log", Artifact: "nginx-log-module", Provides: []string{"logs"},
}

var logIndexSpec = moduleSpec{
	Runtime: "worker", Workers: 1, Name: "log-index", Version: "1.0.0", APIVersion: "action.v1",
	Entry: "log-index", Artifact: "nginx-log-index-module", Provides: []string{"log-index"},
}

var acmeSpec = moduleSpec{
	Runtime: "worker", Name: "acme-node", Version: "1.0.1", APIVersion: "action.v1",
	Entry: "acme", Artifact: "nginx-acme-module", Provides: []string{"acme"},
}

var filesSpec = moduleSpec{
	Runtime: "worker",
	Name:    "files", Version: "1.1.0", APIVersion: "action.v1",
	Entry: "files", Artifact: "nginx-files-module",
	Provides: []string{"files"},
}

var selfcheckSpec = moduleSpec{
	Runtime: "worker", Name: "selfcheck-node", Version: "1.0.1", APIVersion: "action.v1",
	Entry: "selfcheck", Artifact: "nginx-selfcheck-module", Provides: []string{"selfcheck"},
	Features: []string{"selfcheck"}, Pages: []string{"/system/self_check"},
}

var rebootSpec = moduleSpec{
	Name: "nginx-reboot", Version: "1.0.0", APIVersion: "action.v1",
	Entry: "reboot", Artifact: "nginx-reboot-module",
}

var dnsSpec = moduleSpec{
	Runtime: "worker", Name: "dns-node", Version: "1.1.0", APIVersion: "action.v1",
	Entry: "dns", Artifact: "nginx-dns-module", Provides: []string{"dns"},
	Settings: []agentapi.ModuleSetting{
		{Key: "resolver", Title: "DNS resolver", Type: "string",
			Description: "Address of the resolver used for checks, for example 1.1.1.1:53. Empty uses the system resolver."},
	},
}

var metricsHistorySpec = moduleSpec{
	Runtime: "worker", Name: "metrics-history", Version: "1.0.0", APIVersion: "action.v1",
	Entry: "metrics-history", Artifact: "nginx-metrics-history-module", Permissions: []string{"action"},
	Provides: []string{"metrics-history"},
}

var backupNodeSpec = moduleSpec{
	Runtime: "worker", Name: "backup-node", Version: "1.0.0", APIVersion: "action.v1",
	Entry: "backup-node", Artifact: "nginx-backup-node-module",
	Permissions: []string{"action"},
}

var agentUpgradeSpec = moduleSpec{
	Runtime: "worker", Name: "agent-upgrade", Version: "1.0.0", APIVersion: "action.v1",
	Entry: "agent-upgrade", Artifact: "nginx-agent-upgrade-module",
	Permissions: []string{"action"},
}

var geoliteSpec = moduleSpec{
	Runtime: "worker", Name: "geolite", Version: "1.0.0", APIVersion: "action.v1",
	Entry: "geolite", Artifact: "nginx-geolite-module", Provides: []string{"geoip"},
	Permissions: []string{"action", "http", "websocket"},
}

var logrotateSpec = moduleSpec{
	Runtime: "worker", Name: "logrotate", Version: "1.0.0", APIVersion: "action.v1",
	Entry: "logrotate", Artifact: "nginx-logrotate-module", Permissions: []string{"action"},
}

var terminalSpec = moduleSpec{
	Name: "terminal-node", Version: TerminalModuleVersion, APIVersion: "duplex.v1",
	Entry: "terminal", Artifact: "nginx-terminal-module", Provides: []string{"terminal"},
	Features: []string{"terminal"}, Pages: []string{"/terminal"},
}

// ArtifactPath returns the controller-side artifact for one agent platform.
func ArtifactPath(goos, goarch string) (string, error) {
	return artifactPath(goos, goarch, collectorSpec.Artifact)
}

func artifactPath(goos, goarch, file string) (string, error) {
	root := os.Getenv("NGINX_UI_MODULES_DIR")
	if root == "" {
		root = "/etc/nginx-ui/modules"
	}
	path := filepath.Join(root, goos+"-"+goarch, file)
	if _, err := os.Stat(path); err != nil {
		return "", fmt.Errorf("collector artifact for %s/%s is unavailable: %w", goos, goarch, err)
	}
	return path, nil
}

// BuildManifest reads the artifact and returns its signed manifest bytes.
func BuildManifest(node *model.Node, client *agentclient.Client, ctx context.Context) ([]byte, []byte, []byte, error) {
	return buildManifest(node, client, ctx, collectorSpec)
}

func buildManifest(node *model.Node, client *agentclient.Client, ctx context.Context, spec moduleSpec) ([]byte, []byte, []byte, error) {
	info, err := client.Info(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	if !slices.Contains(info.Capabilities, agentapi.CapabilityModules) {
		return nil, nil, nil, errors.New("agent does not advertise a module host; upgrade the agent")
	}
	goos, goarch := info.GOOS, info.GOARCH
	if goos == "" {
		goos = runtime.GOOS
	}
	if goarch == "" {
		goarch = runtime.GOARCH
	}
	path, err := artifactPath(goos, goarch, spec.Artifact)
	if err != nil {
		return nil, nil, nil, err
	}
	artifact, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, nil, err
	}
	sum := sha256.Sum256(artifact)
	manifest := agentapi.ModuleManifest{
		Name:         spec.Name,
		Version:      spec.Version,
		APIVersion:   spec.APIVersion,
		GOOS:         goos,
		GOARCH:       goarch,
		Entry:        spec.Entry,
		Runtime:      spec.Runtime,
		Workers:      spec.Workers,
		Features:     spec.Features,
		Pages:        spec.Pages,
		Settings:     spec.Settings,
		Dependencies: spec.Dependencies,
		Provides:     spec.Provides,
		Capabilities: spec.Capabilities,
		Permissions:  spec.Permissions,
		Routes:       spec.Routes,
		LegacyRoutes: spec.LegacyRoutes,
		Menu:         spec.Menu,
		SHA256:       hex.EncodeToString(sum[:]),
	}
	raw, err := json.Marshal(manifest)
	if err != nil {
		return nil, nil, nil, err
	}
	signature, err := signManifest(ctx, node, raw)
	if err != nil {
		return nil, nil, nil, err
	}
	return raw, signature, artifact, nil
}

// Ensure installs the current collector module when needed and returns its
// state.
func Ensure(ctx context.Context, node *model.Node, client *agentclient.Client) (*agentapi.ModuleState, error) {
	return ensureSpec(ctx, node, client, collectorSpec)
}

// EnsureByName installs the named bundled module.
func EnsureByName(ctx context.Context, node *model.Node, client *agentclient.Client, name string) (*agentapi.ModuleState, error) {
	spec, ok := specByName(name)
	if !ok {
		return nil, fmt.Errorf("unknown module %q", name)
	}
	return ensureSpec(ctx, node, client, spec)
}

// EnsureApply installs the files module, which also owns transactional writes.
func EnsureApply(ctx context.Context, node *model.Node, client *agentclient.Client) (*agentapi.ModuleState, error) {
	return ensureSpec(ctx, node, client, filesSpec)
}

// RunApplyAction executes one transactional apply through the files module.
func RunApplyAction(ctx context.Context, client *agentclient.Client, request agentapi.ApplyRequest) (json.RawMessage, error) {
	return client.RunModuleAction(ctx, agentapi.ModuleActionRequest{Module: "files", Action: "apply", Params: map[string]any{"ops": request.Ops, "nginx": request.Nginx}})
}

// EnsureFiles installs the runtime file access module.
func EnsureFiles(ctx context.Context, node *model.Node, client *agentclient.Client) (*agentapi.ModuleState, error) {
	return ensureSpec(ctx, node, client, filesSpec)
}

// RunFilesAction executes a file read/stat/list action.
func RunFilesAction(ctx context.Context, client *agentclient.Client, action string, params map[string]any) (json.RawMessage, error) {
	return client.RunModuleAction(ctx, agentapi.ModuleActionRequest{Module: "files", Action: action, Params: params})
}

func specByName(name string) (moduleSpec, bool) {
	for index := range specs() {
		if specs()[index].Name == name {
			return specs()[index], true
		}
	}
	return moduleSpec{}, false
}

func ensureSpec(ctx context.Context, node *model.Node, client *agentclient.Client, spec moduleSpec) (*agentapi.ModuleState, error) {
	for _, dependency := range spec.Dependencies {
		dependencySpec, ok := specByName(dependency)
		if !ok {
			return nil, fmt.Errorf("module %q depends on unknown module %q", spec.Name, dependency)
		}
		if _, err := ensureSpec(ctx, node, client, dependencySpec); err != nil {
			return nil, fmt.Errorf("module %q depends on %q: %w", spec.Name, dependency, err)
		}
	}
	info, err := client.Info(ctx)
	if err != nil {
		return nil, err
	}
	if !slices.Contains(info.Capabilities, agentapi.CapabilityModules) {
		return nil, errors.New("agent does not advertise a module host; upgrade the agent")
	}
	status, statusErr := client.ModuleStatusNamed(ctx, spec.Name)
	if statusErr == nil && status.Name == spec.Name && status.Enabled && status.Active {
		desired := agentapi.ModuleManifest{
			APIVersion: spec.APIVersion, Runtime: spec.Runtime,
			Routes: spec.Routes, LegacyRoutes: spec.LegacyRoutes, Menu: spec.Menu,
			Settings: spec.Settings, Permissions: spec.Permissions,
			Features: spec.Features, Dependencies: spec.Dependencies,
		}
		if path, pathErr := artifactPath(info.GOOS, info.GOARCH, spec.Artifact); pathErr == nil {
			if artifact, readErr := os.ReadFile(path); readErr == nil {
				sum := sha256.Sum256(artifact)
				if status.SHA256 == hex.EncodeToString(sum[:]) && status.Version == spec.Version &&
					agentapi.SameContract(*status, desired) {
					return status, nil
				}
			}
		}
	}
	manifest, signature, artifact, err := buildManifest(node, client, ctx, spec)
	if err != nil {
		return nil, err
	}
	return client.InstallModule(ctx, manifest, signature, artifact)
}

// Disable removes the collector module from the agent.
func Disable(ctx context.Context, client *agentclient.Client) (*agentapi.ModuleState, error) {
	return client.DisableModule(ctx, collectorapi.ModuleName)
}

// Collect runs the active module and returns its raw JSON snapshot.
func Collect(ctx context.Context, client *agentclient.Client) (*collectorapi.Snapshot, error) {
	return CollectTargets(ctx, client, nil)
}

// CollectTargets runs the module with proxy targets to probe from the node.
func CollectTargets(ctx context.Context, client *agentclient.Client, targets []collectorapi.Target) (*collectorapi.Snapshot, error) {
	wireTargets := make([]agentapi.Target, 0, len(targets))
	for _, target := range targets {
		wireTargets = append(wireTargets, agentapi.Target{
			Key: target.Key, Host: target.Host, Port: target.Port, Scheme: target.Scheme,
		})
	}
	response, err := client.CollectModule(ctx, agentapi.ModuleCollectRequest{Name: collectorapi.ModuleName, Targets: wireTargets})
	if err != nil {
		return nil, err
	}
	var snapshot collectorapi.Snapshot
	if err := json.Unmarshal(response.Data, &snapshot); err != nil {
		return nil, fmt.Errorf("decode collector snapshot: %w", err)
	}
	if snapshot.CollectedAt.IsZero() {
		snapshot.CollectedAt = response.CollectedAt
	}
	return &snapshot, nil
}

func signManifest(ctx context.Context, node *model.Node, raw []byte) ([]byte, error) {
	db := model.UseDB()
	if db == nil {
		return nil, errors.New("database is unavailable")
	}
	var credential model.NodeCredential
	if err := db.Where(
		"node_id = ? AND revoked_at IS NULL AND status IN ?",
		node.ID,
		[]string{model.NodeCredentialStatusActive, model.NodeCredentialStatusRotating},
	).First(&credential).Error; err != nil {
		return nil, fmt.Errorf("load node credential: %w", err)
	}
	privateKey, err := nodeauth.DecryptPrivateCredential(
		nodeauth.SigningCredentialPurpose(credential.CredentialID),
		credential.EncryptedPrivateKey,
	)
	if err != nil {
		return nil, err
	}
	if len(privateKey) != ed25519.PrivateKeySize {
		return nil, errors.New("node private key has invalid length")
	}
	return ed25519.Sign(ed25519.PrivateKey(privateKey), raw), nil
}
