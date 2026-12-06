package agentupgrade

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/agentproto"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/settings"
	"github.com/google/uuid"
)

// Messages the browser depends on. "Performing core upgrade" must be sent
// exactly like this after the agent accepted the binary and before it
// restarts: the upgrade page only starts verifying the version after it sees
// this frame (app/src/lib/upgrade.ts). "Upgrade completed" closes the flow.
const (
	messageInitializing   = "Initialing core upgrader"
	messageUploading      = "Uploading agent binary"
	messagePerforming     = "Performing core upgrade"
	messageCompleted      = "Upgrade completed"
	messageDryRunComplete = "Dry run completed"
	// messageConfirmedPrevious is sent when the controller confirms an
	// upgrade the browser never confirmed, before starting the requested one.
	messageConfirmedPrevious = "Confirmed the previous unfinished upgrade to %s"
)

// Phase values the agent stores in its upgrade state (design §4.5.3).
const (
	phaseStaged     = "staged"
	phaseReplaced   = "replaced"
	phaseBootOK     = "boot_ok"
	phaseRolledBack = "rolled_back"
)

// stagingHeadroom is the free space the agent needs beyond the binary itself.
// The agent enforces the same margin (size + 8 MiB) on its own disk.
const stagingHeadroom int64 = 8 << 20

// Health polling defaults. They are variables so tests can poll a fake agent
// without waiting for three minutes.
var (
	// HealthCheckInterval is the pause between two /healthz polls.
	HealthCheckInterval = time.Second
	// HealthCheckTimeout bounds the wait for the new process to answer with
	// the target version (design §4.4.7).
	HealthCheckTimeout = 180 * time.Second
)

// errHealthTimeout reports that the node never answered /healthz with the
// target version before the deadline.
var errHealthTimeout = errors.New("the node did not report the target version in time")

// nodeGate allows one upgrade per node at a time. A second caller is told an
// upgrade is already running instead of being queued behind the first, so a
// doubled click cannot start a second upload.
var nodeGate = struct {
	sync.Mutex
	busy map[uint64]bool
}{busy: make(map[uint64]bool)}

func acquireNode(nodeID uint64) bool {
	nodeGate.Lock()
	defer nodeGate.Unlock()
	if nodeGate.busy[nodeID] {
		return false
	}
	nodeGate.busy[nodeID] = true
	return true
}

func releaseNode(nodeID uint64) {
	nodeGate.Lock()
	defer nodeGate.Unlock()
	delete(nodeGate.busy, nodeID)
}

// Options controls one upgrade run. The callbacks are optional and are called
// in the order the browser must see the messages.
type Options struct {
	// Channel is the release channel selected on the upgrade page. The empty
	// value means stable.
	Channel string
	// Target is an optional exact version to push instead of the newest entry
	// of the channel.
	Target string
	// DryRun stops after the preflight, the manifest selection and the local
	// digest check: nothing is uploaded and nothing restarts.
	DryRun bool

	OnInfo     func(message string)
	OnProgress func(percent float64)
	OnWarning  func(message string)
}

// Result describes a successful (or dry-run) upgrade.
type Result struct {
	FromVersion string
	ToVersion   string
	UpgradeID   string
	SHA256      string
	DryRun      bool

	NginxPIDBefore int
	NginxPIDAfter  int
	// NginxRestarted is true when the nginx master pid changed during the
	// upgrade or nginx stopped running: something outside this feature
	// touched nginx. It never fails the upgrade.
	NginxRestarted bool
	Warnings       []string
}

