package cert

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/0xJacky/Nginx-UI/internal/helper"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/settings"
	"github.com/uozi-tech/cosy"
)

// certSyncPathsEndpoint asks a node where it keeps the certificate files of
// one of its configurations.
const certSyncPathsEndpoint = "/api/cert_sync/paths"

// ResolveNodeCertificatePayload returns a copy of payload whose certificate and
// key paths are the ones node reports for the certificate. The client must
// already carry the node authentication and its base URL must be node.URL; the
// cluster sync passes the signed client it already configured for the node. A
// node without the paths endpoint keeps the paths in payload.
func ResolveNodeCertificatePayload(ctx context.Context, client *http.Client, node *model.Node, payload *SyncCertificatePayload) (*SyncCertificatePayload, error) {
	if payload == nil {
		return nil, errors.New("the certificate payload is not available")
	}
	certModel := &model.Cert{
		Name:                  payload.Name,
		Domains:               payload.Domains,
		KeyType:               payload.KeyType,
		SSLCertificatePath:    payload.SSLCertificatePath,
		SSLCertificateKeyPath: payload.SSLCertificateKeyPath,
	}
	certPath, keyPath, err := lookupNodeCertificatePaths(ctx, client, node, certModel,
		payload.SSLCertificatePath, payload.SSLCertificateKeyPath)
	if err != nil {
		return nil, err
	}
	resolved := *payload
	resolved.SSLCertificatePath = certPath
	resolved.SSLCertificateKeyPath = keyPath
	return &resolved, nil
}

// nodeCertPathsError is a failed lookup of the certificate paths of a node. It
// keeps the status and the answer of the node so each caller can map the
// failure to its own error contract: the automatic push logs it, the manual
// resync reports an AgentRequestError and the removal keeps the nodeRequest
// errors.
type nodeCertPathsError struct {
	status    int
	transport bool
	malformed bool
	message   string
	body      []byte
	err       error
}

func (e *nodeCertPathsError) Error() string {
	if e == nil {
		return "<nil>"
	}
	if e.status != 0 {
		if e.message != "" {
			return fmt.Sprintf("node answered %d: %s", e.status, e.message)
		}
		return fmt.Sprintf("node answered %d", e.status)
	}
	if e.message != "" {
		return e.message
	}
	if e.err != nil {
		return e.err.Error()
	}
	return "failed to resolve the certificate paths of the node"
}

// Unwrap exposes the underlying cause to errors.Is/errors.As.
func (e *nodeCertPathsError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.err
}

// certificatePathsLookupRequired reports whether a certificate carries enough
// identity for the node to locate its own files: a key type, domains, a
// configuration file or a controller path under the Nginx conf dir. A bare
// record outside that directory predates the node path lookup and keeps the
// controller paths it always used.
func certificatePathsLookupRequired(certModel *model.Cert) bool {
	if certModel == nil {
		return false
	}
	if certModel.KeyType != "" || len(certModel.Domains) > 0 || certModel.Filename != "" {
		return true
	}
	confDir := settings.NginxSettings.ConfigDir
	if confDir == "" {
		return false
	}
	return (certModel.SSLCertificatePath != "" &&
		helper.IsUnderDirectory(certModel.SSLCertificatePath, confDir)) ||
		(certModel.SSLCertificateKeyPath != "" &&
			helper.IsUnderDirectory(certModel.SSLCertificateKeyPath, confDir))
}

// certPathsEndpointUnsupported reports whether a status means the node does
// not serve the paths endpoint: an older agent or a legacy protocol-1 node.
func certPathsEndpointUnsupported(status int) bool {
	switch status {
	case http.StatusNotFound, http.StatusMethodNotAllowed,
		http.StatusNotAcceptable, http.StatusNotImplemented:
		return true
	}
	return false
}

