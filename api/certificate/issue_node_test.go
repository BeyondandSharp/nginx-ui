package certificate

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/cert"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestCertificateIDInIssueResponse keeps the delegated issuance response
// honest: certificate_id is the record of this controller, which the HTTPS
// onboarding loads, and remote_certificate_id only confirms the node received
// the files. The node paths stay the node paths, since the site wizard writes
// ssl_certificate directives from them.
func TestCertificateIDInIssueResponse(t *testing.T) {
	original := issueForNode
	issueForNode = func(context.Context, uint64, string, *cert.ConfigPayload, *cert.Logger) (*cert.DelegatedIssue, error) {
		return &cert.DelegatedIssue{
			Cert: &model.Cert{
				Model:                       model.Model{ID: 42},
				RemoteSSLCertificatePath:    "/srv/nginx/ssl/example.com/fullchain.cer",
				RemoteSSLCertificateKeyPath: "/srv/nginx/ssl/example.com/private.key",
			},
			RemoteCertificateID: 7,
		}, nil
	}
	t.Cleanup(func() { issueForNode = original })

	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.GET("/nodes/:id/domain/:name/cert", IssueCertForNode)
	server := httptest.NewServer(router)
	t.Cleanup(server.Close)

	header := http.Header{"Origin": []string{server.URL}}
	ws, _, err := websocket.DefaultDialer.Dial(
		"ws"+strings.TrimPrefix(server.URL, "http")+"/nodes/9/domain/example.com/cert", header)
	require.NoError(t, err)
	t.Cleanup(func() { _ = ws.Close() })

	require.NoError(t, ws.WriteJSON(cert.ConfigPayload{
		ServerName:      []string{"example.com"},
		ChallengeMethod: cert.DNS01,
		KeyType:         "P256",
	}))

	var response IssueCertResponse
	require.NoError(t, ws.ReadJSON(&response))
	assert.Equal(t, Success, response.Status)
	assert.Equal(t, uint64(42), response.CertificateID, "the controller record id is reported")
	assert.Equal(t, uint64(7), response.RemoteCertificateID, "the node confirmation is kept")
	assert.Equal(t, "/srv/nginx/ssl/example.com/fullchain.cer", response.SSLCertificate)
	assert.Equal(t, "/srv/nginx/ssl/example.com/private.key", response.SSLCertificateKey)
}
