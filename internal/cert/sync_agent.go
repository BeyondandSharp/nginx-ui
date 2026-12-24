package cert

import (
	"bytes"
	"context"
	cryptosha256 "crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/helper"
	"github.com/0xJacky/Nginx-UI/internal/nginx"
	"github.com/0xJacky/Nginx-UI/internal/nodeauth"
	"github.com/0xJacky/Nginx-UI/internal/notification"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/query"
	"github.com/uozi-tech/cosy/logger"
	"golang.org/x/sync/singleflight"
)

// A standalone agent node cannot issue, renew or store certificates: the
// controller keeps the authority and pushes the files to the node through the
// existing cert_sync primitive. This file adds the controller-side pieces of
// that flow that must not live in the generic sync.go:
//
//   - a manual re-sync with a bounded timeout and a small retry budget, used by
//     the synchronization card of the certificate page;
//   - the removal of the files of a synchronized certificate from one node;
//   - the three-way status (controller copy, agent records, files on the node)
//     behind GET /api/agent/cert_sync/status.
//
// The automatic push of AddCert/ModifyCert/auto-renewal keeps using
// SyncToRemoteServer unchanged: adding a timeout there would change how the
// controller talks to every node type, including a full Nginx UI instance.

const (
	// certSyncEndpoint is the certificate sync primitive every node serves.
	certSyncEndpoint = "/api/cert_sync"
	// certSyncReadTimeout bounds the read of the node certificate records.
	certSyncReadTimeout = 10 * time.Second
	// certSyncMaxResponse caps one answer of the node.
	certSyncMaxResponse = 8 << 20
	// certSyncHashBuffer is the streaming digest buffer of the controller copy
	// of a certificate.
	certSyncHashBuffer = 32 << 10
)

// Certificate synchronization states reported by GET /api/agent/cert_sync/status.
const (
	// CertSyncStateSynced means the controller copy and the node files carry
	// the same bytes.
	CertSyncStateSynced = "synced"
	// CertSyncStateDrift means both sides have the files but they differ.
	CertSyncStateDrift = "drift"
	// CertSyncStateMissing means the controller copy, the node record or the
	// node file is missing.
	CertSyncStateMissing = "missing"
	// CertSyncStateUnmanaged means the node holds the certificate but the
	// controller does not manage it for that node.
	CertSyncStateUnmanaged = "unmanaged"
	// CertSyncStateOffline means the node could not be asked at all.
	CertSyncStateOffline = "offline"
)

// Push and retry policy of a manual certificate re-sync. They are variables so
// tests can shorten the delays instead of sleeping through them.
var (
	certSyncPushTimeout = 60 * time.Second
	certSyncRetryDelays = []time.Duration{2 * time.Second, 10 * time.Second, 30 * time.Second}
	certSyncSleep       = sleepWithContext
	certSyncPushGroup   singleflight.Group
)

// AgentRequestError is a failed request to a node whose status the caller can
// relay. Status is the HTTP status the controller should answer; Message is
// safe to show to the user.
type AgentRequestError struct {
	Status  int
	Message string
	// Transport reports that the node answered nothing, so a write may or may
	// not have been applied.
	Transport bool
	Err       error
}

func (e *AgentRequestError) Error() string {
	if e == nil {
		return "<nil>"
	}
	if e.Err != nil {
		return fmt.Sprintf("agent request failed: %s: %v", e.Message, e.Err)
	}
	return "agent request failed: " + e.Message
}

