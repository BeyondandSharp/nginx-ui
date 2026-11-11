package sites

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/agentclient"
	internalmcp "github.com/0xJacky/Nginx-UI/internal/mcp"
	"github.com/0xJacky/Nginx-UI/internal/modules/nginxmanagement/siteimport"
	"github.com/0xJacky/Nginx-UI/internal/sitecheck"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/settings"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// navigationReaderFunc adapts a function to siteNavigationReader.
type navigationReaderFunc func(ctx context.Context, node *model.Node, client *agentclient.Client) ([]siteimport.NavigationEntry, error)

// Navigation implements siteNavigationReader.
func (f navigationReaderFunc) Navigation(ctx context.Context, node *model.Node, client *agentclient.Client) ([]siteimport.NavigationEntry, error) {
	return f(ctx, node, client)
}

// stubSiteNavigation installs the handler seams for one test and restores them
// afterwards.
func stubSiteNavigation(t *testing.T, target func(*gin.Context) (*model.Node, *agentclient.Client, error), local func() []*sitecheck.SiteInfo, reader siteNavigationReader) {
	t.Helper()
	previousTarget, previousLocal, previousModule := siteNavigationTarget, siteNavigationLocal, siteNavigationModule
	siteNavigationTarget, siteNavigationLocal, siteNavigationModule = target, local, reader
	t.Cleanup(func() {
		siteNavigationTarget, siteNavigationLocal, siteNavigationModule = previousTarget, previousLocal, previousModule
	})
}

// newSiteNavigationRequest builds the Gin context of one GET /site_navigation
// request.
func newSiteNavigationRequest(t *testing.T) (*gin.Context, *httptest.ResponseRecorder) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	ctx.Request = httptest.NewRequest(http.MethodGet, "/api/site_navigation", nil)
	return ctx, recorder
}

// decodeSiteNavigation decodes the navigation response data.
func decodeSiteNavigation(t *testing.T, recorder *httptest.ResponseRecorder) []*sitecheck.SiteInfo {
	t.Helper()
	var response struct {
		Data []*sitecheck.SiteInfo `json:"data"`
	}
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &response))
	return response.Data
}

func TestGetSiteNavigationLocalUsesSiteCheckView(t *testing.T) {
	stubSiteNavigation(t,
		func(*gin.Context) (*model.Node, *agentclient.Client, error) { return nil, nil, nil },
		func() []*sitecheck.SiteInfo {
			return []*sitecheck.SiteInfo{{
				SiteConfig: model.SiteConfig{SiteName: "local.conf", Host: "local.example:80", Port: 80, Scheme: "http", DisplayURL: "http://local.example"},
				Name:       "local.example",
				Status:     sitecheck.StatusOnline,
			}}
		},
		navigationReaderFunc(func(context.Context, *model.Node, *agentclient.Client) ([]siteimport.NavigationEntry, error) {
			t.Fatal("the node module must not be read for the local view")
			return nil, nil
		}),
	)

	ctx, recorder := newSiteNavigationRequest(t)
	GetSiteNavigation(ctx)

	require.Equal(t, http.StatusOK, recorder.Code)
	data := decodeSiteNavigation(t, recorder)
	require.Len(t, data, 1)
	require.Equal(t, "local.example", data[0].Name)
	require.Equal(t, "local.conf", data[0].SiteName)
}

