package cert

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/agentclient"
	"github.com/0xJacky/Nginx-UI/internal/nodemodule"
	"github.com/0xJacky/Nginx-UI/internal/translation"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/query"
	"github.com/0xJacky/Nginx-UI/settings"
	"gorm.io/gorm"
)

// nodeIssueTimeout bounds one issuance or inspection round trip to a node.
const nodeIssueTimeout = 10 * time.Minute

// IssueOnNode issues or renews a certificate on the runtime node that owns the
// material. The controller keeps the certificate record and node affinity; the
// node performs the ACME flow and writes the files.
func IssueOnNode(ctx context.Context, node *model.Node, client *agentclient.Client, name string, payload *ConfigPayload, log *Logger) (*model.Cert, error) {
	certModel, err := PersistCertDraft(name, payload)
	if err != nil {
		return nil, err
	}
	// Record the origin: the material and challenge live on this node, so a
	// later renewal must be resolved against it rather than run locally.
	certModel.IssueNodeID = node.ID
	if err := updateCertColumns(certModel.ID, func(stored *model.Cert) {
		stored.IssueNodeID = node.ID
	}, func(db *gorm.DB) error {
		return db.Model(certModel).Update("issue_node_id", node.ID).Error
	}); err != nil {
		MarkCertFailure(certModel.ID, ShortError(err))
		return certModel, err
	}
	payload.CertID = certModel.ID
	payload.UseExistingCertificatePaths(certModel.SSLCertificatePath, certModel.SSLCertificateKeyPath)
	log.SetCertModel(certModel)
	if err := nodemodule.Ensure(ctx, node, client, "acme-node"); err != nil {
		MarkCertFailure(certModel.ID, ShortError(err))
		return certModel, err
	}
	user, err := payload.GetACMEUser()
	if err != nil {
		return nil, err
	}
	signer := user.GetPrivateKey()
	keyDER, err := x509.MarshalPKCS8PrivateKey(signer)
	if err != nil {
		return nil, err
	}
	accountKey := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
	regBody, _ := json.Marshal(user.Registration.Body)
	var reg map[string]any
	_ = json.Unmarshal(regBody, &reg)
	reg["accountURL"] = user.Registration.URI
	registration, _ := json.Marshal(reg)

	params := map[string]any{
		"domains": nodeIssueDomains(payload), "email": user.Email, "ca_dir": user.CADir,
		"account_key_pem": string(accountKey), "registration": string(registration),
		"challenge_method": payload.ChallengeMethod, "key_type": string(payload.GetKeyType()),
		"must_staple": payload.MustStaple, "enable_common_name": payload.EnableCommonName,
		"http_port": settings.CertSettings.HTTPChallengePort,
		"cert_path": payload.GetCertificatePath(), "key_path": payload.GetCertificateKeyPath(),
	}
	if payload.ChallengeMethod == DNS01 {
		var credential model.DnsCredential
		if err := model.UseDB().Where("id = ?", payload.DNSCredentialID).First(&credential).Error; err != nil {
			return nil, err
		}
		params["dns_provider"] = credential.ProviderCode
		env := map[string]any{}
		if credential.Config != nil && credential.Config.Configuration != nil {
			for key, value := range credential.Config.Configuration.Credentials {
				env[key] = value
			}
			for key, value := range credential.Config.Configuration.Additional {
				env[key] = value
			}
		}
		params["dns_env"] = env
	}
	log.Info(translation.C("[Nginx UI] Issuing certificate through the runtime ACME module"))
	raw, err := nodemodule.RunWith(ctx, node, client, "acme-node", "acme.issue", params, nodemodule.Options{Sensitive: true})
	if err != nil {
		MarkCertFailure(certModel.ID, ShortError(err))
		return certModel, err
	}
	var result struct {
		OK       bool   `json:"ok"`
		Error    string `json:"error"`
		CertPath string `json:"cert_path"`
		KeyPath  string `json:"key_path"`
		CertURL  string `json:"cert_url"`
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		return nil, err
	}
	if !result.OK {
		err := errors.New(result.Error)
		MarkCertFailure(certModel.ID, ShortError(err))
		return certModel, err
	}
	if result.CertPath == "" {
		result.CertPath = payload.GetCertificatePath()
	}
	if result.KeyPath == "" {
		result.KeyPath = payload.GetCertificateKeyPath()
	}
	MarkCertSuccess(certModel.ID, result.CertPath, result.KeyPath, nil, payload.Profile)
	return certModel, nil
}

// nodeIssueDomains returns the identifiers an issuance request covers.
func nodeIssueDomains(payload *ConfigPayload) []string {
	if len(payload.ServerName) > 0 {
		return payload.ServerName
	}
	return []string{payload.ConfigName}
}

