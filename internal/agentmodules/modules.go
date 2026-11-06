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
	"github.com/0xJacky/Nginx-UI/internal/moduleaudit"
	"github.com/0xJacky/Nginx-UI/internal/nodeauth"
	"github.com/0xJacky/Nginx-UI/model"
)

// ModuleVersion is bumped whenever the collector artifact contract changes.
const ModuleVersion = "1.0.0"

const TerminalModuleVersion = "1.0.0"

type moduleSpec struct {
	Features     []string
	Dependencies []string
	Runtime      string
	Name         string
	Version      string
	APIVersion   string
	Entry        string
	Artifact     string
}

var collectorSpec = moduleSpec{
	Features: []string{"dashboard"}, Name: collectorapi.ModuleName, Version: ModuleVersion, APIVersion: collectorapi.APIVersion,
	Entry: collectorapi.Entry, Artifact: "nginx-performance-collector",
}

var logSpec = moduleSpec{
	Features: []string{"nginx_log"}, Runtime: "worker", Name: "nginx-log", Version: "1.0.1", APIVersion: "action.v1",
	Entry: "log", Artifact: "nginx-log-module",
}

var acmeSpec = moduleSpec{
	Features: []string{"certificates"}, Runtime: "worker", Name: "nginx-acme", Version: "1.0.1", APIVersion: "action.v1",
	Entry: "acme", Artifact: "nginx-acme-module",
}

var applySpec = moduleSpec{
	Runtime: "worker", Name: "nginx-apply", Version: "1.0.1", APIVersion: "action.v1",
	Entry: "apply", Artifact: "nginx-apply-module",
}

var filesSpec = moduleSpec{
	Runtime: "worker",
	Name:    "nginx-files", Version: "1.0.1", APIVersion: "action.v1",
	Entry: "files", Artifact: "nginx-files-module",
}

var controlSpec = moduleSpec{
	Features: []string{"nginx_control"}, Runtime: "worker", Name: "nginx-control", Version: "1.0.1", APIVersion: "action.v1",
	Entry: "control", Artifact: "nginx-control-module",
}

var selfcheckSpec = moduleSpec{
	Features: []string{"selfcheck"}, Runtime: "worker", Name: "nginx-selfcheck", Version: "1.0.1", APIVersion: "action.v1",
	Entry: "selfcheck", Artifact: "nginx-selfcheck-module",
}

var rebootSpec = moduleSpec{
	Name: "nginx-reboot", Version: "1.0.0", APIVersion: "action.v1",
	Entry: "reboot", Artifact: "nginx-reboot-module",
}

var dnsSpec = moduleSpec{
	Features: []string{"dns"}, Runtime: "worker", Name: "nginx-dns", Version: "1.0.1", APIVersion: "action.v1",
	Entry: "dns", Artifact: "nginx-dns-module",
}

var terminalSpec = moduleSpec{
	Features: []string{"terminal"}, Name: "nginx-terminal", Version: TerminalModuleVersion, APIVersion: "duplex.v1",
	Entry: "terminal", Artifact: "nginx-terminal-module",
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
		return nil, nil, nil, errors.New("agent module host is disabled; set agent.modules=true")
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
		Features:     spec.Features,
		Dependencies: spec.Dependencies,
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
	for index := range specs() {
		if specs()[index].Name == name {
			return ensureSpec(ctx, node, client, specs()[index])
		}
	}
	return nil, fmt.Errorf("unknown module %q", name)
}

// EnsureLog installs the raw log collection module.
func EnsureLog(ctx context.Context, node *model.Node, client *agentclient.Client) (*agentapi.ModuleState, error) {
	return ensureSpec(ctx, node, client, logSpec)
}

// RunLogAction executes a raw log list/read action on the node.
func RunLogAction(ctx context.Context, client *agentclient.Client, action string, params map[string]any) (json.RawMessage, error) {
	return client.RunModuleAction(ctx, agentapi.ModuleActionRequest{
		Module: "nginx-log", Action: action, Params: params,
	})
}

// EnsureApply installs the transactional apply module.
func EnsureApply(ctx context.Context, node *model.Node, client *agentclient.Client) (*agentapi.ModuleState, error) {
	return ensureSpec(ctx, node, client, applySpec)
}

// RunApplyAction executes one transactional apply through the module.
func RunApplyAction(ctx context.Context, client *agentclient.Client, request agentapi.ApplyRequest) (json.RawMessage, error) {
	return client.RunModuleAction(ctx, agentapi.ModuleActionRequest{Module: "nginx-apply", Action: "apply", Params: map[string]any{"ops": request.Ops, "nginx": request.Nginx}})
}

