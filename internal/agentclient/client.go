// Package agentclient is the controller-side client for the minimal agent. It
// speaks the versioned /agent/v1 contract and reuses the controller's node
// signing transport, so the agent verifies the same Ed25519 envelope as a full
// peer.
package agentclient

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/0xJacky/Nginx-UI/internal/collectorapi"
	"github.com/0xJacky/Nginx-UI/internal/nodeauth"
	"github.com/0xJacky/Nginx-UI/internal/transport"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/google/uuid"
)

const (
	defaultTimeout = 30 * time.Second
	applyTimeout   = 5 * time.Minute
	maxResponse    = 16 << 20
)

// Client talks to one runtime agent.
type Client struct {
	node *model.Node
	base *url.URL
	http *http.Client
}

// Error is an agent response with a non-2xx status.
type Error struct {
	StatusCode int
	Code       string
	Message    string
}

func (e *Error) Error() string {
	if e == nil {
		return ""
	}
	if e.Code == "" {
		return fmt.Sprintf("agent responded %d: %s", e.StatusCode, e.Message)
	}
	return fmt.Sprintf("agent responded %d (%s): %s", e.StatusCode, e.Code, e.Message)
}

// New creates a client for a runtime node.
func New(node *model.Node) (*Client, error) {
	if node == nil {
		return nil, errors.New("node is required")
	}
	if node.Kind != "" && node.Kind != model.NodeKindRuntime {
		return nil, fmt.Errorf("node %q is not a runtime agent", node.Name)
	}
	base, err := url.Parse(strings.TrimSpace(node.URL))
	if err != nil {
		return nil, fmt.Errorf("parse node URL: %w", err)
	}
	if base.Scheme == "" || base.Host == "" {
		return nil, errors.New("node URL must be absolute")
	}
	baseTransport, err := transport.NewTransport()
	if err != nil {
		return nil, err
	}
	// A runtime agent is not a replication target, so skip the loop guard and
	// the Replicated-From marker used between full peers.
	httpClient := &http.Client{Transport: nodeauth.NewTransport(node, baseTransport)}
	return newClient(node, base, httpClient), nil
}

func newClient(node *model.Node, base *url.URL, httpClient *http.Client) *Client {
	return &Client{node: node, base: base, http: httpClient}
}

// Info returns the agent, runtime, nginx, and layout metadata.
func (c *Client) Info(ctx context.Context) (*agentapi.Info, error) {
	var info agentapi.Info
	if err := c.doJSON(ctx, http.MethodGet, agentapi.PathInfo, nil, nil, &info); err != nil {
		return nil, err
	}
	return &info, nil
}

// Inventory lists the site and stream files the agent can see.
func (c *Client) Inventory(ctx context.Context) (*agentapi.Inventory, error) {
	var inventory agentapi.Inventory
	if err := c.doJSON(ctx, http.MethodGet, agentapi.PathInventory, nil, nil, &inventory); err != nil {
		return nil, err
	}
	return &inventory, nil
}

// ReadNodeFile reads one allowlisted file through the shell primitive.
func (c *Client) ReadNodeFile(ctx context.Context, path string) (*agentapi.FilePayload, error) {
	var payload agentapi.FilePayload
	if err := c.doJSON(ctx, http.MethodGet, agentapi.PathFilesRead, url.Values{"path": {path}}, nil, &payload); err != nil {
		return nil, err
	}
	return &payload, nil
}

// StatNodeFile returns metadata for one allowlisted path.
func (c *Client) StatNodeFile(ctx context.Context, path string) (*agentapi.FileEntry, error) {
	var entry agentapi.FileEntry
	if err := c.doJSON(ctx, http.MethodGet, agentapi.PathFilesStat, url.Values{"path": {path}}, nil, &entry); err != nil {
		return nil, err
	}
	return &entry, nil
}

// ListNodeFiles lists one allowlisted directory.
func (c *Client) ListNodeFiles(ctx context.Context, dir string) ([]agentapi.FileEntry, error) {
	var entries []agentapi.FileEntry
	if err := c.doJSON(ctx, http.MethodGet, agentapi.PathFilesList, url.Values{"dir": {dir}}, nil, &entries); err != nil {
		return nil, err
	}
	return entries, nil
}

// Status returns nginx state and host metrics.
func (c *Client) Status(ctx context.Context) (*agentapi.Status, error) {
	var status agentapi.Status
	if err := c.doJSON(ctx, http.MethodGet, agentapi.PathStatus, nil, nil, &status); err != nil {
		return nil, err
	}
	return &status, nil
}

// Test runs `nginx -t` on the agent.
func (c *Client) Test(ctx context.Context) (*agentapi.ControlResult, error) {
	var result agentapi.ControlResult
	if err := c.doJSON(ctx, http.MethodPost, agentapi.PathNginxTest, nil, nil, &result); err != nil {
		return nil, err
	}
	return &result, nil
}

