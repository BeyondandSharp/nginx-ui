package agentupgrade

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"sync"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/nodeauth"
	internaltransport "github.com/0xJacky/Nginx-UI/internal/transport"
	"github.com/0xJacky/Nginx-UI/model"
)

// Request timeouts of the upgrade flow. They are variables so tests can
// shorten them without sleeping for minutes.
var (
	// readRequestTimeout bounds the facts read before an upgrade.
	readRequestTimeout = 15 * time.Second
	// uploadRequestTimeout bounds the signed binary upload (design §4.4.7).
	uploadRequestTimeout = 5 * time.Minute
	// confirmRequestTimeout bounds the confirmation of a finished upgrade.
	confirmRequestTimeout = 10 * time.Second
	// rollbackRequestTimeout bounds the manual rollback safety line.
	rollbackRequestTimeout = 10 * time.Second
	// healthRequestTimeout bounds one /healthz poll. The poll is repeated every
	// second, so one slow answer must not stall the whole wait.
	healthRequestTimeout = 5 * time.Second
)

const (
	// maxAgentResponseBody caps a JSON answer of the agent.
	maxAgentResponseBody = 1 << 20
)

// Agent paths used by the controller. They are the §4.3 contract of
// design/certs-logs-upgrade.md.
const (
	nodeFactsPath      = "/api/node"
	agentInfoPath      = "/api/agent/info"
	upgradePath        = "/api/agent/upgrade"
	confirmUpgradePath = "/api/agent/upgrade/confirm"
	rollbackPath       = "/api/agent/upgrade/rollback"
	healthzPath        = "/healthz"
)

// Client talks to one standalone agent with the credential this controller
// stores for it. Every call builds a fresh signed HTTP client with the timeout
// of that operation.
type Client struct {
	node *model.Node
	// The health poll runs once per second for up to three minutes, so it
	// reuses one transport instead of building a fresh idle pool per poll.
	healthOnce   sync.Once
	healthClient *http.Client
	healthErr    error
}

// ClientFor returns a client for node.
func ClientFor(node *model.Node) *Client {
	return &Client{node: node}
}

// VersionInfo is the version block of GET /api/node and /healthz.
type VersionInfo struct {
	Version    string `json:"version"`
	BuildID    int    `json:"build_id"`
	TotalBuild int    `json:"total_build"`
	ShortHash  string `json:"short_hash"`
}

// NodeRuntimeInfo is the runtime block of GET /api/node.
type NodeRuntimeInfo struct {
	OS         string       `json:"os"`
	Arch       string       `json:"arch"`
	ExPath     string       `json:"ex_path"`
	CurVersion *VersionInfo `json:"cur_version"`
	InDocker   bool         `json:"in_docker"`
}

// NodeInfo is the subset of GET /api/node the upgrade needs: the platform and
// the version the agent currently runs.
type NodeInfo struct {
	Runtime       NodeRuntimeInfo `json:"node_runtime_info"`
	Version       string          `json:"version"`
	AgentMode     bool            `json:"agent_mode"`
	AgentProtocol int             `json:"agent_protocol"`
}

// RuntimeOS is the operating system the agent reported, with a fallback to the
// flat version field for an agent that omits the runtime block.
func (n *NodeInfo) RuntimeOS() string {
	if n == nil {
		return ""
	}
	return n.Runtime.OS
}

// RuntimeArch is the architecture the agent reported.
func (n *NodeInfo) RuntimeArch() string {
	if n == nil {
		return ""
	}
	return n.Runtime.Arch
}

// CurrentVersion is the version the agent is running.
func (n *NodeInfo) CurrentVersion() string {
	if n == nil {
		return ""
	}
	if n.Runtime.CurVersion != nil && n.Runtime.CurVersion.Version != "" {
		return n.Runtime.CurVersion.Version
	}
	return n.Version
}

// AgentInfo is the subset of GET /api/agent/info the upgrade needs.
type AgentInfo struct {
	AgentMode     bool     `json:"agent_mode"`
	AgentProtocol int      `json:"agent_protocol"`
	Capabilities  []string `json:"capabilities"`
}