// Perform runs the controller side of the upgrade:
// preflight → manifest selection → local digest check → upload → health check →
// protocol/capability check → confirm → nginx pid comparison.
//
// The function is pure orchestration: it never touches gin, so the WebSocket
// handler can stream its callbacks while the tests drive a fake agent.
func Perform(ctx context.Context, node *model.Node, catalog *Catalog, options Options) (*Result, error) {
	if node == nil || node.ID == 0 {
		return nil, errors.New("the agent node is not available")
	}
	if !UpgradeAllowed(node) {
		return nil, e.NewWithParams(codeNodeNotPaired,
			"node {0} must be paired with this controller before it can be upgraded", nodeLabel(node))
	}
	if !acquireNode(node.ID) {
		return nil, e.NewWithParams(codeUpgradeInProgress,
			"another upgrade is already running for node {0}", nodeLabel(node))
	}
	defer releaseNode(node.ID)

	client := ClientFor(node)
	emitInfo(options.OnInfo, messageInitializing)

	facts, err := client.NodeInfo(ctx)
	if err != nil {
		return nil, err
	}
	if facts.RuntimeOS() == "" || facts.RuntimeArch() == "" {
		return nil, errNodePlatformUnreported(node)
	}

	info, err := client.AgentInfo(ctx)
	if err != nil {
		return nil, err
	}
	if err := requireUpgradeCapability(info, node); err != nil {
		return nil, err
	}

	preflight, err := client.Preflight(ctx)
	if err != nil {
		return nil, err
	}
	if preflight.Busy {
		return nil, e.NewWithParams(codeNodeBusy,
			"node {0} is busy with an nginx control operation; try the upgrade again later", nodeLabel(node))
	}
	currentVersion := facts.CurrentVersion()
	if currentVersion == "" {
		currentVersion = preflight.Version
	}
	if unfinishedUpgrade(preflight.State) {
		if err := settlePreviousUpgrade(ctx, client, preflight.State, currentVersion, options); err != nil {
			return nil, err
		}
	}
	if preflight.OS != "" && preflight.Arch != "" &&
		(preflight.OS != facts.RuntimeOS() || preflight.Arch != facts.RuntimeArch()) {
		return nil, errNodePlatformMismatch(node,
			facts.RuntimeOS()+"/"+facts.RuntimeArch(), preflight.OS+"/"+preflight.Arch)
	}

	// The agent reports no GOARM variant, so the main router (aarch64) is
	// selected with an empty variant. Entries for 32 bit arm builds carry
	// their variant in the manifest and are never picked here.
	release, err := catalog.Resolve(Selection{
		Channel: options.Channel,
		Target:  options.Target,
		OS:      facts.RuntimeOS(),
		Arch:    facts.RuntimeArch(),
	})
	if err != nil {
		return nil, err
	}

	if preflight.DiskFreeBytes > 0 && preflight.DiskFreeBytes < release.Size+stagingHeadroom {
		return nil, e.NewWithParams(codeDiskSpaceLow,
			"node {0} has only {1} bytes free, which is not enough for the {2}-byte release plus {3} bytes of staging space",
			nodeLabel(node),
			fmt.Sprintf("%d", preflight.DiskFreeBytes),
			fmt.Sprintf("%d", release.Size),
			fmt.Sprintf("%d", stagingHeadroom))
	}

	localPath, err := catalog.Verify(release)
	if err != nil {
		return nil, err
	}

	result := &Result{
		FromVersion:    currentVersion,
		ToVersion:      release.Version,
		SHA256:         release.SHA256,
		DryRun:         options.DryRun,
		NginxPIDBefore: preflight.Nginx.PID,
	}

	if options.DryRun {
		emitInfo(options.OnInfo, messageDryRunComplete)
		return result, nil
	}

	emitInfo(options.OnInfo, messageUploading)
	upgradeID := uuid.NewString()
	upload, err := client.Upload(ctx, localPath, release, upgradeID, options.OnProgress)
	if err != nil {
		return nil, err
	}
	if upload.UpgradeID != "" {
		upgradeID = upload.UpgradeID
	}
	result.UpgradeID = upgradeID

	// The literal the upgrade page waits for. It is sent only after the agent
	// accepted the binary (HTTP 202) and before it restarts.
	emitInfo(options.OnInfo, messagePerforming)

	observed, err := waitHealthy(ctx, client, release.Version)
	if err != nil {
		if errors.Is(err, errHealthTimeout) {
			if currentVersion != "" && observed == currentVersion {
				return nil, e.NewWithParams(codeUpgradeRolledBack,
					"upgrade failed: {0}; the node was rolled back to the previous version ({1}) — if the node stays offline, check it manually",
					"the node stayed on the previous version", currentVersion)
			}
			return nil, e.NewWithParams(codeUpgradeNotConfirmed,
				"upgrade failed: {0}; the node may be offline — check it manually",
				fmt.Sprintf("the node did not report version %s within %s", release.Version, HealthCheckTimeout))
		}
		return nil, err
	}
	// The new process must still speak the protocol and advertise the upgrade
	// capability, otherwise the controller would leave the node in a state it
	// cannot manage again.
	infoAfter, err := client.AgentInfo(ctx)
	if err != nil {
		return nil, err
	}
	if err := requireUpgradeCapability(infoAfter, node); err != nil {
		return nil, err
	}

	confirm, err := client.Confirm(ctx, upgradeID, release.Version)
	if err != nil {
		if isConflict(err) {
			return nil, e.NewWithParams(codeVersionMismatch,
				"the node reports version {0} instead of the target {1}; a rollback was scheduled", observed, release.Version)
		}
		return nil, err
	}
	result.NginxPIDAfter = confirm.Nginx.PID

	if warning := nginxRestartedWarning(preflight.Nginx, confirm.Nginx); warning != "" {
		result.NginxRestarted = true
		result.Warnings = append(result.Warnings, warning)
		emitWarning(options.OnWarning, warning)
	}

	emitInfo(options.OnInfo, messageCompleted)
	return result, nil
}

// UpgradeAllowed reports whether the controller accepts an upgrade of node.
// The release page exposes the same value as upgrade_allowed, so the button
// state and the read-only mode advertised by the controller cannot drift.
func UpgradeAllowed(node *model.Node) bool {
	if node == nil || !node.HasCredential() {
		return false
	}
	if node.AuthMethod == model.NodeAuthMethodPaired {
		return true
	}
	return settings.NodeSettings.AgentUpgradeAllowLegacy
}

// unfinishedUpgrade reports whether the agent remembers an upgrade that was
// not confirmed or rolled back yet.
func unfinishedUpgrade(state *UpgradeState) bool {
	if state == nil {
		return false
	}
	switch state.Phase {
	case phaseStaged, phaseReplaced, phaseBootOK:
		return true
	default:
		return false
	}
}