// Reload reloads nginx on the agent.
func (c *Client) Reload(ctx context.Context) (*agentapi.ControlResult, error) {
	var result agentapi.ControlResult
	if err := c.doJSON(ctx, http.MethodPost, agentapi.PathNginxReload, nil, nil, &result); err != nil {
		return nil, err
	}
	return &result, nil
}

// Restart starts an asynchronous restart on the agent and returns the
// operation snapshot.
func (c *Client) Restart(ctx context.Context) (*agentapi.Operation, error) {
	var operation agentapi.Operation
	if err := c.doJSON(ctx, http.MethodPost, agentapi.PathNginxRestart, nil, nil, &operation); err != nil {
		return nil, err
	}
	return &operation, nil
}

// Operation returns the current snapshot of one restart operation.
func (c *Client) Operation(ctx context.Context, id string) (*agentapi.Operation, error) {
	query := url.Values{"id": []string{id}}
	var operation agentapi.Operation
	if err := c.doJSON(ctx, http.MethodGet, agentapi.PathOperations, query, nil, &operation); err != nil {
		return nil, err
	}
	return &operation, nil
}

// Apply sends an atomic primitive plan.
func (c *Client) Apply(ctx context.Context, request *agentapi.ApplyRequest) (*agentapi.ApplyResult, error) {
	if request == nil {
		return nil, errors.New("apply request is required")
	}
	if request.IdempotencyKey == "" {
		request.IdempotencyKey = uuid.NewString()
	}
	ctx, cancel := withDeadline(ctx, applyTimeout)
	defer cancel()

	var lastErr error
	for attempt := 1; attempt <= 3; attempt++ {
		var result agentapi.ApplyResult
		err := c.doJSON(ctx, http.MethodPost, agentapi.PathApply, nil, request, &result)
		if err == nil {
			return &result, nil
		}
		lastErr = err
		// A save and a follow-up enable can overlap on the agent. Each apply
		// is atomic and idempotent, so retrying the later one is safe.
		var agentErr *Error
		if !errors.As(err, &agentErr) || agentErr.StatusCode != 409 || agentErr.Code != agentapi.CodeApplyInProgress || attempt == 3 {
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(time.Duration(attempt) * 500 * time.Millisecond):
		}
	}
	return nil, lastErr
}

// RunModuleAction executes one module action and returns its raw JSON result.
func (c *Client) RunModuleAction(ctx context.Context, request agentapi.ModuleActionRequest) (json.RawMessage, error) {
	var result json.RawMessage
	ctx, cancel := withDeadline(ctx, 10*time.Minute)
	defer cancel()
	if err := c.doJSON(ctx, http.MethodPost, agentapi.PathModuleAction, nil, request, &result); err != nil {
		return nil, err
	}
	return result, nil
}

func (c *Client) doJSON(ctx context.Context, method, path string, query url.Values, body, out any) error {
	ctx, cancel := withDeadline(ctx, defaultTimeout)
	defer cancel()
	request, err := c.request(ctx, method, path, query, body)
	if err != nil {
		return err
	}
	response, err := c.http.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return c.decodeError(response)
	}
	if out == nil {
		return nil
	}
	payload, err := io.ReadAll(io.LimitReader(response.Body, maxResponse))
	if err != nil {
		return err
	}
	var envelope struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(payload, &envelope); err != nil {
		return fmt.Errorf("decode agent response: %w", err)
	}
	if len(envelope.Data) == 0 {
		return errors.New("agent response has no data")
	}
	if err := json.Unmarshal(envelope.Data, out); err != nil {
		return fmt.Errorf("decode agent data: %w", err)
	}
	return nil
}

func (c *Client) request(ctx context.Context, method, path string, query url.Values, body any) (*http.Request, error) {
	endpoint, err := c.endpoint(path, query)
	if err != nil {
		return nil, err
	}
	var reader io.Reader
	if body != nil {
		payload, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("encode agent request: %w", err)
		}
		reader = bytes.NewReader(payload)
	}
	request, err := http.NewRequestWithContext(ctx, method, endpoint, reader)
	if err != nil {
		return nil, err
	}
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	request.Header.Set("Accept", "application/json")
	return request, nil
}

func (c *Client) endpoint(path string, query url.Values) (string, error) {
	if c.base == nil {
		return "", errors.New("agent base URL is missing")
	}
	base := *c.base
	base.Path = strings.TrimRight(base.Path, "/") + path
	base.RawQuery = query.Encode()
	base.Fragment = ""
	return base.String(), nil
}

func (c *Client) decodeError(response *http.Response) error {
	payload, _ := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	var envelope agentapi.ErrorResponse
	if err := json.Unmarshal(payload, &envelope); err == nil && envelope.Error.Message != "" {
		return &Error{StatusCode: response.StatusCode, Code: envelope.Error.Code, Message: envelope.Error.Message}
	}
	message := strings.TrimSpace(string(payload))
	if message == "" {
		message = http.StatusText(response.StatusCode)
	}
	return &Error{StatusCode: response.StatusCode, Message: message}
}