// NodeCertificate reads the certificate that the node owns. The leaf is needed
// on the controller for ARI scheduling; the private key never leaves the node.
// Older node modules do not return the PEM, so the validity window is used as a
// fallback and ARI is skipped.
func NodeCertificate(ctx context.Context, node *model.Node, client *agentclient.Client, certPath string) (*Info, *x509.Certificate, error) {
	if err := nodemodule.Ensure(ctx, node, client, "acme-node"); err != nil {
		return nil, nil, err
	}
	raw, err := nodemodule.RunWith(ctx, node, client, "acme-node", "acme.cert_info",
		map[string]any{"cert_path": certPath}, nodemodule.Options{})
	if err != nil {
		return nil, nil, err
	}
	return parseNodeCertificate(raw)
}

func parseNodeCertificate(raw []byte) (*Info, *x509.Certificate, error) {
	var result struct {
		OK        bool   `json:"ok"`
		Error     string `json:"error"`
		CertPEM   string `json:"cert_pem"`
		NotAfter  string `json:"not_after"`
		NotBefore string `json:"not_before"`
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		return nil, nil, err
	}
	if !result.OK {
		return nil, nil, errors.New(result.Error)
	}
	if result.CertPEM != "" {
		block, _ := pem.Decode([]byte(result.CertPEM))
		if block == nil {
			return nil, nil, errors.New("node certificate PEM is empty")
		}
		certificate, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return nil, nil, err
		}
		return certificateInfo(certificate), certificate, nil
	}
	notAfter, err := time.Parse(time.RFC3339, result.NotAfter)
	if err != nil {
		return nil, nil, fmt.Errorf("parse node certificate not_after: %w", err)
	}
	notBefore, err := time.Parse(time.RFC3339, result.NotBefore)
	if err != nil {
		return nil, nil, fmt.Errorf("parse node certificate not_before: %w", err)
	}
	return &Info{NotAfter: notAfter, NotBefore: notBefore}, nil, nil
}

// nodeRenewalDependencies are seams for the node renewal orchestration so it
// can be tested without a live node.
var nodeRenewalDependencies = struct {
	loadNode  func(id uint64) (*model.Node, error)
	newClient func(node *model.Node) (*agentclient.Client, error)
	certInfo  func(ctx context.Context, node *model.Node, client *agentclient.Client, certPath string) (*Info, *x509.Certificate, error)
	issue     func(ctx context.Context, node *model.Node, client *agentclient.Client, name string, payload *ConfigPayload, log *Logger) (*model.Cert, error)
}{
	loadNode: func(id uint64) (*model.Node, error) {
		n := query.Node
		return n.Where(n.ID.Eq(id)).First()
	},
	newClient: agentclient.New,
	certInfo:  NodeCertificate,
	issue:     IssueOnNode,
}

// renewNodeCertificate renews a node-issued certificate on its origin node. It
// returns false without an error when the certificate is not due yet.
func renewNodeCertificate(certModel *model.Cert, log *Logger) (bool, error) {
	node, err := nodeRenewalDependencies.loadNode(certModel.IssueNodeID)
	if err != nil {
		return false, fmt.Errorf("load issuing node %d: %w", certModel.IssueNodeID, err)
	}
	if !node.Enabled {
		return false, fmt.Errorf("issuing node %d is disabled", node.ID)
	}
	client, err := nodeRenewalDependencies.newClient(node)
	if err != nil {
		return false, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), nodeIssueTimeout)
	defer cancel()
	info, certificate, err := nodeRenewalDependencies.certInfo(ctx, node, client, certModel.SSLCertificatePath)
	if err != nil {
		return false, fmt.Errorf("read certificate on node %d: %w", node.ID, err)
	}
	now := time.Now()
	renewalThresholdDays := settings.CertSettings.GetCertRenewalInterval()
	scheduleDecision := getRenewalScheduleDecision(certModel, certificate, now)
	if scheduleDecision.UsesARI {
		if !scheduleDecision.Due {
			return false, nil
		}
	} else if !shouldRenewACMECertificate(info, now, renewalThresholdDays) {
		return false, nil
	}
	payload := newAutoRenewPayload(certModel, info, scheduleDecision.ReplacesCertID)
	payload.UseExistingCertificatePaths(certModel.SSLCertificatePath, certModel.SSLCertificateKeyPath)
	if _, err := nodeRenewalDependencies.issue(ctx, node, client, certModel.Filename, payload, log); err != nil {
		return false, err
	}
	syncRenewedNodeCertificate(ctx, certModel, node)
	return true, nil
}