// settlePreviousUpgrade handles the upgrade state an earlier attempt left
// behind before a new one starts.
//
//   - staged: the agent is still replacing/restarting. The watchdog owns the
//     outcome, so a new upgrade waits for it.
//   - replaced/boot_ok: the new binary already runs but was never confirmed
//     (for example the browser closed after the upload). When the running
//     version is the recorded target, the controller confirms it, which keeps
//     the recovery path without exposing a confirm/rollback route to the
//     browser. A version mismatch is a manual-intervention case.
//   - rolled_back (and any unknown phase): nothing to settle.
func settlePreviousUpgrade(
	ctx context.Context,
	client *Client,
	state *UpgradeState,
	currentVersion string,
	options Options,
) error {
	switch state.Phase {
	case phaseStaged:
		return e.NewWithParams(codeUpgradeUnfinished,
			"node {0} has an upgrade in progress ({1}); wait for the node watchdog to finish before trying again",
			nodeLabel(client.node), state.Phase)
	case phaseReplaced, phaseBootOK:
		if currentVersion != state.ToVersion {
			return e.NewWithParams(codeUpgradeUnconfirmed,
				"node {0} has an unconfirmed upgrade to {1}, but it reports version {2}; check the node manually before trying again",
				nodeLabel(client.node), state.ToVersion, currentVersion)
		}
		if options.DryRun {
			// A dry run must not write the agent state.
			return nil
		}
		if strings.TrimSpace(state.UpgradeID) == "" {
			return e.NewWithParams(codeUpgradeUnconfirmed,
				"node {0} reports an unconfirmed upgrade to {1} without an upgrade id; check the node manually",
				nodeLabel(client.node), state.ToVersion)
		}
		if _, err := client.Confirm(ctx, state.UpgradeID, currentVersion); err != nil {
			return e.NewWithParams(codeUpgradeUnfinished,
				"failed to confirm the previous unfinished upgrade to {0}: {1}",
				state.ToVersion, UserMessage(err))
		}
		emitInfo(options.OnInfo, fmt.Sprintf(messageConfirmedPrevious, state.ToVersion))
		return nil
	case phaseRolledBack:
		// The watchdog already rolled the node back; a new upgrade may start.
		return nil
	default:
		return nil
	}
}

// requireUpgradeCapability checks that the agent is the standalone protocol the
// controller upgrades and that it serves the upgrade primitives.
func requireUpgradeCapability(info *AgentInfo, node *model.Node) error {
	if info == nil || !info.AgentMode || info.AgentProtocol < agentproto.Protocol {
		return e.NewWithParams(codeAgentNotStandalone,
			"node {0} does not run the standalone agent protocol this controller can upgrade", nodeLabel(node))
	}
	if !agentproto.Supports(info.Capabilities, agentproto.CapUpgrade) {
		return e.NewWithParams(codeUpgradeUnsupported,
			"node {0} does not serve the agent upgrade endpoints", nodeLabel(node))
	}
	return nil
}

// waitHealthy polls /healthz until the node reports the target version or the
// deadline passes. It returns the last version it saw, so the caller can tell
// a rolled back node (old version) from an unreachable one.
func waitHealthy(ctx context.Context, client *Client, target string) (string, error) {
	deadline := time.Now().Add(HealthCheckTimeout)
	lastVersion := ""
	for {
		health, err := client.Health(ctx)
		if err == nil {
			lastVersion = strings.TrimSpace(health.Version)
			if lastVersion == target {
				return lastVersion, nil
			}
		}
		if !time.Now().Before(deadline) {
			return lastVersion, errHealthTimeout
		}
		timer := time.NewTimer(HealthCheckInterval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return lastVersion, ctx.Err()
		case <-timer.C:
		}
	}
}

// nginxRestartedWarning compares the nginx state before and after the upgrade.
// A changed master pid or a stopped nginx means something outside this feature
// touched nginx; that is a warning, never a failure.
func nginxRestartedWarning(before, after NginxState) string {
	if after.Running && !before.Running {
		return "the nginx service on the agent node was not running before the upgrade and is running after it; something outside this upgrade touched nginx"
	}
	if !after.Running {
		return "the nginx service on the agent node is not running after the upgrade; check it manually"
	}
	if before.PID != 0 && after.PID != 0 && before.PID != after.PID {
		return fmt.Sprintf(
			"the nginx master pid on the agent node changed from %d to %d during the upgrade; something outside this upgrade restarted nginx",
			before.PID, after.PID)
	}
	return ""
}

// isConflict reports whether the agent refused the confirmation with a
// version mismatch (HTTP 409).
func isConflict(err error) bool {
	var remote *RemoteError
	return errors.As(err, &remote) && remote.Status == http.StatusConflict
}

func emitInfo(onInfo func(string), message string) {
	if onInfo != nil {
		onInfo(message)
	}
}

func emitWarning(onWarning func(string), message string) {
	if onWarning != nil {
		onWarning(message)
	}
}