// EnsureFiles installs the runtime file access module.
func EnsureFiles(ctx context.Context, node *model.Node, client *agentclient.Client) (*agentapi.ModuleState, error) {
	return ensureSpec(ctx, node, client, filesSpec)
}

// RunFilesAction executes a file read/stat/list action.
func RunFilesAction(ctx context.Context, client *agentclient.Client, action string, params map[string]any) (json.RawMessage, error) {
	return client.RunModuleAction(ctx, agentapi.ModuleActionRequest{Module: "nginx-files", Action: action, Params: params})
}

// EnsureControl installs the Nginx control module.
func EnsureControl(ctx context.Context, node *model.Node, client *agentclient.Client) (*agentapi.ModuleState, error) {
	return ensureSpec(ctx, node, client, controlSpec)
}

// RunControlAction executes test or reload on the node.
func RunControlAction(ctx context.Context, client *agentclient.Client, action string) (json.RawMessage, error) {
	return client.RunModuleAction(ctx, agentapi.ModuleActionRequest{Module: "nginx-control", Action: action})
}

// EnsureSelfCheck installs the node self-check module.
func EnsureSelfCheck(ctx context.Context, node *model.Node, client *agentclient.Client) (*agentapi.ModuleState, error) {
	return ensureSpec(ctx, node, client, selfcheckSpec)
}

// RunSelfCheckAction executes the node self-check module.
func RunSelfCheckAction(ctx context.Context, client *agentclient.Client) (json.RawMessage, error) {
	return client.RunModuleAction(ctx, agentapi.ModuleActionRequest{Module: "nginx-selfcheck", Action: "self_check.run"})
}

// EnsureReboot installs the host reboot module.
func EnsureReboot(ctx context.Context, node *model.Node, client *agentclient.Client) (*agentapi.ModuleState, error) {
	return ensureSpec(ctx, node, client, rebootSpec)
}

// RunRebootAction asks the node module to reboot the host.
func RunRebootAction(ctx context.Context, client *agentclient.Client) (json.RawMessage, error) {
	return client.RunModuleAction(ctx, agentapi.ModuleActionRequest{Module: "nginx-reboot", Action: "reboot"})
}

// EnsureACME installs the ACME issuance module.
func EnsureACME(ctx context.Context, node *model.Node, client *agentclient.Client) (*agentapi.ModuleState, error) {
	return ensureSpec(ctx, node, client, acmeSpec)
}

// RunACMEAction executes one ACME action on the node.
func RunACMEAction(ctx context.Context, client *agentclient.Client, action string, params map[string]any) (json.RawMessage, error) {
	moduleaudit.Record("nginx-acme", action)
	return client.RunModuleAction(ctx, agentapi.ModuleActionRequest{Module: "nginx-acme", Action: action, Params: params, Sensitive: true})
}

// EnsureDNS installs the DNS diagnostics module.
func EnsureDNS(ctx context.Context, node *model.Node, client *agentclient.Client) (*agentapi.ModuleState, error) {
	return ensureSpec(ctx, node, client, dnsSpec)
}

// RunDNSAction executes a DNS diagnostics action on the node.
func RunDNSAction(ctx context.Context, client *agentclient.Client, action string, params map[string]any) (json.RawMessage, error) {
	moduleaudit.Record("nginx-dns", action)
	return client.RunModuleAction(ctx, agentapi.ModuleActionRequest{Module: "nginx-dns", Action: action, Params: params, Sensitive: true})
}

// EnsureTerminal installs the PTY duplex module used by the terminal gateway.
func EnsureTerminal(ctx context.Context, node *model.Node, client *agentclient.Client) (*agentapi.ModuleState, error) {
	return ensureSpec(ctx, node, client, terminalSpec)
}

func ensureSpec(ctx context.Context, node *model.Node, client *agentclient.Client, spec moduleSpec) (*agentapi.ModuleState, error) {
	info, err := client.Info(ctx)
	if err != nil {
		return nil, err
	}
	if !slices.Contains(info.Capabilities, agentapi.CapabilityModules) {
		return nil, errors.New("agent module host is disabled; set agent.modules=true")
	}
	status, statusErr := client.ModuleStatusNamed(ctx, spec.Name)
	if statusErr == nil && status.Name == spec.Name && status.Enabled && status.Active {
		if path, pathErr := artifactPath(info.GOOS, info.GOARCH, spec.Artifact); pathErr == nil {
			if artifact, readErr := os.ReadFile(path); readErr == nil {
				sum := sha256.Sum256(artifact)
				if status.SHA256 == hex.EncodeToString(sum[:]) && status.Version == spec.Version {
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