// NginxState is the nginx running state reported by the upgrade preflight and
// by the confirmation. Its pid proves whether nginx was restarted.
type NginxState struct {
	Running bool `json:"running"`
	PID     int  `json:"pid"`
}

// UpgradeState is an unfinished upgrade the agent still remembers.
type UpgradeState struct {
	UpgradeID   string    `json:"upgrade_id"`
	Phase       string    `json:"phase"`
	FromVersion string    `json:"from_version"`
	ToVersion   string    `json:"to_version"`
	Deadline    time.Time `json:"deadline"`
}

// Preflight is the answer of GET /api/agent/upgrade.
type Preflight struct {
	Version             string        `json:"version"`
	ExPath              string        `json:"ex_path"`
	OS                  string        `json:"os"`
	Arch                string        `json:"arch"`
	PreviousVersion     string        `json:"previous_version"`
	PreviousPath        string        `json:"previous_path"`
	RollbackAvailable   bool          `json:"rollback_available"`
	WatchdogSupported   bool          `json:"watchdog_supported"`
	ServiceRestartCmd   string        `json:"service_restart_cmd"`
	RestartCmdAvailable bool          `json:"restart_cmd_available"`
	PairedOnly          bool          `json:"paired_only"`
	LegacyAllowed       bool          `json:"legacy_allowed"`
	Busy                bool          `json:"busy"`
	DiskFreeBytes       int64         `json:"disk_free_bytes"`
	Nginx               NginxState    `json:"nginx"`
	State               *UpgradeState `json:"state"`
}

// UploadResult is the 202 answer of PUT /api/agent/upgrade.
type UploadResult struct {
	Message        string `json:"message"`
	UpgradeID      string `json:"upgrade_id"`
	FromVersion    string `json:"from_version"`
	ToVersion      string `json:"to_version"`
	StagedSHA256   string `json:"staged_sha256"`
	PreviousPath   string `json:"previous_path"`
	RestartPending bool   `json:"restart_pending"`
}

// Health is the answer of GET /healthz.
type Health struct {
	Status     string `json:"status"`
	Version    string `json:"version"`
	InstanceID string `json:"instance_id"`
}

// ConfirmResult is the answer of POST /api/agent/upgrade/confirm.
type ConfirmResult struct {
	Message string     `json:"message"`
	State   string     `json:"state"`
	Nginx   NginxState `json:"nginx"`
}

// NodeInfo reads the platform and current version of the agent.
func (c *Client) NodeInfo(ctx context.Context) (*NodeInfo, error) {
	var info NodeInfo
	if err := c.doJSON(ctx, http.MethodGet, nodeFactsPath, nil, readRequestTimeout, &info); err != nil {
		return nil, err
	}
	return &info, nil
}

// AgentInfo reads the protocol and primitive capabilities of the agent.
func (c *Client) AgentInfo(ctx context.Context) (*AgentInfo, error) {
	var info AgentInfo
	if err := c.doJSON(ctx, http.MethodGet, agentInfoPath, nil, readRequestTimeout, &info); err != nil {
		return nil, err
	}
	return &info, nil
}

// Preflight reads the upgrade state of the agent before anything is uploaded.
func (c *Client) Preflight(ctx context.Context) (*Preflight, error) {
	var preflight Preflight
	if err := c.doJSON(ctx, http.MethodGet, upgradePath, nil, readRequestTimeout, &preflight); err != nil {
		return nil, err
	}
	return &preflight, nil
}

