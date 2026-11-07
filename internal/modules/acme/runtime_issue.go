package acme

import (
	"context"
	"fmt"

	"github.com/0xJacky/Nginx-UI/internal/cert"
	"github.com/0xJacky/Nginx-UI/internal/nodecontext"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/gin-gonic/gin"
)

// issueRuntimeCertificate runs issuance on the selected runtime node. The
// request-scoped wrapper resolves the node and client; the issue flow itself
// lives in internal/cert so auto-renew can dispatch to the same node.
func issueRuntimeCertificate(ctx context.Context, c *gin.Context, name string, payload *cert.ConfigPayload, log *cert.Logger) (*model.Cert, error) {
	node, ok := nodecontext.Node(c)
	if !ok {
		return nil, fmt.Errorf("runtime node context is missing")
	}
	client, err := nodecontext.Agent(c)
	if err != nil {
		return nil, err
	}
	return cert.IssueOnNode(ctx, node, client, name, payload, log)
}
