// Package agentupgrade implements the controller side of upgrading a
// standalone agent node from a release directory kept on the controller.
//
// The package holds the pure orchestration: it selects a release from the
// local manifest, verifies the local binary, pushes it to the agent over
// signed requests and drives the preflight, health check, confirmation and
// nginx pid comparison. It deliberately does not import gin; the HTTP and
// WebSocket handlers in api/agentnode/upgrade.go map its results.
//
// Nothing in this package talks to the public release API: the controller is
// the only source of agent binaries (design/certs-logs-upgrade.md §4.1).
package agentupgrade

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/0xJacky/Nginx-UI/model"
	"github.com/uozi-tech/cosy"
)

// e is the cosy error scope of this package. A cosy error reaches the browser
// as {"scope","code","message"} and is what the upgrade page shows as its red
// error banner.
var e = cosy.NewErrorScope("agentupgrade")

// Error codes. They are stable so a UI or a log query can tell the failures
// apart; the message is the user-facing text.
const (
	codeReleaseDirNotConfigured = 54001
	codeManifestMissing         = 54002
	codeManifestUnreadable      = 54003
	codeManifestInvalid         = 54004
	codeReleasePlatformMissing  = 54005
	codeReleaseChannelMissing   = 54006
	codeReleaseTargetMissing    = 54007
	codeReleaseFileMissing      = 54008
	codeReleaseFileInvalid      = 54009
	codeNodeNotPaired           = 54010
	codeNodeBusy                = 54011
	codeUpgradeInProgress       = 54012
	codeUpgradeUnfinished       = 54013
	codeNodePlatformUnreported  = 54014
	codeNodePlatformMismatch    = 54015
	codeDiskSpaceLow            = 54016
	codeUpgradeRolledBack       = 54017
	codeUpgradeNotConfirmed     = 54018
	codeVersionMismatch         = 54019
	codeAgentNotStandalone      = 54020
	codeUpgradeUnsupported      = 54021
	codeUnknownChannel          = 54022
	codeUpgradeUnconfirmed      = 54023
)

// RemoteError is a failed request to the agent node. Status is the HTTP status
// the API layer should relay; Message is safe to show to the user and never
// contains the node URL or the controller credential.
type RemoteError struct {
	Status  int
	Message string
	// Err keeps the underlying cause for logs. It is never serialized.
	Err error
}

func (err *RemoteError) Error() string {
	if err == nil {
		return "<nil>"
	}
	if err.Err != nil {
		return fmt.Sprintf("agent request failed: %s: %v", err.Message, err.Err)
	}
	return "agent request failed: " + err.Message
}

// Unwrap exposes the underlying cause to errors.Is/errors.As.
func (err *RemoteError) Unwrap() error {
	if err == nil {
		return nil
	}
	return err.Err
}

// UserMessage returns the message shown to the person who started the upgrade.
// A remote error carries its own readable message; any other error (a cosy
// manifest error, a local verification failure) is already phrased for the
// user.
func UserMessage(err error) string {
	if err == nil {
		return ""
	}
	var remote *RemoteError
	if errors.As(err, &remote) && remote.Message != "" {
		return remote.Message
	}
	return err.Error()
}

// remoteReadFailure reports that the agent answered nothing to a read. A read
// can be retried by opening the page again.
func remoteReadFailure(node *model.Node, cause error) *RemoteError {
	return &RemoteError{
		Status:  http.StatusBadGateway,
		Message: fmt.Sprintf("agent node %s is unreachable", nodeLabel(node)),
		Err:     cause,
	}
}

// remoteNodeUnavailable reports a client that carries no node at all.
func remoteNodeUnavailable() *RemoteError {
	return &RemoteError{
		Status:  http.StatusBadGateway,
		Message: "the agent node is not available",
		Err:     errors.New("the agent node is missing"),
	}
}

// remoteWriteFailure reports that the agent answered nothing to a write. The
// write may or may not have been applied, so the outcome is unknown and it is
// never retried automatically.
func remoteWriteFailure(node *model.Node, cause error) *RemoteError {
	return &RemoteError{
		Status: http.StatusGatewayTimeout,
		Message: fmt.Sprintf(
			"agent node %s did not answer; the outcome is unknown — check the node manually",
			nodeLabel(node)),
		Err: cause,
	}
}

