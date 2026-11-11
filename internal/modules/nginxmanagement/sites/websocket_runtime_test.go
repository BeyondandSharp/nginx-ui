package sites

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/agentclient"
	"github.com/0xJacky/Nginx-UI/internal/modules/nginxmanagement/siteimport"
	"github.com/0xJacky/Nginx-UI/internal/sitecheck"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/settings"
	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
)

// runtimeNavigationTestNode returns the runtime node every websocket test
// selects.
func runtimeNavigationTestNode() *model.Node {
	return &model.Node{Model: model.Model{ID: 9}, Kind: model.NodeKindRuntime}
}

// runtimeNavigationEntries returns one probed node entry for the given host.
func runtimeNavigationEntries(host, status string) []siteimport.NavigationEntry {
	return []siteimport.NavigationEntry{{
		SiteName:       host + ".conf",
		Path:           "/etc/nginx/sites-available/" + host,
		URL:            "https://" + host + ":8443",
		Scheme:         "https",
		Host:           host,
		Port:           8443,
		StatusCode:     http.StatusOK,
		ResponseTimeMS: 5,
		Status:         status,
		LastChecked:    1700000000,
	}}
}

// stubRuntimeNavigationTarget installs the runtime websocket seams for one test.
// Its restore cleanup is registered before the test server, so it runs after
// the session has ended and the package globals cannot change under a poller.
func stubRuntimeNavigationTarget(t *testing.T, node *model.Node, interval time.Duration, reader siteNavigationReader) {
	t.Helper()

	previousTarget, previousModule, previousInterval := siteNavigationTarget, siteNavigationModule, runtimeNavigationInterval
	siteNavigationTarget = func(*gin.Context) (*model.Node, *agentclient.Client, error) {
		return node, nil, nil
	}
	siteNavigationModule = reader
	runtimeNavigationInterval = func() time.Duration { return interval }
	t.Cleanup(func() {
		siteNavigationTarget = previousTarget
		siteNavigationModule = previousModule
		runtimeNavigationInterval = previousInterval
	})
}

// startSiteNavigationHandlerServer serves the real websocket handler on an
// httptest server. done is closed when the handler returns, so a test can tell
// that the session, including its poller, has stopped.
func startSiteNavigationHandlerServer(t *testing.T) (string, <-chan struct{}) {
	t.Helper()

	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.GET("/site_navigation_ws", SiteNavigationWebSocket)
	done := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(done)
		router.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)

	return "ws" + strings.TrimPrefix(server.URL, "http") + "/site_navigation_ws", done
}

// dialSiteNavigationHandler connects to a handler-backed session and registers
// its close and session-end wait before the seam restore cleanup, so the seams
// stay valid for the whole session.
func dialSiteNavigationHandler(t *testing.T, url string, done <-chan struct{}, answerPings bool) (*websocket.Conn, ServerMessage, <-chan ServerMessage) {
	t.Helper()

	ws, initial, messages, _ := dialSiteNavigation(t, url, answerPings)
	t.Cleanup(func() {
		message := websocket.FormatCloseMessage(websocket.CloseNormalClosure, "")
		_ = ws.WriteControl(websocket.CloseMessage, message, time.Now().Add(time.Second))
		_ = ws.Close()
		select {
		case <-done:
		case <-time.After(keepaliveTestTimeout):
			t.Error("site navigation session did not end after the client closed")
		}
	})
	return ws, initial, messages
}

func TestRuntimeSiteNavigationWebSocketSendsInitialSnapshot(t *testing.T) {
	node := runtimeNavigationTestNode()
	gotNode := make(chan *model.Node, 1)
	gotClient := make(chan *agentclient.Client, 1)
	reader := navigationReaderFunc(func(_ context.Context, selectedNode *model.Node, client *agentclient.Client) ([]siteimport.NavigationEntry, error) {
		select {
		case gotNode <- selectedNode:
		default:
		}
		select {
		case gotClient <- client:
		default:
		}
		return runtimeNavigationEntries("second.example", sitecheck.StatusOnline), nil
	})
	stubRuntimeNavigationTarget(t, node, time.Hour, reader)
	url, done := startSiteNavigationHandlerServer(t)
	_, initial, _ := dialSiteNavigationHandler(t, url, done, true)

	require.Equal(t, MessageTypeInitial, initial.Type)
	require.Len(t, initial.Data, 1)
	site := initial.Data[0]
	require.Equal(t, "second.example.conf", site.SiteName)
	require.Equal(t, "second.example:8443", site.Host)
	require.Equal(t, 8443, site.Port)
	require.Equal(t, "https", site.Scheme)
	require.Equal(t, "https://second.example:8443", site.DisplayURL)
	require.Equal(t, "second.example:8443", site.Name)
	require.Equal(t, sitecheck.StatusOnline, site.Status)
	require.False(t, site.HealthCheckEnabled)
	require.False(t, site.EffectiveHealthCheckEnabled)

	require.Same(t, node, <-gotNode, "the runtime feed must read the selected node")
	require.Nil(t, <-gotClient, "the runtime feed must use the node's agent client")
}