// Unwrap exposes the underlying cause to errors.Is/errors.As.
func (e *AgentRequestError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// AgentCertRecord is one read-only certificate record returned by the agent's
// GET /api/cert_sync. It carries paths, metadata and digests but never
// certificate or private key material.
type AgentCertRecord struct {
	ID                    uint64 `json:"id"`
	Name                  string `json:"name"`
	KeyType               string `json:"key_type"`
	SSLCertificatePath    string `json:"ssl_certificate_path"`
	SSLCertificateKeyPath string `json:"ssl_certificate_key_path"`
	CertSHA256            string `json:"cert_sha256"`
	KeySHA256             string `json:"key_sha256"`
	CertSize              int64  `json:"cert_size"`
	KeySize               int64  `json:"key_size"`
	CertMTime             int64  `json:"cert_mtime"`
	KeyMTime              int64  `json:"key_mtime"`
	CertExists            bool   `json:"cert_exists"`
	KeyExists             bool   `json:"key_exists"`
}

// AgentCertRecords is the answer of GET /api/cert_sync.
type AgentCertRecords struct {
	Records   []AgentCertRecord `json:"records"`
	Truncated bool              `json:"truncated,omitempty"`
}

// CertSyncControllerSide describes the controller copy of a certificate.
type CertSyncControllerSide struct {
	CertPath   string `json:"cert_path"`
	KeyPath    string `json:"key_path"`
	CertSHA256 string `json:"cert_sha256"`
	KeySHA256  string `json:"key_sha256"`
}

// CertSyncAgentSide describes the record and files the agent reports for a
// certificate. RecordID is the agent's own record id, not the controller's.
type CertSyncAgentSide struct {
	RecordID              uint64 `json:"record_id"`
	Name                  string `json:"name"`
	KeyType               string `json:"key_type"`
	SSLCertificatePath    string `json:"ssl_certificate_path"`
	SSLCertificateKeyPath string `json:"ssl_certificate_key_path"`
	CertSHA256            string `json:"cert_sha256,omitempty"`
	KeySHA256             string `json:"key_sha256,omitempty"`
	CertMTime             int64  `json:"cert_mtime,omitempty"`
	KeyMTime              int64  `json:"key_mtime,omitempty"`
	CertExists            bool   `json:"cert_exists"`
	KeyExists             bool   `json:"key_exists"`
}

// CertSyncStatus is the answer of GET /api/agent/cert_sync/status. It names the
// state and everything a retry needs: both sides and their digests.
type CertSyncStatus struct {
	NodeID     uint64                  `json:"node_id"`
	CertID     uint64                  `json:"cert_id"`
	State      string                  `json:"state"`
	Message    string                  `json:"message,omitempty"`
	Controller *CertSyncControllerSide `json:"controller,omitempty"`
	Agent      *CertSyncAgentSide      `json:"agent,omitempty"`
	// UnmanagedCount is the number of records the node holds that the
	// controller does not manage. They never enter the list.
	UnmanagedCount int `json:"unmanaged_count,omitempty"`
}

// AgentCertificateRecords reads the certificate records of node. It is a plain
// read: the agent answers paths and digests only, never key material.
func AgentCertificateRecords(ctx context.Context, node *model.Node) (*AgentCertRecords, error) {
	if node == nil {
		return nil, &AgentRequestError{Status: http.StatusBadGateway, Message: "the agent node is not available"}
	}
	client, err := nodeauth.NewHTTPClient(node, certSyncReadTimeout)
	if err != nil {
		return nil, &AgentRequestError{Status: http.StatusBadGateway, Message: "failed to prepare the request to the node", Err: err}
	}
	target, err := node.GetUrl(certSyncEndpoint)
	if err != nil {
		return nil, &AgentRequestError{Status: http.StatusBadGateway, Message: "the node URL is invalid", Err: err}
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, &AgentRequestError{Status: http.StatusBadGateway, Message: "failed to build the request to the node", Err: err}
	}
	response, err := client.Do(request)
	if err != nil {
		return nil, &AgentRequestError{
			Status:    http.StatusBadGateway,
			Message:   fmt.Sprintf("agent node %s is unreachable", nodeLabel(node)),
			Transport: true,
			Err:       err,
		}
	}
	defer response.Body.Close()

	body, err := io.ReadAll(io.LimitReader(response.Body, certSyncMaxResponse+1))
	if err != nil {
		return nil, &AgentRequestError{
			Status:    http.StatusBadGateway,
			Message:   fmt.Sprintf("failed to read the answer of agent node %s", nodeLabel(node)),
			Transport: true,
			Err:       err,
		}
	}
	if len(body) > certSyncMaxResponse {
		return nil, &AgentRequestError{
			Status:  http.StatusBadGateway,
			Message: fmt.Sprintf("agent node %s returned a response that is too large", nodeLabel(node)),
		}
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, agentResponseError(node, response.StatusCode, body)
	}

	var records AgentCertRecords
	if err = json.Unmarshal(body, &records); err != nil {
		return nil, &AgentRequestError{
			Status:    http.StatusBadGateway,
			Message:   fmt.Sprintf("agent node %s returned invalid certificate records", nodeLabel(node)),
			Transport: true,
			Err:       err,
		}
	}
	return &records, nil
}

// NodeCertificatePaths returns the paths a certificate has on a node. A
// delegated certificate lives in the controller certificate directory and is
// pushed to the paths of the node configuration; a synchronized one keeps the
// same path on both sides.
func NodeCertificatePaths(certModel *model.Cert) (certPath, keyPath string) {
	if certModel == nil {
		return "", ""
	}
	if certModel.IsDelegated() &&
		certModel.RemoteSSLCertificatePath != "" && certModel.RemoteSSLCertificateKeyPath != "" {
		return certModel.RemoteSSLCertificatePath, certModel.RemoteSSLCertificateKeyPath
	}
	return certModel.SSLCertificatePath, certModel.SSLCertificateKeyPath
}

// CertificateSyncStatus compares the controller copy of certModel with the
// record and files the node reports. An unreachable node is reported as
// CertSyncStateOffline with the transport error; the caller answers 503 with the
// returned status.
func CertificateSyncStatus(ctx context.Context, certModel *model.Cert, node *model.Node) (*CertSyncStatus, error) {
	if certModel == nil {
		return nil, errors.New("the certificate is not available")
	}
	if node == nil {
		return nil, errors.New("the node is not available")
	}

	records, err := AgentCertificateRecords(ctx, node)
	if err != nil {
		status := CertSyncStatusFor(certModel, node.ID, nil)
		status.State = CertSyncStateOffline
		status.Message = agentFailureMessage(node, err)
		return status, err
	}
	return CertSyncStatusFor(certModel, node.ID, records.Records), nil
}

// CertSyncStatusFor compares the controller copy of certModel with the records
// the node reported. It is pure: the transport is the caller's business.
func CertSyncStatusFor(certModel *model.Cert, nodeID uint64, records []AgentCertRecord) *CertSyncStatus {
	status := &CertSyncStatus{NodeID: nodeID, CertID: certModel.ID}
	status.Controller = &CertSyncControllerSide{
		CertPath: certModel.SSLCertificatePath,
		KeyPath:  certModel.SSLCertificateKeyPath,
	}
	certDigest, certExists := controllerFileDigest(certModel.SSLCertificatePath)
	keyDigest, keyExists := controllerFileDigest(certModel.SSLCertificateKeyPath)
	status.Controller.CertSHA256 = certDigest
	status.Controller.KeySHA256 = keyDigest

	agentCertPath, agentKeyPath := NodeCertificatePaths(certModel)
	if record := findAgentRecord(records, agentCertPath, agentKeyPath, certModel); record != nil {
		status.Agent = agentRecordStatus(record)
	}
	status.UnmanagedCount = unmanagedRecordCount(nodeID, records)

	if !SyncedToNode(certModel, nodeID) {
		status.State = CertSyncStateUnmanaged
		return status
	}

	switch {
	case !certExists || !keyExists:
		status.State = CertSyncStateMissing
	case status.Agent == nil || !status.Agent.CertExists || !status.Agent.KeyExists:
		status.State = CertSyncStateMissing
	case status.Agent.CertSHA256 == certDigest && status.Agent.KeySHA256 == keyDigest:
		status.State = CertSyncStateSynced
	default:
		status.State = CertSyncStateDrift
	}
	return status
}

// PushCertificateToNode re-sends the controller copy of certModel to node and
// returns the record id the node keeps it in. It is the manual retry path of
// the synchronization card: the push is bounded by certSyncPushTimeout and
// retried a few times, because an agent that is briefly unreachable must not
// make the user repeat the operation by hand.
func PushCertificateToNode(ctx context.Context, node *model.Node, certModel *model.Cert) (uint64, error) {
	if node == nil || certModel == nil {
		return 0, &AgentRequestError{Status: http.StatusBadGateway, Message: "the node or the certificate is not available"}
	}

	// One push per certificate and node: a double click must not race two
	// writes of the same pair.
	key := strconv.FormatUint(certModel.ID, 10) + "/" + strconv.FormatUint(node.ID, 10)
	result, err, _ := certSyncPushGroup.Do(key, func() (any, error) {
		return pushCertificateWithRetry(ctx, node, certModel)
	})
	remoteID, _ := result.(uint64)
	return remoteID, err
}

// pushCertificateWithRetry sends one certificate pair to the node and retries
// the failures that are worth retrying.
func pushCertificateWithRetry(ctx context.Context, node *model.Node, certModel *model.Cert) (uint64, error) {
	payload, err := syncPayloadForNode(ctx, node, certModel)
	if err != nil {
		var requestErr *AgentRequestError
		if errors.As(err, &requestErr) {
			return 0, err
		}
		return 0, &AgentRequestError{
			Status:  http.StatusConflict,
			Message: fmt.Sprintf("the controller does not hold the files of certificate %s", certificateLabel(certModel)),
			Err:     err,
		}
	}

	notificationPayload := &SyncNotificationPayload{
		CertName: certModel.Name,
		NodeName: node.Name,
	}
	var lastErr error
	for attempt := 0; attempt <= len(certSyncRetryDelays); attempt++ {
		if attempt > 0 {
			if waitErr := certSyncSleep(ctx, certSyncRetryDelays[attempt-1]); waitErr != nil {
				break
			}
		}
		var remoteID uint64
		remoteID, err = putCertificate(ctx, node, payload)
		if err == nil {
			notification.Success("Sync Certificate Success",
				"Sync Certificate %{cert_name} to %{node_name} successfully", notificationPayload)
			return remoteID, nil
		}
		lastErr = err
		if !retryableCertSyncFailure(err) {
			break
		}
		logger.Warnf("Pushing certificate %s to node %s failed (attempt %d): %v",
			certificateLabel(certModel), node.Name, attempt+1, err)
	}

	notification.Error("Sync Certificate Error",
		"Sync Certificate %{cert_name} to %{node_name} failed", notificationPayload)
	return 0, lastErr
}

// putCertificate sends one cert_sync payload to node and returns the record id
// the node answered.
func putCertificate(ctx context.Context, node *model.Node, payload *SyncCertificatePayload) (uint64, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return 0, fmt.Errorf("encode the certificate sync payload: %w", err)
	}

	// A manual resync is a request a person repeats on purpose, not a
	// certificate replication between nodes: the loop guard of the signed node
	// client would drop the same push after five attempts within a minute and
	// report a bogus timeout. The automatic push in sync.go keeps the guarded
	// client, because it does replicate certificates between nodes.
	client, err := nodeauth.NewUserHTTPClient(node, certSyncPushTimeout)
	if err != nil {
		return 0, &AgentRequestError{Status: http.StatusGatewayTimeout, Message: "failed to prepare the request to the node", Transport: true, Err: err}
	}
	target, err := node.GetUrl(certSyncEndpoint)
	if err != nil {
		return 0, &AgentRequestError{Status: http.StatusGatewayTimeout, Message: "the node URL is invalid", Transport: true, Err: err}
	}

	attemptCtx, cancel := context.WithTimeout(ctx, certSyncPushTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(attemptCtx, http.MethodPut, target, bytes.NewReader(body))
	if err != nil {
		return 0, &AgentRequestError{Status: http.StatusGatewayTimeout, Message: "failed to build the request to the node", Transport: true, Err: err}
	}
	request.Header.Set("Content-Type", "application/json")

	response, err := client.Do(request)
	if err != nil {
		return 0, &AgentRequestError{
			Status:    http.StatusGatewayTimeout,
			Message:   fmt.Sprintf("agent node %s did not answer; the outcome is unknown", nodeLabel(node)),
			Transport: true,
			Err:       err,
		}
	}
	defer response.Body.Close()

	responseBody, err := io.ReadAll(io.LimitReader(response.Body, certSyncMaxResponse))
	if err != nil {
		return 0, &AgentRequestError{
			Status:    http.StatusGatewayTimeout,
			Message:   fmt.Sprintf("agent node %s did not answer; the outcome is unknown", nodeLabel(node)),
			Transport: true,
			Err:       err,
		}
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return 0, agentResponseError(node, response.StatusCode, responseBody)
	}

	var reply struct {
		ID uint64 `json:"id"`
	}
	_ = json.Unmarshal(responseBody, &reply)
	return reply.ID, nil
}

// RemoveCertificateFromNode deletes the files of a synchronized certificate
// from node. It is used when the user asks to remove the node files together
// with the controller record; a node that still loads the files refuses and the
// caller must keep the record.
func RemoveCertificateFromNode(ctx context.Context, node *model.Node, certModel *model.Cert) error {
	if node == nil || certModel == nil {
		return errors.New("the node or the certificate is not available")
	}
	certPath, keyPath := NodeCertificatePaths(certModel)
	if !certModel.IsDelegated() && certificatePathsLookupRequired(certModel) {
		// The lookup is a read, so it must not consume the replication loop
		// budget of the delete that follows.
		client, err := nodeauth.NewUserHTTPClient(node, nodeRequestTimeout)
		if err != nil {
			return err
		}
		certPath, keyPath, err = lookupNodeCertificatePaths(ctx, client, node, certModel, certPath, keyPath)
		if err != nil {
			return nodePathsRequestError(node, err)
		}
	}
	return nodeRequest(ctx, node, http.MethodDelete, certSyncEndpoint, SyncPaths{
		SSLCertificatePath:    certPath,
		SSLCertificateKeyPath: keyPath,
	}, nil)
}

// syncPayloadForNode builds the cert_sync request body for one certificate. A
// delegated certificate travels to its remote paths and keeps the delegated
// marker without asking the node, so a node that keeps its own certificate
// records does not renew it. A synchronized certificate is sent to the paths
// its node reports, which are the controller paths when the node has no paths
// endpoint.
func syncPayloadForNode(ctx context.Context, node *model.Node, certModel *model.Cert) (*SyncCertificatePayload, error) {
	certPath, keyPath := NodeCertificatePaths(certModel)
	payload, err := newSyncPayload(certModel.Name, certModel.SSLCertificatePath, certModel.SSLCertificateKeyPath, certModel.GetKeyType())
	if err != nil {
		return nil, err
	}
	if !certModel.IsDelegated() && node != nil && certificatePathsLookupRequired(certModel) {
		lookupCtx, cancel := context.WithTimeout(ctx, certSyncPushTimeout)
		defer cancel()
		client, clientErr := nodeauth.NewUserHTTPClient(node, certSyncPushTimeout)
		if clientErr != nil {
			return nil, &AgentRequestError{
				Status:    http.StatusGatewayTimeout,
				Message:   "failed to prepare the request to the node",
				Transport: true,
				Err:       clientErr,
			}
		}
		certPath, keyPath, err = lookupNodeCertificatePaths(lookupCtx, client, node, certModel, certPath, keyPath)
		if err != nil {
			return nil, nodePathsAgentError(node, err)
		}
	}
	payload.SSLCertificatePath = certPath
	payload.SSLCertificateKeyPath = keyPath
	payload.Delegated = certModel.IsDelegated()
	return payload, nil
}

// findAgentRecord locates the agent record of a certificate. The path pair is
// the exact identity of the files; the name and key type are the fallback when
// the paths of the node changed since the last push.
func findAgentRecord(records []AgentCertRecord, certPath, keyPath string, certModel *model.Cert) *AgentCertRecord {
	for i := range records {
		if records[i].SSLCertificatePath == certPath && records[i].SSLCertificateKeyPath == keyPath {
			return &records[i]
		}
	}
	if certModel == nil {
		return nil
	}
	keyType := string(helper.GetKeyType(certModel.KeyType))
	for i := range records {
		if records[i].Name == certModel.Name && strings.EqualFold(records[i].KeyType, keyType) {
			return &records[i]
		}
	}
	return nil
}

// agentRecordStatus maps one agent record to the status view. The agent record
// id is renamed so it cannot be confused with the controller certificate id.
func agentRecordStatus(record *AgentCertRecord) *CertSyncAgentSide {
	return &CertSyncAgentSide{
		RecordID:              record.ID,
		Name:                  record.Name,
		KeyType:               record.KeyType,
		SSLCertificatePath:    record.SSLCertificatePath,
		SSLCertificateKeyPath: record.SSLCertificateKeyPath,
		CertSHA256:            record.CertSHA256,
		KeySHA256:             record.KeySHA256,
		CertMTime:             record.CertMTime,
		KeyMTime:              record.KeyMTime,
		CertExists:            record.CertExists,
		KeyExists:             record.KeyExists,
	}
}

// unmanagedRecordCount counts the node records that do not correspond to a
// certificate the controller manages for that node.
func unmanagedRecordCount(nodeID uint64, records []AgentCertRecord) int {
	if nodeID == 0 || len(records) == 0 {
		return 0
	}
	models, err := query.Cert.Find()
	if err != nil {
		logger.Warnf("Loading the certificates of node %d failed: %v", nodeID, err)
		return 0
	}
	managed := make(map[string]bool, len(models))
	for _, certModel := range models {
		if !SyncedToNode(certModel, nodeID) {
			continue
		}
		certPath, keyPath := NodeCertificatePaths(certModel)
		managed[recordKey(certPath, keyPath)] = true
	}
	count := 0
	for _, record := range records {
		if !managed[recordKey(record.SSLCertificatePath, record.SSLCertificateKeyPath)] {
			count++
		}
	}
	return count
}

func recordKey(certPath, keyPath string) string {
	return certPath + "\x00" + keyPath
}

// controllerFileDigest hashes the controller copy of a file. It streams the
// local file so a large pair never has to be buffered; a non-local Nginx target
// filesystem is read through the abstraction the file was written with.
func controllerFileDigest(path string) (digest string, exists bool) {
	if path == "" {
		return "", false
	}
	if file, err := os.Open(path); err == nil {
		defer file.Close()
		hasher := cryptosha256.New()
		if _, err = io.CopyBuffer(hasher, file, make([]byte, certSyncHashBuffer)); err != nil {
			return "", false
		}
		return hex.EncodeToString(hasher.Sum(nil)), true
	}
	content, err := nginx.ReadFile(path)
	if err != nil {
		return "", false
	}
	sum := cryptosha256.Sum256(content)
	return hex.EncodeToString(sum[:]), true
}

// agentResponseError relays an error answer of the node. The message of the
// node is preserved; only a rejected controller credential is rewritten,
// because a 401 says nothing about the caller's session.
func agentResponseError(node *model.Node, status int, body []byte) error {
	if status == http.StatusUnauthorized || status == http.StatusProxyAuthRequired {
		return &AgentRequestError{
			Status:  http.StatusBadGateway,
			Message: fmt.Sprintf("agent node %s rejected the controller credential", nodeLabel(node)),
			Err:     fmt.Errorf("agent returned HTTP %d", status),
		}
	}
	if status < 400 || status > 599 {
		return &AgentRequestError{
			Status:  http.StatusBadGateway,
			Message: fmt.Sprintf("agent node %s returned an unexpected response", nodeLabel(node)),
			Err:     fmt.Errorf("agent returned HTTP %d", status),
		}
	}

	message := ""
	if len(body) > 0 {
		var payload struct {
			Message string `json:"message"`
		}
		if json.Unmarshal(body, &payload) == nil {
			message = payload.Message
		}
	}
	if message == "" {
		message = http.StatusText(status)
	}
	return &AgentRequestError{Status: status, Message: message}
}

// agentFailureMessage describes why the node certificate records could not be
// read, without echoing the node credential or URL.
func agentFailureMessage(node *model.Node, err error) string {
	var requestErr *AgentRequestError
	if errors.As(err, &requestErr) && requestErr.Message != "" {
		return requestErr.Message
	}
	return fmt.Sprintf("agent node %s did not answer", nodeLabel(node))
}

// retryableCertSyncFailure tells a transient failure from a deterministic one.
// A transport failure has an unknown outcome: the write may or may not have
// been applied, so the idempotent upsert is safe to repeat. A node that already
// refused the pair (a failed Nginx test, invalid input) is not retried.
func retryableCertSyncFailure(err error) bool {
	var requestErr *AgentRequestError
	if !errors.As(err, &requestErr) {
		return false
	}
	if requestErr.Transport {
		return true
	}
	switch requestErr.Status {
	case http.StatusServiceUnavailable, http.StatusTooManyRequests, http.StatusRequestTimeout:
		return true
	}
	return false
}

// nodeLabel names a node in messages without echoing its URL or credential.
func nodeLabel(node *model.Node) string {
	if node == nil {
		return "unknown"
	}
	if node.Name != "" {
		return node.Name
	}
	return fmt.Sprintf("#%d", node.ID)
}

// sleepWithContext waits for d or until ctx is done.
func sleepWithContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// certificateLabel names a certificate in messages without echoing its key.
func certificateLabel(certModel *model.Cert) string {
	if certModel == nil {
		return "unknown"
	}
	if certModel.Name != "" {
		return certModel.Name
	}
	return strconv.FormatUint(certModel.ID, 10)
}