// remoteResponseFailure maps an HTTP error answer of the agent to a relayed
// status and message. An authentication failure of the controller's own node
// credential is rewritten, because a 401 would sign the browser out for a
// reason that says nothing about the caller's session.
func remoteResponseFailure(node *model.Node, status int, body []byte) *RemoteError {
	if status == http.StatusUnauthorized || status == http.StatusProxyAuthRequired {
		return &RemoteError{
			Status:  http.StatusBadGateway,
			Message: fmt.Sprintf("agent node %s rejected the controller credential", nodeLabel(node)),
			Err:     fmt.Errorf("agent returned HTTP %d", status),
		}
	}
	if status < 400 || status > 599 {
		return &RemoteError{
			Status:  http.StatusBadGateway,
			Message: fmt.Sprintf("agent node %s returned an unexpected response", nodeLabel(node)),
			Err:     fmt.Errorf("agent returned HTTP %d", status),
		}
	}
	message := agentErrorText(body)
	if message == "" {
		message = http.StatusText(status)
		if message == "" {
			message = fmt.Sprintf("agent node %s returned HTTP %d", nodeLabel(node), status)
		}
	}
	return &RemoteError{Status: status, Message: message}
}

// agentErrorText extracts the message of an agent error body and expands the
// cosy {n} parameter convention, so a message such as "upgrade rejected: {0}"
// carries its reason to the upgrade page.
func agentErrorText(body []byte) string {
	if len(body) == 0 {
		return ""
	}
	var payload struct {
		Message string   `json:"message"`
		Params  []string `json:"params"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return ""
	}
	message := payload.Message
	for index, param := range payload.Params {
		message = strings.Replace(message, fmt.Sprintf("{%d}", index), param, 1)
	}
	return message
}

func nodeLabel(node *model.Node) string {
	if node == nil {
		return "unknown"
	}
	if node.Name != "" {
		return node.Name
	}
	return fmt.Sprintf("#%d", node.ID)
}

// Local user-facing errors. Each constructor keeps the wording in one place so
// the upgrade page and the unit tests cannot drift.

func errManifestMissing(dir string) error {
	return e.NewWithParams(codeManifestMissing,
		"the agent release manifest is missing from {0}; build one with scripts/build-agent-release.sh", dir)
}

func errManifestUnreadable(dir string, cause error) error {
	return e.NewWithParams(codeManifestUnreadable,
		"the agent release manifest in {0} cannot be read: {1}", dir, cause.Error())
}

func errManifestInvalid(dir string, cause error) error {
	return e.NewWithParams(codeManifestInvalid,
		"the agent release manifest in {0} is invalid: {1}", dir, cause.Error())
}

func errReleaseFileMissing(file, dir string) error {
	return e.NewWithParams(codeReleaseFileMissing,
		"the agent release file {0} is missing from {1}", file, dir)
}

func errReleaseFileInvalid(file string, cause error) error {
	return e.NewWithParams(codeReleaseFileInvalid,
		"the agent release file {0} does not match the manifest: {1}", file, cause.Error())
}

func errNodePlatformUnreported(node *model.Node) error {
	return e.NewWithParams(codeNodePlatformUnreported,
		"node {0} did not report its operating system and architecture", nodeLabel(node))
}

func errNodePlatformMismatch(node *model.Node, facts, preflight string) error {
	return e.NewWithParams(codeNodePlatformMismatch,
		"node {0} reported inconsistent platforms: {1} from the node facts and {2} from the upgrade preflight",
		nodeLabel(node), facts, preflight)
}

func errReleaseFileSize(file string, got, want int64) error {
	return errReleaseFileInvalid(file, fmt.Errorf("size is %d bytes, the manifest says %d", got, want))
}

func errReleaseFileDigest(file, got, want string) error {
	return errReleaseFileInvalid(file,
		fmt.Errorf("sha256 is %s, the manifest says %s", got, want))
}

func errUnknownChannel(channel string) error {
	return e.NewWithParams(codeUnknownChannel,
		"unknown agent release channel {0}; use stable, prerelease or dev", channel)
}

func errPlatformMissing(platform string) error {
	return e.NewWithParams(codeReleasePlatformMissing,
		"no agent release in the controller release directory targets {0}", platform)
}

func errChannelMissing(channel, platform, available string) error {
	return e.NewWithParams(codeReleaseChannelMissing,
		"no {0} agent release targets {1}; available channels: {2}", channel, platform, available)
}

func errTargetMissing(target, platform string) error {
	return e.NewWithParams(codeReleaseTargetMissing,
		"agent release {0} for {1} is not available in the controller release directory", target, platform)
}

func errReleaseDirNotConfigured() error {
	return e.New(codeReleaseDirNotConfigured,
		"the controller has no agent release directory configured; set [node] AgentReleaseDir")
}

func errPathEscape(path string) error {
	return fmt.Errorf("%q must be a relative path inside the release directory and must not contain '..'", path)
}
