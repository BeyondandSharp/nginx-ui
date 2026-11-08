package testmessage

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/cache"
	internalmcp "github.com/0xJacky/Nginx-UI/internal/mcp"
	"github.com/0xJacky/Nginx-UI/internal/nodeauth"
	"github.com/0xJacky/Nginx-UI/internal/notification"
	internaluser "github.com/0xJacky/Nginx-UI/internal/user"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

const testNotifierType = "security-test"

func newTestMessageRouter(
	serviceToken *internalmcp.ServiceTokenPrincipal,
	nodePrincipal *nodeauth.Principal,
	user *model.User,
) *gin.Engine {
	router := gin.New()
	router.Use(func(c *gin.Context) {
		if serviceToken != nil {
			c.Set(internalmcp.ServiceTokenPrincipalKey, serviceToken)
		}
		if nodePrincipal != nil {
			c.Set(nodeauth.GinPrincipalKey, nodePrincipal)
		}
		if user != nil {
			c.Set("user", user)
		}
		c.Next()
	})
	InitRouter(router.Group("/"))
	return router
}

func testMessageRequest(router http.Handler, secureSessionID string) *httptest.ResponseRecorder {
	body := `{"type":"` + testNotifierType + `","language":"en","config":{"url":"https://example.com"}}`
	req := httptest.NewRequest(http.MethodPost, "/external_notifies/test", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	if secureSessionID != "" {
		req.Header.Set("X-Secure-Session-ID", secureSessionID)
	}
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, req)
	return recorder
}

func TestTestMessageRequiresInteractiveSecureSession(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cache.InitInMemoryCache()
	t.Cleanup(cache.Shutdown)

	notification.RegisterExternalNotifier(testNotifierType, func(
		_ context.Context,
		_ *model.ExternalNotify,
		_ *notification.ExternalMessage,
	) error {
		return nil
	})

	otpUser := &model.User{
		Model:     model.Model{ID: 101},
		Name:      "otp-admin",
		Status:    true,
		OTPSecret: []byte("enabled"),
	}

	recorder := testMessageRequest(newTestMessageRouter(nil, nil, otpUser), "")
	require.Equal(t, http.StatusUnauthorized, recorder.Code)

	secureSessionID := internaluser.SetSecureSessionID(otpUser.ID)
	recorder = testMessageRequest(newTestMessageRouter(nil, nil, otpUser), secureSessionID)
	require.Equal(t, http.StatusOK, recorder.Code)

	serviceToken := &internalmcp.ServiceTokenPrincipal{
		PublicID: "security-test-token",
		Scopes:   []string{model.APITokenScopeWrite},
	}
	recorder = testMessageRequest(newTestMessageRouter(serviceToken, nil, nil), "")
	require.Equal(t, http.StatusForbidden, recorder.Code)

	nodePrincipal := &nodeauth.Principal{AuthMethod: model.NodeAuthMethodPaired}
	recorder = testMessageRequest(newTestMessageRouter(nil, nodePrincipal, nil), "")
	require.Equal(t, http.StatusForbidden, recorder.Code)
}
