package agentnode

import (
	"bytes"
	"context"
	cryptosha256 "crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/nodeauth"
	"github.com/0xJacky/Nginx-UI/model"
)

// Agent request timeouts. They are variables so tests can shorten them.
var (
	// clientReadTimeout bounds the facts the controller reads from an agent.
	clientReadTimeout = 10 * time.Second
	// clientWriteTimeout is generous because files/apply may run nginx -t and
	// a reload on the node.
	clientWriteTimeout = 90 * time.Second
	// clientProbeTimeout bounds the upstream availability probe.
	clientProbeTimeout = 20 * time.Second
	// clientRestoreTimeout covers pushing a whole nginx tree and the nginx -t
	// and reload the agent runs after it. It matches the per-node timeout of
	// the restore-to-node endpoint.
	clientRestoreTimeout = 5 * time.Minute
)

const (
	sitesPath  = "/api/agent/sites"
	applyPath  = "/api/agent/files/apply"
	probePath  = "/api/agent/probe"
	configPath = "/api/config"
	// maxResponseBody caps an agent response; a site list with contents can
	// legitimately reach 16 MiB.
	maxResponseBody = 32 << 20
)

// Client talks to one standalone agent node with the credential the controller
// stores for it. It is cheap: the HTTP client is built per call with the
// timeout of that operation.
type Client struct {
	node *model.Node
}

// ClientFor returns a client for node.
func ClientFor(node *model.Node) *Client {
	return &Client{node: node}
}

// SiteEntry is one site fact returned by GET /api/agent/sites. EnabledPath is
// the enabled link the agent found: a Windows node reports a path ending in
// .conf, while Name stays the sites-available file name on both sides.
type SiteEntry struct {
	Name           string    `json:"name"`
	AvailablePath  string    `json:"available_path"`
	ModifiedAt     time.Time `json:"modified_at"`
	Size           int64     `json:"size"`
	Status         string    `json:"status"`
	EnabledKind    string    `json:"enabled_kind"`
	EnabledTarget  string    `json:"enabled_target"`
	EnabledPath    string    `json:"enabled_path"`
	ContentSHA256  string    `json:"content_sha256"`
	Content        string    `json:"content"`
	ContentOmitted bool      `json:"content_omitted"`
	Error          string    `json:"error"`
}

// SitesResponse is the answer of GET /api/agent/sites.
type SitesResponse struct {
	ConfDir string      `json:"conf_dir"`
	Data    []SiteEntry `json:"data"`
}

// FileOp is one operation of a files/apply transaction. Only the fields the
// operation needs are sent.
type FileOp struct {
	Op      string `json:"op"`
	Path    string `json:"path,omitempty"`
	From    string `json:"from,omitempty"`
	To      string `json:"to,omitempty"`
	Target  string `json:"target,omitempty"`
	Content string `json:"content,omitempty"`
	Mode    *int   `json:"mode,omitempty"`
	IfMatch string `json:"if_match,omitempty"`
}

// ApplyRequest is the body of POST /api/agent/files/apply.
type ApplyRequest struct {
	Ops                       []FileOp `json:"ops"`
	Apply                     string   `json:"apply,omitempty"`
	AllowRestrictedDirectives bool     `json:"allow_restricted_directives,omitempty"`
}

// CommandResult is the outcome of the nginx test or reload an apply ran.
type CommandResult struct {
	Message string `json:"message"`
	Level   int    `json:"level"`
}

// AppliedOp is the result of one file operation.
type AppliedOp struct {
	Op     string `json:"op"`
	Path   string `json:"path"`
	Result string `json:"result"`
}

// ApplyResult is the answer of POST /api/agent/files/apply.
type ApplyResult struct {
	Changed bool           `json:"changed"`
	Ops     []AppliedOp    `json:"ops"`
	Test    *CommandResult `json:"test,omitempty"`
	Reload  *CommandResult `json:"reload,omitempty"`
}

// ProbeResult is the availability of one socket as measured from the node.
type ProbeResult struct {
	Online  bool    `json:"online"`
	Latency float64 `json:"latency"`
}

// Do performs one signed request against the agent and decodes a JSON answer
// into out. It maps transport failures and HTTP errors to an *Error whose
// Status the API layer can relay. body may be nil; out may be nil for calls
// that only care about the status.
func (c *Client) Do(ctx context.Context, method, path string, query url.Values, body any, out any) error {
	var payload []byte
	if body != nil {
		var err error
		payload, err = json.Marshal(body)
		if err != nil {
			return fmt.Errorf("encode the agent request: %w", err)
		}
	}
	var reader io.Reader
	if payload != nil {
		reader = bytes.NewReader(payload)
	}
	return c.do(ctx, method, path, query, reader, int64(len(payload)), out)
}