// Upload streams the local binary to the agent. version, sha256 and upgrade_id
// travel in the signed query; the body is the raw binary.
func (c *Client) Upload(
	ctx context.Context,
	filePath string,
	release *Release,
	upgradeID string,
	onProgress func(float64),
) (*UploadResult, error) {
	if c == nil || c.node == nil {
		return nil, remoteNodeUnavailable()
	}
	if release == nil || upgradeID == "" {
		return nil, remoteWriteFailure(c.node, errors.New("the release or the upgrade id is empty"))
	}

	file, err := os.Open(filePath)
	if err != nil {
		return nil, errReleaseFileInvalid(release.File, err)
	}
	defer file.Close()

	info, err := file.Stat()
	if err != nil {
		return nil, errReleaseFileInvalid(release.File, err)
	}
	if info.Size() != release.Size {
		return nil, errReleaseFileSize(release.File, info.Size(), release.Size)
	}

	values := url.Values{}
	values.Set("version", release.Version)
	values.Set("sha256", release.SHA256)
	values.Set("upgrade_id", upgradeID)
	target, err := c.target(upgradePath, values)
	if err != nil {
		return nil, remoteWriteFailure(c.node, err)
	}

	client, err := nodeauth.NewUserHTTPClient(c.node, uploadRequestTimeout)
	if err != nil {
		return nil, remoteWriteFailure(c.node, err)
	}
	reader := &progressReader{reader: file, total: info.Size(), onProgress: onProgress}
	request, err := http.NewRequestWithContext(ctx, http.MethodPut, target, reader)
	if err != nil {
		return nil, remoteWriteFailure(c.node, err)
	}
	request.ContentLength = info.Size()
	request.Header.Set("Content-Type", "application/octet-stream")
	request.Header.Set("Accept", "application/json")

	response, err := client.Do(request)
	if err != nil {
		return nil, remoteWriteFailure(c.node, err)
	}
	defer response.Body.Close()

	body, err := io.ReadAll(io.LimitReader(response.Body, maxAgentResponseBody+1))
	if err != nil {
		return nil, remoteWriteFailure(c.node, err)
	}
	if response.StatusCode != http.StatusAccepted {
		return nil, remoteResponseFailure(c.node, response.StatusCode, body)
	}

	result := &UploadResult{}
	if len(body) > 0 {
		if err := json.Unmarshal(body, result); err != nil {
			return nil, &RemoteError{
				Status:  http.StatusBadGateway,
				Message: fmt.Sprintf("agent node %s returned an invalid upgrade answer", nodeLabel(c.node)),
				Err:     err,
			}
		}
	}
	if result.UpgradeID == "" {
		result.UpgradeID = upgradeID
	}
	return result, nil
}

// Confirm tells the agent the upgraded process answered with the target
// version and asks it to keep the upgrade.
func (c *Client) Confirm(ctx context.Context, upgradeID, observedVersion string) (*ConfirmResult, error) {
	values := url.Values{}
	values.Set("upgrade_id", upgradeID)
	values.Set("observed_version", observedVersion)
	var result ConfirmResult
	if err := c.doJSON(ctx, http.MethodPost, confirmUpgradePath, values, confirmRequestTimeout, &result); err != nil {
		return nil, err
	}
	return &result, nil
}

// Rollback triggers the agent rollback safety line. It is not used by the
// normal flow, where the agent watchdog already rolled back; it is the manual
// fallback for the grey area where confirmation failed after the version
// changed (design §4.3.4).
func (c *Client) Rollback(ctx context.Context, upgradeID string) error {
	values := url.Values{}
	values.Set("upgrade_id", upgradeID)
	return c.doJSON(ctx, http.MethodPost, rollbackPath, values, rollbackRequestTimeout, nil)
}

// Health polls /healthz. The endpoint is public on the agent (it exposes only
// the version), so the poll is not signed.
func (c *Client) Health(ctx context.Context) (*Health, error) {
	if c == nil || c.node == nil {
		return nil, errors.New("the agent node is not available")
	}
	target, err := c.target(healthzPath, nil)
	if err != nil {
		return nil, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Accept", "application/json")
	client, err := c.healthHTTPClient()
	if err != nil {
		return nil, err
	}
	response, err := client.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4<<10))
		return nil, fmt.Errorf("the node answered /healthz with HTTP %d", response.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, maxAgentResponseBody))
	if err != nil {
		return nil, err
	}
	var health Health
	if err := json.Unmarshal(body, &health); err != nil {
		return nil, fmt.Errorf("the node returned an invalid /healthz answer: %w", err)
	}
	return &health, nil
}