func withDeadline(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	if _, ok := ctx.Deadline(); ok {
		return context.WithCancel(ctx)
	}
	return context.WithTimeout(ctx, timeout)
}

// ModuleStatus returns the collector module state.
func (c *Client) RestartModuleWorker(ctx context.Context, name string) (*agentapi.ModuleState, error) {
	var state agentapi.ModuleState
	if err := c.doJSON(ctx, http.MethodPost, agentapi.PathModuleRestart, url.Values{"name": {name}}, nil, &state); err != nil {
		return nil, err
	}
	return &state, nil
}

func (c *Client) RollbackModule(ctx context.Context, name string) (*agentapi.ModuleState, error) {
	var state agentapi.ModuleState
	if err := c.doJSON(ctx, http.MethodPost, agentapi.PathModuleRollback, url.Values{"name": {name}}, nil, &state); err != nil {
		return nil, err
	}
	return &state, nil
}

func (c *Client) ModuleStatus(ctx context.Context) (*agentapi.ModuleState, error) {
	return c.ModuleStatusNamed(ctx, collectorapi.ModuleName)
}

// ModuleStatusNamed returns the state of one module host.
func (c *Client) ModuleStatusNamed(ctx context.Context, name string) (*agentapi.ModuleState, error) {
	var state agentapi.ModuleState
	query := url.Values{}
	if name != "" {
		query.Set("name", name)
	}
	if err := c.doJSON(ctx, http.MethodGet, agentapi.PathModules, query, nil, &state); err != nil {
		return nil, err
	}
	return &state, nil
}

// InstallModule uploads and activates a signed module artifact.
func (c *Client) InstallModule(ctx context.Context, manifest, signature, artifact []byte) (*agentapi.ModuleState, error) {
	request := agentapi.ModuleInstallRequest{
		Manifest:  base64.StdEncoding.EncodeToString(manifest),
		Signature: base64.StdEncoding.EncodeToString(signature),
		Artifact:  base64.StdEncoding.EncodeToString(artifact),
	}
	ctx, cancel := withDeadline(ctx, applyTimeout)
	defer cancel()
	var state agentapi.ModuleState
	if err := c.doJSON(ctx, http.MethodPost, agentapi.PathModuleInstall, nil, request, &state); err != nil {
		return nil, err
	}
	return &state, nil
}

// DisableModule removes the installed module from the agent.
func (c *Client) DisableModule(ctx context.Context, name string) (*agentapi.ModuleState, error) {
	var state agentapi.ModuleState
	if err := c.doJSON(ctx, http.MethodPost, agentapi.PathModuleDisable, nil, agentapi.ModuleDisableRequest{Name: name}, &state); err != nil {
		return nil, err
	}
	return &state, nil
}

// UninstallModule removes a module and its files from the node.
func (c *Client) UninstallModule(ctx context.Context, name string, cascade bool) (*agentapi.ModuleState, error) {
	var state agentapi.ModuleState
	request := agentapi.ModuleDisableRequest{Name: name, Cascade: cascade}
	if err := c.doJSON(ctx, http.MethodPost, agentapi.PathModuleUninstall, nil, request, &state); err != nil {
		return nil, err
	}
	return &state, nil
}

// CollectModule executes the active collector module.
// ModuleSettings returns the settings schema and effective values of a module.
func (c *Client) ModuleSettings(ctx context.Context, name string) (*agentapi.ModuleSettingsPayload, error) {
	var payload agentapi.ModuleSettingsPayload
	if err := c.doJSON(ctx, http.MethodGet, agentapi.PathModuleSettings, url.Values{"name": {name}}, nil, &payload); err != nil {
		return nil, err
	}
	return &payload, nil
}

// SaveModuleSettings updates the values of one module.
func (c *Client) SaveModuleSettings(ctx context.Context, name string, values map[string]string) (*agentapi.ModuleSettingsPayload, error) {
	var payload agentapi.ModuleSettingsPayload
	body := agentapi.ModuleSettingsRequest{Name: name, Values: values}
	if err := c.doJSON(ctx, http.MethodPut, agentapi.PathModuleSettings, nil, body, &payload); err != nil {
		return nil, err
	}
	return &payload, nil
}

func (c *Client) CollectModule(ctx context.Context, request agentapi.ModuleCollectRequest) (*agentapi.ModuleCollectResponse, error) {
	var response agentapi.ModuleCollectResponse
	ctx, cancel := withDeadline(ctx, defaultTimeout)
	defer cancel()
	if err := c.doJSON(ctx, http.MethodPost, agentapi.PathModuleCollect, nil, request, &response); err != nil {
		return nil, err
	}
	return &response, nil
}
