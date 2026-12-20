package agentnode

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"

	"github.com/0xJacky/Nginx-UI/api/cert_deploy"
	"github.com/0xJacky/Nginx-UI/api/certificate"
	pluginapi "github.com/0xJacky/Nginx-UI/api/plugin"
	"github.com/0xJacky/Nginx-UI/internal/agentnode"
	"github.com/0xJacky/Nginx-UI/internal/middleware"
	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/uozi-tech/cosy/logger"
)

// A standalone agent node has no certificate database, no ACME client and no
// DNS credential store: the controller is the only certificate authority. Every
// certificate page request is therefore answered by the controller itself
// instead of being proxied. The only flow that reaches the node is the existing
// cert_sync push, which the controller performs server-side with its own node
// credential.
//
// Routes that keep using the agent primitives are deliberately not registered
// here: POST /api/cert_sync/paths (the agent computes the paths with its own
// conf_dir) and PUT/DELETE /api/cert_sync (the controller calls them directly;
// a browser must keep the original semantics).

// certCapability is the UI capability the certificate page requires. It is
// recorded for the route-coverage test; dispatch itself is decided by the
// standalone-agent classification.
const certCapability = agentnode.UICapAcme

// maxCertPayloadBody bounds the request body the sync_node_ids injection
// rewrites. Certificate payloads carry PEM text but never exceed a few
// kilobytes; the limit only protects against an unexpected large upload.
const maxCertPayloadBody = 16 << 20

func registerCertRoutes() {
	register := func(method, route string, handler gin.HandlerFunc) {
		agentnode.Register(method, route, certCapability, handler)
	}

	// Certificate records, their files and the renewal switch.
	register(http.MethodGet, "/api/certs", certificate.GetCertList)
	register(http.MethodGet, "/api/certs/:id", certificate.GetCert)
	register(http.MethodPost, "/api/certs", handleCertCreate)
	register(http.MethodPost, "/api/certs/:id", certificate.ModifyCert)
	register(http.MethodDelete, "/api/certs/:id", certificate.RemoveCert)
	register(http.MethodPost, "/api/certs/:id/auto_renewal", certificate.SetCertAutoRenewal)
	register(http.MethodPost, "/api/certs/:id/download", certificate.DownloadCert)
	register(http.MethodPost, "/api/cert_recommendation", certificate.RecommendCert)
	register(http.MethodPost, "/api/cert_import", certificate.ImportExistingCert)
	// Discovery scans the ssl directory of this controller, which says nothing
	// about the certificates of the node; the UI hides the button and the
	// answer explains why instead of returning 404.
	register(http.MethodPost, "/api/cert_discover_new", handleCertDiscover)
	register(http.MethodPost, "/api/cert_parse_archive", certificate.ParseCertificateArchive)
	register(http.MethodPost, "/api/self_signed_cert", handleSelfSignedCreate)
	register(http.MethodPost, "/api/self_signed_cert/:id", certificate.ModifySelfSignedCert)

	// DNS providers and credentials are controller plugins and controller
	// records; the agent has neither.
	register(http.MethodGet, "/api/certificate/dns_providers", certificate.GetDNSProvidersList)
	register(http.MethodGet, "/api/certificate/dns_provider/:code", certificate.GetDNSProvider)
	register(http.MethodGet, "/api/certificate/challenge_methods", certificate.GetChallengeMethods)
	register(http.MethodGet, "/api/dns_credentials", certificate.GetDnsCredentialList)
	register(http.MethodGet, "/api/dns_credentials/:id", certificate.GetDnsCredential)
	register(http.MethodPost, "/api/dns_credentials", certificate.AddDnsCredential)
	register(http.MethodPost, "/api/dns_credentials/:id", certificate.EditDnsCredential)
	register(http.MethodDelete, "/api/dns_credentials/:id", certificate.DeleteDnsCredential)

	// ACME users register with a real CA from this controller.
	register(http.MethodGet, "/api/acme_users", certificate.GetAcmeUserList)
	register(http.MethodGet, "/api/acme_users/:id", certificate.GetAcmeUser)
	register(http.MethodPost, "/api/acme_users", certificate.CreateAcmeUser)
	register(http.MethodPost, "/api/acme_users/:id", certificate.ModifyAcmeUser)
	register(http.MethodDelete, "/api/acme_users/:id", certificate.DestroyAcmeUser)
	register(http.MethodPatch, "/api/acme_users/:id", certificate.RecoverAcmeUser)
	register(http.MethodPost, "/api/acme_users/:id/register", certificate.RegisterAcmeUser)

	// Deployment targets are controller plugins pushing the controller copy.
	register(http.MethodGet, "/api/cert_deploy_targets", cert_deploy.GetDeployTargetList)
	register(http.MethodGet, "/api/cert_deploy_targets/:id", cert_deploy.GetDeployTarget)
	register(http.MethodPost, "/api/cert_deploy_targets", cert_deploy.CreateDeployTarget)
	register(http.MethodPost, "/api/cert_deploy_targets/:id", cert_deploy.ModifyDeployTarget)
	register(http.MethodDelete, "/api/cert_deploy_targets/:id", cert_deploy.DestroyDeployTarget)
	register(http.MethodPatch, "/api/cert_deploy_targets/:id", cert_deploy.RecoverDeployTarget)
	register(http.MethodGet, "/api/cert_deploy_targets/kinds", cert_deploy.ListKinds)
	register(http.MethodGet, "/api/cert_deploy_targets/:id/deployments", cert_deploy.ListDeployments)
	register(http.MethodGet, "/api/certs/:id/deploy_targets", cert_deploy.ListCertificateTargets)
	register(http.MethodPost, "/api/cert_deploy_targets/test", cert_deploy.TestTarget)
	register(http.MethodPost, "/api/cert_deploy_targets/:id/deploy", cert_deploy.DeployTarget)
	register(http.MethodPost, "/api/certs/:id/deploy", cert_deploy.DeployCertificate)

	// WebSocket routes. Revocation needs the ACME account of this controller;
	// issuing on the node itself is not supported by a standalone agent, so the
	// old endpoint answers with an explicit error frame instead of 404.
	register(http.MethodGet, "/api/certs/:id/revoke", certificate.RevokeCert)
	register(http.MethodGet, "/api/domain/:name/cert", handleDomainIssue)

	// The certificate form asks which DNS-01 providers the installation has.
	// The question is about this controller (which issues the certificate), not
	// about the node, so the plugin list is answered here instead of being
	// forwarded to an agent that has no plugin runtime. A full instance and a
	// legacy agent keep the proxied plugin list.
	agentnode.Register(http.MethodGet, "/api/plugins", "", pluginapi.GetPluginList)
	// The plugin loader asks for the browser bundles of the enabled plugins on
	// every page load. Those bundles belong to this controller as well, so a
	// standalone agent selection must not send the request to the agent (which
	// has no plugins and would answer 404).
	agentnode.Register(http.MethodGet, "/api/plugins/webapp", "", pluginapi.GetWebappEntries)
}