// healthHTTPClient lazily builds the unsigned client used for /healthz. The
// endpoint is public; signed polling would also write the node credential use
// timestamp on every poll.
func (c *Client) healthHTTPClient() (*http.Client, error) {
	c.healthOnce.Do(func() {
		base, err := internaltransport.NewTransport()
		if err != nil {
			c.healthErr = err
			return
		}
		c.healthClient = &http.Client{Transport: base, Timeout: healthRequestTimeout}
	})
	return c.healthClient, c.healthErr
}

// doJSON performs one signed JSON request against the agent.
func (c *Client) doJSON(
	ctx context.Context,
	method, path string,
	values url.Values,
	timeout time.Duration,
	out any,
) error {
	if c == nil || c.node == nil {
		return remoteNodeUnavailable()
	}
	target, err := c.target(path, values)
	if err != nil {
		return remoteReadFailure(c.node, err)
	}
	client, err := nodeauth.NewUserHTTPClient(c.node, timeout)
	if err != nil {
		return remoteReadFailure(c.node, err)
	}
	request, err := http.NewRequestWithContext(ctx, method, target, nil)
	if err != nil {
		return remoteReadFailure(c.node, err)
	}
	request.Header.Set("Accept", "application/json")

	response, err := client.Do(request)
	if err != nil {
		return c.transportFailure(method, err)
	}
	defer response.Body.Close()

	body, err := io.ReadAll(io.LimitReader(response.Body, maxAgentResponseBody+1))
	if err != nil {
		return c.transportFailure(method, err)
	}
	if len(body) > maxAgentResponseBody {
		return &RemoteError{
			Status:  http.StatusBadGateway,
			Message: fmt.Sprintf("agent node %s returned a response that is too large", nodeLabel(c.node)),
		}
	}
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return remoteResponseFailure(c.node, response.StatusCode, body)
	}
	if out == nil || len(body) == 0 {
		return nil
	}
	if err := json.Unmarshal(body, out); err != nil {
		return &RemoteError{
			Status:  http.StatusBadGateway,
			Message: fmt.Sprintf("agent node %s returned an invalid answer", nodeLabel(c.node)),
			Err:     err,
		}
	}
	return nil
}

// transportFailure maps a request the agent never answered. A read may be
// retried; a write may or may not have been applied.
func (c *Client) transportFailure(method string, cause error) error {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return remoteReadFailure(c.node, cause)
	default:
		return remoteWriteFailure(c.node, cause)
	}
}

// target builds the absolute agent URL for path and query. The node URL may
// carry a reverse-proxy path prefix, which GetUrl already keeps.
func (c *Client) target(path string, values url.Values) (string, error) {
	if c == nil || c.node == nil {
		return "", errors.New("the agent node is not available")
	}
	raw, err := c.node.GetUrl(path)
	if err != nil {
		return "", errors.New("the node URL is invalid")
	}
	if len(values) == 0 {
		return raw, nil
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return "", errors.New("the node URL is invalid")
	}
	query := parsed.Query()
	for key, list := range values {
		for _, value := range list {
			query.Add(key, value)
		}
	}
	parsed.RawQuery = query.Encode()
	return parsed.String(), nil
}

// progressReader reports upload progress in whole percent. The signed
// transport stages the body before sending it, so the callback observes the
// local read of the binary rather than the wire transfer; for a handful of
// megabytes the two are effectively simultaneous.
type progressReader struct {
	reader     io.Reader
	total      int64
	read       int64
	last       int
	onProgress func(float64)
}

func (p *progressReader) Read(buffer []byte) (int, error) {
	n, err := p.reader.Read(buffer)
	p.read += int64(n)
	if p.onProgress != nil && p.total > 0 {
		percent := int(float64(p.read) * 100 / float64(p.total))
		if percent > 100 {
			percent = 100
		}
		if percent > p.last {
			p.last = percent
			p.onProgress(float64(percent))
		}
	}
	return n, err
}