// lookupNodeCertificatePaths asks node where it keeps the certificate of
// certModel. The request is signed by client, which the caller builds with the
// node authentication package. A node that does not serve the paths endpoint
// keeps the fallback paths the caller passes, which are the paths the
// controller sent before. Every other failure, including a transport failure,
// is returned as a *nodeCertPathsError so it is never mistaken for a node that
// needs the controller paths.
func lookupNodeCertificatePaths(ctx context.Context, client *http.Client, node *model.Node, certModel *model.Cert, fallbackCertPath, fallbackKeyPath string) (certPath, keyPath string, err error) {
	target, err := node.GetUrl(certSyncPathsEndpoint)
	if err != nil {
		return "", "", &nodeCertPathsError{message: "the node URL is invalid", err: err}
	}
	body, err := json.Marshal(SyncPathsRequest{
		Name:       certModel.Name,
		ServerName: certModel.Domains,
		KeyType:    helper.GetKeyType(certModel.KeyType),
	})
	if err != nil {
		return "", "", &nodeCertPathsError{message: "failed to encode the certificate paths request", err: err}
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		return "", "", &nodeCertPathsError{message: "failed to build the certificate paths request", err: err}
	}
	request.Header.Set("Content-Type", "application/json")

	response, err := client.Do(request)
	if err != nil {
		return "", "", &nodeCertPathsError{transport: true, err: err}
	}
	defer response.Body.Close()

	answer, err := io.ReadAll(io.LimitReader(response.Body, certSyncMaxResponse+1))
	if err != nil {
		return "", "", &nodeCertPathsError{transport: true, err: err}
	}
	if len(answer) > certSyncMaxResponse {
		return "", "", &nodeCertPathsError{
			malformed: true,
			message:   "the node returned a response that is too large",
		}
	}
	if certPathsEndpointUnsupported(response.StatusCode) {
		return fallbackCertPath, fallbackKeyPath, nil
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return "", "", &nodeCertPathsError{
			status:  response.StatusCode,
			message: certPathsResponseMessage(answer),
			body:    answer,
		}
	}

	var paths SyncPaths
	if err = json.Unmarshal(answer, &paths); err != nil {
		return "", "", &nodeCertPathsError{
			malformed: true,
			message:   "the node returned invalid certificate paths",
			body:      answer,
			err:       err,
		}
	}
	if paths.SSLCertificatePath == "" || paths.SSLCertificateKeyPath == "" {
		return "", "", &nodeCertPathsError{
			malformed: true,
			message:   "the node returned incomplete certificate paths",
			body:      answer,
		}
	}
	return paths.SSLCertificatePath, paths.SSLCertificateKeyPath, nil
}

// certPathsResponseMessage extracts the message of a failed answer of the
// paths endpoint.
func certPathsResponseMessage(body []byte) string {
	var payload struct {
		Message string `json:"message"`
	}
	if len(body) > 0 && json.Unmarshal(body, &payload) == nil && strings.TrimSpace(payload.Message) != "" {
		return strings.TrimSpace(payload.Message)
	}
	return strings.TrimSpace(string(body))
}

// nodePathsAgentError maps a failed paths lookup to the AgentRequestError
// contract of the manual resync.
func nodePathsAgentError(node *model.Node, err error) error {
	var pathsErr *nodeCertPathsError
	if !errors.As(err, &pathsErr) {
		return err
	}
	if pathsErr.transport {
		return &AgentRequestError{
			Status:    http.StatusGatewayTimeout,
			Message:   fmt.Sprintf("agent node %s did not answer; the outcome is unknown", nodeLabel(node)),
			Transport: true,
			Err:       pathsErr.err,
		}
	}
	if pathsErr.malformed {
		return &AgentRequestError{
			Status:  http.StatusBadGateway,
			Message: fmt.Sprintf("agent node %s returned invalid certificate paths", nodeLabel(node)),
			Err:     pathsErr.err,
		}
	}
	if pathsErr.status != 0 {
		return agentResponseError(node, pathsErr.status, pathsErr.body)
	}
	message := pathsErr.message
	if message == "" {
		message = "failed to prepare the certificate paths request"
	}
	return &AgentRequestError{
		Status:    http.StatusGatewayTimeout,
		Message:   message,
		Transport: true,
		Err:       pathsErr.err,
	}
}

// nodePathsRequestError maps a failed paths lookup to the error contract of
// nodeRequest used by the removal and the delegated helpers.
func nodePathsRequestError(node *model.Node, err error) error {
	var pathsErr *nodeCertPathsError
	if !errors.As(err, &pathsErr) {
		return err
	}
	if pathsErr.transport {
		cause := pathsErr.err
		if cause == nil {
			cause = pathsErr
		}
		return cosy.WrapErrorWithParams(ErrNodeUnreachable, node.Name, cause.Error())
	}
	if pathsErr.malformed {
		return cosy.WrapErrorWithParams(ErrNodeCannotReceiveCertificates, node.Name)
	}
	if pathsErr.status != 0 {
		message := pathsErr.message
		if message == "" {
			message = http.StatusText(pathsErr.status)
		}
		status := fmt.Sprintf("%d %s", pathsErr.status, http.StatusText(pathsErr.status))
		return cosy.WrapErrorWithParams(ErrNodeRequestFailed, node.Name, status, message)
	}
	if pathsErr.err != nil {
		return pathsErr.err
	}
	return pathsErr
}