// handleCertCreate adds the selected node to sync_node_ids when the caller did
// not pick a target, then runs the original handler. A certificate created from
// the certificate page of a standalone agent is meant for that node.
func handleCertCreate(c *gin.Context) {
	injectSelectedSyncNode(c)
	certificate.AddCert(c)
}

// handleSelfSignedCreate applies the same default to a self-signed certificate.
func handleSelfSignedCreate(c *gin.Context) {
	injectSelectedSyncNode(c)
	certificate.GenerateSelfSignedCert(c)
}

// injectSelectedSyncNode rewrites the request body so an empty sync_node_ids
// carries the selected node. The body is restored before the original handler
// reads it, and the rewrite is skipped for anything that is not the expected
// JSON object.
func injectSelectedSyncNode(c *gin.Context) {
	nodeID := agentnode.SelectedNodeID(c)
	if nodeID == 0 || c.Request == nil || c.Request.Body == nil {
		return
	}

	original, err := io.ReadAll(io.LimitReader(c.Request.Body, maxCertPayloadBody+1))
	if err != nil {
		return
	}
	// Whatever happens below, the original handler must see the full body.
	c.Request.Body = io.NopCloser(bytes.NewReader(original))
	if len(original) == 0 || len(original) > maxCertPayloadBody {
		return
	}

	var payload map[string]json.RawMessage
	if err := json.Unmarshal(original, &payload); err != nil || payload == nil {
		return
	}
	if raw, ok := payload["sync_node_ids"]; ok {
		var ids []uint64
		if err := json.Unmarshal(raw, &ids); err == nil && len(ids) > 0 {
			return
		}
	}

	encoded, err := json.Marshal([]uint64{nodeID})
	if err != nil {
		return
	}
	payload["sync_node_ids"] = encoded
	updated, err := json.Marshal(payload)
	if err != nil {
		return
	}
	c.Request.Body = io.NopCloser(bytes.NewReader(updated))
	c.Request.ContentLength = int64(len(updated))
}

// handleCertDiscover refuses certificate discovery explicitly: scanning the
// controller ssl directory would report certificates that are unrelated to the
// selected node. The UI hides the action; this keeps older clients honest.
func handleCertDiscover(c *gin.Context) {
	c.AbortWithStatusJSON(http.StatusNotImplemented, gin.H{
		"message": "a standalone agent node does not support certificate discovery; import the certificate on this controller instead",
	})
}

// handleDomainIssue answers the node-side issuance endpoint with an explicit
// error frame. A standalone agent runs no ACME client, so the certificate must
// be issued by this controller with DNS-01 and then pushed to the node.
func handleDomainIssue(c *gin.Context) {
	upgrader := websocket.Upgrader{CheckOrigin: middleware.CheckWebSocketOrigin}
	ws, err := upgrader.Upgrade(c.Writer, c.Request, nil)
	if err != nil {
		logger.Error(err)
		return
	}
	defer ws.Close()

	_ = ws.WriteJSON(gin.H{
		"status":  "error",
		"message": "a standalone agent node cannot issue a certificate itself; issue it on the controller with DNS-01 (verify on the main node) instead",
	})
}