func TestGetSiteNavigationRuntimeUsesNodeModule(t *testing.T) {
	node := &model.Node{Model: model.Model{ID: 9}, Kind: model.NodeKindRuntime}
	var gotNode *model.Node

	entries := []siteimport.NavigationEntry{
		{
			SiteName:       "second.example",
			Path:           "/etc/nginx/sites-available/second.example",
			URL:            "https://second.example.com:8443",
			Scheme:         "https",
			Host:           "second.example.com",
			Port:           8443,
			StatusCode:     http.StatusOK,
			ResponseTimeMS: 12,
			Status:         sitecheck.StatusOnline,
			LastChecked:    1700000000,
		},
		{
			SiteName:   "down.example",
			URL:        "http://down.example:8080",
			Scheme:     "http",
			Host:       "down.example",
			Port:       8080,
			StatusCode: http.StatusServiceUnavailable,
			Status:     sitecheck.StatusOffline,
		},
	}

	stubSiteNavigation(t,
		func(*gin.Context) (*model.Node, *agentclient.Client, error) { return node, nil, nil },
		func() []*sitecheck.SiteInfo {
			t.Fatal("the local site-check view must not be used for a runtime node")
			return nil
		},
		navigationReaderFunc(func(_ context.Context, selectedNode *model.Node, client *agentclient.Client) ([]siteimport.NavigationEntry, error) {
			gotNode = selectedNode
			require.Nil(t, client)
			return entries, nil
		}),
	)

	ctx, recorder := newSiteNavigationRequest(t)
	GetSiteNavigation(ctx)

	require.Equal(t, http.StatusOK, recorder.Code)
	require.Same(t, node, gotNode, "the handler must read the selected node")

	data := decodeSiteNavigation(t, recorder)
	require.Len(t, data, 2)

	online := data[0]
	require.Equal(t, "second.example", online.SiteName)
	require.Equal(t, "second.example.com:8443", online.Host)
	require.Equal(t, 8443, online.Port)
	require.Equal(t, "https", online.Scheme)
	require.Equal(t, "https://second.example.com:8443", online.DisplayURL)
	require.False(t, online.HealthCheckEnabled)
	require.False(t, online.EffectiveHealthCheckEnabled)
	require.Equal(t, "second.example.com:8443", online.Name)
	require.Equal(t, sitecheck.StatusOnline, online.Status)
	require.Equal(t, http.StatusOK, online.StatusCode)
	require.Equal(t, int64(12), online.ResponseTime)
	require.Equal(t, int64(1700000000), online.LastChecked)

	offline := data[1]
	require.Equal(t, "down.example:8080", offline.Host)
	require.Equal(t, "down.example:8080", offline.Name)
	require.Equal(t, sitecheck.StatusOffline, offline.Status)
	require.Equal(t, http.StatusServiceUnavailable, offline.StatusCode)
	require.Zero(t, offline.ResponseTime)
}

func TestGetSiteNavigationRuntimeReportsNodeModuleFailure(t *testing.T) {
	node := &model.Node{Model: model.Model{ID: 9}, Kind: model.NodeKindRuntime}
	stubSiteNavigation(t,
		func(*gin.Context) (*model.Node, *agentclient.Client, error) { return node, nil, nil },
		func() []*sitecheck.SiteInfo {
			t.Fatal("the local site-check view must not be used for a runtime node")
			return nil
		},
		navigationReaderFunc(func(context.Context, *model.Node, *agentclient.Client) ([]siteimport.NavigationEntry, error) {
			return nil, context.DeadlineExceeded
		}),
	)

	ctx, recorder := newSiteNavigationRequest(t)
	GetSiteNavigation(ctx)

	require.Equal(t, http.StatusInternalServerError, recorder.Code)
}

func TestGetSiteNavigationRedactsReadOnlyTokenProbeHeaders(t *testing.T) {
	const secret = "Bearer navigation-read-only-secret"
	original := &sitecheck.SiteInfo{
		SiteConfig: model.SiteConfig{
			HealthCheckConfig: &model.HealthCheckConfig{
				Headers: map[string]string{"Authorization": secret},
			},
		},
		Name:   "local.example",
		Status: sitecheck.StatusOnline,
	}
	stubSiteNavigation(t,
		func(*gin.Context) (*model.Node, *agentclient.Client, error) { return nil, nil, nil },
		func() []*sitecheck.SiteInfo { return []*sitecheck.SiteInfo{original} },
		navigationReaderFunc(func(context.Context, *model.Node, *agentclient.Client) ([]siteimport.NavigationEntry, error) {
			t.Fatal("the node module must not be read for the local view")
			return nil, nil
		}),
	)

	readOnlyCtx, readOnlyRecorder := newSiteNavigationRequest(t)
	readOnlyCtx.Set(internalmcp.ServiceTokenPrincipalKey, &internalmcp.ServiceTokenPrincipal{
		Scopes: []string{model.APITokenScopeRead},
	})
	GetSiteNavigation(readOnlyCtx)

	require.Equal(t, http.StatusOK, readOnlyRecorder.Code)
	readOnly := decodeSiteNavigation(t, readOnlyRecorder)
	require.Len(t, readOnly, 1)
	require.Equal(t, settings.RedactedSensitiveValue, readOnly[0].HealthCheckConfig.Headers["Authorization"])
	require.Equal(t, secret, original.HealthCheckConfig.Headers["Authorization"], "redaction must copy, not mutate")

	adminCtx, adminRecorder := newSiteNavigationRequest(t)
	GetSiteNavigation(adminCtx)

	require.Equal(t, http.StatusOK, adminRecorder.Code)
	admin := decodeSiteNavigation(t, adminRecorder)
	require.Equal(t, secret, admin[0].HealthCheckConfig.Headers["Authorization"])
}
