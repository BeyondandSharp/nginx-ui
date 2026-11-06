package dns

import (
	"net/http"

	"github.com/0xJacky/Nginx-UI/internal/agentmodules"
	"github.com/0xJacky/Nginx-UI/internal/nodecontext"
	"github.com/gin-gonic/gin"
)

type challengeRequest struct {
	Domain      string         `json:"domain" binding:"required"`
	Token       string         `json:"token,omitempty"`
	KeyAuth     string         `json:"key_auth,omitempty"`
	Name        string         `json:"name,omitempty"`
	Expected    string         `json:"expected,omitempty"`
	DNSProvider string         `json:"dns_provider,omitempty"`
	DNSEnv      map[string]any `json:"dns_env,omitempty"`
}

func runtimeDNSAction(c *gin.Context, action string) {
	node, ok := nodecontext.Node(c)
	if !ok {
		c.JSON(http.StatusBadGateway, gin.H{"message": "runtime node context is missing"})
		return
	}
	client, err := nodecontext.Agent(c)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
		return
	}
	if _, err := agentmodules.EnsureDNS(c.Request.Context(), node, client); err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
		return
	}
	var request challengeRequest
	if err := c.ShouldBindJSON(&request); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	params := map[string]any{
		"domain": request.Domain, "token": request.Token, "key_auth": request.KeyAuth,
		"name": request.Name, "expected": request.Expected,
		"dns_provider": request.DNSProvider, "dns_env": request.DNSEnv,
	}
	result, err := agentmodules.RunDNSAction(c.Request.Context(), client, action, params)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
		return
	}
	c.Data(http.StatusOK, "application/json; charset=utf-8", result)
}

func PresentDNSChallenge(c *gin.Context) {
	runtimeDNSAction(c, "dns.present")
}

func CleanupDNSChallenge(c *gin.Context) {
	runtimeDNSAction(c, "dns.cleanup")
}

func CheckDNSChallenge(c *gin.Context) {
	runtimeDNSAction(c, "dns.check_txt")
}
