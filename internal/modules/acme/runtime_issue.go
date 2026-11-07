package acme

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"

	"github.com/0xJacky/Nginx-UI/internal/cert"
	"github.com/0xJacky/Nginx-UI/internal/nodecontext"
	"github.com/0xJacky/Nginx-UI/internal/nodemodule"
	"github.com/0xJacky/Nginx-UI/internal/translation"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/settings"
	"github.com/gin-gonic/gin"
)

func issueRuntimeCertificate(ctx context.Context, c *gin.Context, name string, payload *cert.ConfigPayload, log *cert.Logger) (*model.Cert, error) {
	node, ok := nodecontext.Node(c)
	if !ok {
		return nil, fmt.Errorf("runtime node context is missing")
	}
	client, err := nodecontext.Agent(c)
	if err != nil {
		return nil, err
	}
	certModel, err := cert.PersistCertDraft(name, payload)
	if err != nil {
		return nil, err
	}
	// Record the origin: the material and challenge live on this node, so a
	// later renewal must be resolved against it rather than run locally.
	certModel.IssueNodeID = node.ID
	if err := model.UseDB().Model(certModel).Update("issue_node_id", node.ID).Error; err != nil {
		cert.MarkCertFailure(certModel.ID, cert.ShortError(err))
		return certModel, err
	}
	payload.CertID = certModel.ID
	payload.UseExistingCertificatePaths(certModel.SSLCertificatePath, certModel.SSLCertificateKeyPath)
	log.SetCertModel(certModel)
	if err := nodemodule.Ensure(ctx, node, client, "acme-node"); err != nil {
		cert.MarkCertFailure(certModel.ID, cert.ShortError(err))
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
		"domains": domainsOf(payload), "email": user.Email, "ca_dir": user.CADir,
		"account_key_pem": string(accountKey), "registration": string(registration),
		"challenge_method": payload.ChallengeMethod, "key_type": string(payload.GetKeyType()),
		"must_staple": payload.MustStaple, "enable_common_name": payload.EnableCommonName,
		"http_port": settings.CertSettings.HTTPChallengePort,
		"cert_path": payload.GetCertificatePath(), "key_path": payload.GetCertificateKeyPath(),
	}
	if payload.ChallengeMethod == cert.DNS01 {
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
		cert.MarkCertFailure(certModel.ID, cert.ShortError(err))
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
		err := fmt.Errorf("%s", result.Error)
		cert.MarkCertFailure(certModel.ID, cert.ShortError(err))
		return certModel, err
	}
	if result.CertPath == "" {
		result.CertPath = payload.GetCertificatePath()
	}
	if result.KeyPath == "" {
		result.KeyPath = payload.GetCertificateKeyPath()
	}
	cert.MarkCertSuccess(certModel.ID, result.CertPath, result.KeyPath, nil, payload.Profile)
	return certModel, nil
}

func domainsOf(payload *cert.ConfigPayload) []string {
	if len(payload.ServerName) > 0 {
		return payload.ServerName
	}
	return []string{payload.ConfigName}
}