func TestRuntimeSiteNavigationWebSocketPollsNodeNavigation(t *testing.T) {
	node := runtimeNavigationTestNode()
	var calls atomic.Int64
	reader := navigationReaderFunc(func(context.Context, *model.Node, *agentclient.Client) ([]siteimport.NavigationEntry, error) {
		if calls.Add(1) == 1 {
			return runtimeNavigationEntries("first.example", sitecheck.StatusOnline), nil
		}
		return runtimeNavigationEntries("second.example", sitecheck.StatusOffline), nil
	})
	stubRuntimeNavigationTarget(t, node, 20*time.Millisecond, reader)
	url, done := startSiteNavigationHandlerServer(t)
	_, initial, messages := dialSiteNavigationHandler(t, url, done, true)

	require.Equal(t, MessageTypeInitial, initial.Type)
	require.Len(t, initial.Data, 1)
	require.Equal(t, "first.example:8443", initial.Data[0].Name)

	update := receiveSiteUpdate(t, messages)
	require.Equal(t, MessageTypeUpdate, update.Type)
	require.Len(t, update.Data, 1)
	require.Equal(t, "second.example:8443", update.Data[0].Name)
	require.Equal(t, sitecheck.StatusOffline, update.Data[0].Status)
}

func TestRuntimeSiteNavigationWebSocketRefetchesOnRefresh(t *testing.T) {
	node := runtimeNavigationTestNode()
	var calls atomic.Int64
	reader := navigationReaderFunc(func(context.Context, *model.Node, *agentclient.Client) ([]siteimport.NavigationEntry, error) {
		if calls.Add(1) == 1 {
			return runtimeNavigationEntries("before.example", sitecheck.StatusOnline), nil
		}
		return runtimeNavigationEntries("after.example", sitecheck.StatusOnline), nil
	})
	// A long interval proves the refresh request, not the ticker, caused the
	// refetch.
	stubRuntimeNavigationTarget(t, node, time.Hour, reader)
	url, done := startSiteNavigationHandlerServer(t)
	ws, initial, messages := dialSiteNavigationHandler(t, url, done, true)

	require.Equal(t, MessageTypeInitial, initial.Type)
	require.Equal(t, "before.example:8443", initial.Data[0].Name)

	if err := ws.WriteJSON(ClientMessage{Type: MessageTypeRefresh}); err != nil {
		t.Fatal(err)
	}
	update := receiveSiteUpdate(t, messages)
	require.Len(t, update.Data, 1)
	require.Equal(t, "after.example:8443", update.Data[0].Name)
}

func TestRuntimeSiteNavigationWebSocketKeepsSessionOnFetchError(t *testing.T) {
	node := runtimeNavigationTestNode()
	var calls atomic.Int64
	reader := navigationReaderFunc(func(context.Context, *model.Node, *agentclient.Client) ([]siteimport.NavigationEntry, error) {
		if calls.Add(1) == 1 {
			return nil, errors.New("node module unavailable")
		}
		return runtimeNavigationEntries("recovered.example", sitecheck.StatusOnline), nil
	})
	stubRuntimeNavigationTarget(t, node, 20*time.Millisecond, reader)
	url, done := startSiteNavigationHandlerServer(t)
	_, initial, messages := dialSiteNavigationHandler(t, url, done, true)

	// The failed initial fetch still sends the message shape, with an empty
	// snapshot.
	require.Equal(t, MessageTypeInitial, initial.Type)
	require.Empty(t, initial.Data)

	// The session stayed open and the next poll recovered.
	update := receiveSiteUpdate(t, messages)
	require.Len(t, update.Data, 1)
	require.Equal(t, "recovered.example:8443", update.Data[0].Name)
}

func TestRuntimeSiteNavigationWebSocketIgnoresControllerBroadcasts(t *testing.T) {
	node := runtimeNavigationTestNode()
	reader := navigationReaderFunc(func(context.Context, *model.Node, *agentclient.Client) ([]siteimport.NavigationEntry, error) {
		return runtimeNavigationEntries("node.example", sitecheck.StatusOnline), nil
	})
	stubRuntimeNavigationTarget(t, node, time.Hour, reader)
	url, done := startSiteNavigationHandlerServer(t)
	ws, initial, messages := dialSiteNavigationHandler(t, url, done, true)

	require.Equal(t, MessageTypeInitial, initial.Type)
	require.Len(t, initial.Data, 1)
	require.Equal(t, "node.example:8443", initial.Data[0].Name)

	// A runtime node view is the node's own site set, so the controller's
	// local site-check broadcast must not reach it, with or without matching
	// controller site ids.
	wsManager.BroadcastUpdate([]*sitecheck.SiteInfo{{
		SiteConfig: model.SiteConfig{Host: "controller.example:80", SiteName: "controller.conf"},
		Name:       "controller.example",
		Status:     sitecheck.StatusOnline,
	}})
	select {
	case message := <-messages:
		t.Fatalf("runtime session received a controller broadcast: %#v", message)
	case <-time.After(200 * time.Millisecond):
	}

	// The session is still alive and answers application pings.
	if err := ws.WriteJSON(ClientMessage{Type: MessageTypePing}); err != nil {
		t.Fatal(err)
	}
	select {
	case message := <-messages:
		require.Equal(t, MessageTypePong, message.Type)
	case <-time.After(keepaliveTestTimeout):
		t.Fatal("no pong reply")
	}
}