// do performs one signed request with an already encoded body of contentLength
// bytes; a nil body sends no body. Do uses it for a JSON payload it marshals,
// and RestoreNginx uses it to stream a body from a temporary file instead of
// materializing a restore of more than a hundred MiB in memory.
func (c *Client) do(ctx context.Context, method, path string, query url.Values, body io.Reader, contentLength int64, out any) error {
	if c == nil || c.node == nil {
		return &Error{Status: http.StatusBadGateway, Message: "the agent node is not available"}
	}

	target, err := c.node.GetUrl(path)
	if err != nil {
		return transportFailure(c.node, method, fmt.Errorf("node URL is invalid"))
	}

	// These requests are user operations dispatched to the selected agent, not
	// a node's replication fan-out, so they must not pass the replication loop
	// guard: a person may legitimately repeat the same write (enable/disable,
	// an identical save) more often than the guard's cycle threshold.
	client, err := nodeauth.NewUserHTTPClient(c.node, c.timeoutFor(method, path))
	if err != nil {
		return transportFailure(c.node, method, err)
	}

	request, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return transportFailure(c.node, method, err)
	}
	if query != nil {
		request.URL.RawQuery = query.Encode()
	}
	request.Header.Set("Accept", "application/json")
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
		// http.NewRequest only infers ContentLength for a few in-memory
		// readers. Signing stages and replaces the body, but a legacy node
		// reads it directly, so a file body must announce its size rather
		// than fall back to chunked encoding.
		request.ContentLength = contentLength
	}

	response, err := client.Do(request)
	if err != nil {
		return transportFailure(c.node, method, err)
	}
	defer response.Body.Close()

	responseBody, err := io.ReadAll(io.LimitReader(response.Body, maxResponseBody+1))
	if err != nil {
		return transportFailure(c.node, method, err)
	}
	if len(responseBody) > maxResponseBody {
		return &Error{
			Status:  http.StatusBadGateway,
			Message: fmt.Sprintf("agent node %s returned a response that is too large", nodeLabel(c.node)),
		}
	}

	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return responseFailure(c.node, response.StatusCode, responseBody)
	}
	if out == nil || len(responseBody) == 0 {
		return nil
	}
	if err := json.Unmarshal(responseBody, out); err != nil {
		return transportFailure(c.node, method, fmt.Errorf("invalid JSON answer: %w", err))
	}
	return nil
}

// timeoutFor picks the timeout of one agent operation.
func (c *Client) timeoutFor(method, path string) time.Duration {
	if path == restorePath {
		return clientRestoreTimeout
	}
	if path == probePath {
		return clientProbeTimeout
	}
	if isReadMethod(method) {
		return clientReadTimeout
	}
	return clientWriteTimeout
}

// Sites reads the site facts of the node. name restricts the answer to one
// site; withContent asks the agent to include the file contents within its
// size limits.
func (c *Client) Sites(ctx context.Context, name string, withContent bool) (*SitesResponse, error) {
	values := url.Values{}
	if name != "" {
		values.Set("name", name)
	}
	if withContent {
		values.Set("with_content", "1")
	}
	var response SitesResponse
	if err := c.Do(ctx, http.MethodGet, sitesPath, values, nil, &response); err != nil {
		return nil, err
	}
	return &response, nil
}

// ApplyFiles runs one file transaction on the node. The request is applied as a
// whole: it is tested and reloaded at most once, and rolled back on failure.
func (c *Client) ApplyFiles(ctx context.Context, req ApplyRequest) (*ApplyResult, error) {
	var response ApplyResult
	if err := c.Do(ctx, http.MethodPost, applyPath, nil, req, &response); err != nil {
		return nil, err
	}
	return &response, nil
}

// Probe measures the availability of sockets from the node. The controller
// cannot measure targets such as 127.0.0.1 or a Unix socket, so the node does
// it and the controller only assembles the answer.
func (c *Client) Probe(ctx context.Context, sockets []string) (map[string]ProbeResult, error) {
	if sockets == nil {
		sockets = []string{}
	}
	request := struct {
		Sockets []string `json:"sockets"`
	}{Sockets: sockets}
	var response struct {
		Results map[string]ProbeResult `json:"results"`
	}
	if err := c.Do(ctx, http.MethodPost, probePath, nil, request, &response); err != nil {
		return nil, err
	}
	if response.Results == nil {
		response.Results = map[string]ProbeResult{}
	}
	return response.Results, nil
}

// ReadFile reads one file below the node's conf directory through the config
// API. It returns the content and the SHA-256 of exactly that content, which is
// the value the agent also reports as content_sha256.
func (c *Client) ReadFile(ctx context.Context, relPath string) (content string, sha256 string, err error) {
	values := url.Values{}
	values.Set("path", relPath)
	var response struct {
		Content string `json:"content"`
	}
	if err = c.Do(ctx, http.MethodGet, configPath, values, nil, &response); err != nil {
		return "", "", err
	}
	sum := cryptosha256.Sum256([]byte(response.Content))
	return response.Content, hex.EncodeToString(sum[:]), nil
}