func TestRuntimeSiteNavigationWebSocketStopsPollerWhenSessionEnds(t *testing.T) {
	node := runtimeNavigationTestNode()
	pollerWaiting := make(chan struct{})
	pollerExited := make(chan struct{})
	var calls atomic.Int64
	reader := navigationReaderFunc(func(ctx context.Context, _ *model.Node, _ *agentclient.Client) ([]siteimport.NavigationEntry, error) {
		if calls.Add(1) == 1 {
			return runtimeNavigationEntries("first.example", sitecheck.StatusOnline), nil
		}
		// Block the poller until the session cancels it, then take a moment to
		// return. The handler must wait for this before it releases the socket.
		close(pollerWaiting)
		<-ctx.Done()
		time.Sleep(50 * time.Millisecond)
		close(pollerExited)
		return nil, ctx.Err()
	})
	stubRuntimeNavigationTarget(t, node, 10*time.Millisecond, reader)
	url, done := startSiteNavigationHandlerServer(t)
	ws, initial, _ := dialSiteNavigationHandler(t, url, done, true)

	require.Equal(t, MessageTypeInitial, initial.Type)
	select {
	case <-pollerWaiting:
	case <-time.After(keepaliveTestTimeout):
		t.Fatal("poller never refetched the runtime navigation")
	}

	if err := ws.Close(); err != nil && !errors.Is(err, websocket.ErrCloseSent) {
		t.Logf("close client: %v", err)
	}
	select {
	case <-done:
	case <-time.After(keepaliveTestTimeout):
		t.Fatal("session did not end after the client closed")
	}
	select {
	case <-pollerExited:
	default:
		t.Fatal("session ended before its poller stopped")
	}
}

func TestRuntimeNavigationClientRedactsReadOnlyTokenProbeHeaders(t *testing.T) {
	// The runtime session builds this client directly instead of registering it
	// for broadcasts, so redaction must still be carried by the client itself.
	client := newWSClient(nil, true)
	original := siteWithProbeHeader()
	require.NoError(t, sendSiteData(client, MessageTypeInitial, []*sitecheck.SiteInfo{original}))

	var message ServerMessage
	select {
	case raw := <-client.send:
		message = raw.(ServerMessage)
	default:
		t.Fatal("no message queued for the runtime client")
	}
	require.Len(t, message.Data, 1)
	require.Equal(t, settings.RedactedSensitiveValue, message.Data[0].HealthCheckConfig.Headers["Authorization"])
	require.Equal(t, siteNavigationProbeSecret, original.HealthCheckConfig.Headers["Authorization"], "redaction must copy, not mutate")
}

func TestSiteNavigationWebSocketLocalPathKeepsServiceFeed(t *testing.T) {
	service := sitecheck.NewService(context.Background(), sitecheck.CheckOptions{})
	previousTarget, previousService, previousModule := siteNavigationTarget, siteNavigationService, siteNavigationModule
	siteNavigationTarget = func(*gin.Context) (*model.Node, *agentclient.Client, error) {
		return nil, nil, nil
	}
	siteNavigationService = func() *sitecheck.Service { return service }
	var runtimeRead atomic.Bool
	siteNavigationModule = navigationReaderFunc(func(context.Context, *model.Node, *agentclient.Client) ([]siteimport.NavigationEntry, error) {
		runtimeRead.Store(true)
		return nil, nil
	})
	t.Cleanup(func() {
		siteNavigationTarget = previousTarget
		siteNavigationService = previousService
		siteNavigationModule = previousModule
	})

	url, done := startSiteNavigationHandlerServer(t)
	_, initial, messages := dialSiteNavigationHandler(t, url, done, true)

	// The local path still renders the site-check service, and an empty service
	// still yields the initial message shape.
	require.Equal(t, MessageTypeInitial, initial.Type)
	require.Empty(t, initial.Data)

	// The local path still joins the controller broadcast feed unchanged.
	wsManager.BroadcastUpdate([]*sitecheck.SiteInfo{{
		SiteConfig: model.SiteConfig{Host: "controller.example:80", SiteName: "controller.conf"},
		Name:       "controller.example",
		Status:     sitecheck.StatusOnline,
	}})
	update := receiveSiteUpdate(t, messages)
	require.Equal(t, MessageTypeUpdate, update.Type)
	require.Len(t, update.Data, 1)
	require.Equal(t, "controller.example", update.Data[0].Name)
	require.False(t, runtimeRead.Load(), "the local path must not read the node module")
}
