package sites

import (
	"context"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/agentclient"
	"github.com/0xJacky/Nginx-UI/internal/helper"
	"github.com/0xJacky/Nginx-UI/internal/sitecheck"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/settings"
	"github.com/gorilla/websocket"
	"github.com/uozi-tech/cosy/logger"
)

// defaultRuntimeNavigationInterval is the runtime navigation poll period when
// the site-check interval is not set.
const defaultRuntimeNavigationInterval = time.Minute

// runtimeNavigationInterval returns the runtime navigation poll period. The
// node module probes its own sites on every request, so the feed follows the
// configured site-check interval and falls back to a minute when unset. It is a
// variable so tests can shorten the poller.
var runtimeNavigationInterval = func() time.Duration {
	if seconds := settings.SiteCheckSettings.IntervalSeconds; seconds > 0 {
		return time.Duration(seconds) * time.Second
	}
	return defaultRuntimeNavigationInterval
}

// readRuntimeNavigation reads the selected node's navigation through the node
// module and maps it onto the site-info shape the dashboard renders. The node
// owns its enabled site set, so no controller site-id filter is applied.
func readRuntimeNavigation(ctx context.Context, node *model.Node, client *agentclient.Client) ([]*sitecheck.SiteInfo, error) {
	entries, err := siteNavigationModule.Navigation(ctx, node, client)
	if err != nil {
		return nil, err
	}
	return navigationEntriesToSiteInfos(entries), nil
}

// serveRuntimeSiteNavigation runs one runtime node navigation session until the
// peer closes the connection or stops answering pings. The node module owns the
// data, so the session sends one snapshot, then refetches on the site-check
// interval and on client refresh requests. A failed fetch is logged and leaves
// the session running; the next poll or refresh retries it.
func serveRuntimeSiteNavigation(conn *websocket.Conn, node *model.Node, client *agentclient.Client, hideSecrets bool) {
	// Arm the keepalive before the read loop starts. The read loop below
	// processes the pongs, so a silent peer makes the read time out and the
	// session ends within the pong wait.
	keepalive := helper.StartWebSocketKeepalive(conn)

	// The runtime feed has no controller broadcast source, so the session is not
	// registered in wsManager. That also keeps the local site-check broadcast
	// away from a runtime node view.
	wsClient := newWSClient(conn, hideSecrets)
	defer func() {
		keepalive.Stop()
		wsClient.closeSendChannel()
		_ = conn.Close()
	}()

	go wsClient.writePump()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Write the initial snapshot before the poller starts, so the client always
	// sees the initial message first and only the poller goroutine writes the
	// later updates.
	sites, err := readRuntimeNavigation(ctx, node, client)
	if err != nil {
		logger.Error("Failed to read runtime site navigation:", err)
		sites = []*sitecheck.SiteInfo{}
	}
	if err := sendSiteData(wsClient, MessageTypeInitial, sites); err != nil {
		logger.Error("Failed to queue initial site data:", err)
		return
	}

	refresh := make(chan struct{}, 1)
	pollerDone := make(chan struct{})
	go func() {
		defer close(pollerDone)
		pollRuntimeNavigation(ctx, node, client, wsClient, refresh)
	}()
	defer func() {
		// Stop the poller and wait for it, so it cannot write after the send
		// channel is closed.
		cancel()
		<-pollerDone
	}()

	handleRuntimeClientMessages(wsClient, keepalive, refresh)
}

// pollRuntimeNavigation owns the update writes of one runtime session: it
// refetches on the interval and on every refresh signal, so updates never race
// another goroutine on the client's send channel.
func pollRuntimeNavigation(ctx context.Context, node *model.Node, client *agentclient.Client, wsClient *WSClient, refresh <-chan struct{}) {
	ticker := time.NewTicker(runtimeNavigationInterval())
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-refresh:
		}

		sites, err := readRuntimeNavigation(ctx, node, client)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			logger.Error("Failed to read runtime site navigation:", err)
			continue
		}
		if err := sendSiteData(wsClient, MessageTypeUpdate, sites); err != nil {
			// The send queue is gone or full, so this session cannot deliver
			// updates anymore. The read loop still owns the connection lifetime.
			logger.Error("Failed to queue runtime site navigation update:", err)
			return
		}
	}
}

// handleRuntimeClientMessages handles incoming messages of a runtime session. A
// refresh request signals the poller instead of touching the local site-check
// service.
func handleRuntimeClientMessages(client *WSClient, keepalive *helper.WebSocketKeepalive, refresh chan<- struct{}) {
	for {
		var msg ClientMessage
		if err := keepalive.ReadJSON(&msg); err != nil {
			if helper.IsUnexpectedWebsocketError(err) {
				logger.Error("WebSocket read error:", err)
			}
			return
		}

		switch msg.Type {
		case MessageTypeRefresh:
			logger.Info("Client requested runtime site refresh")
			select {
			case refresh <- struct{}{}:
			default:
			}
		case MessageTypePing:
			pongMsg := PongMessage{Type: MessageTypePong}
			if !client.trySend(pongMsg) {
				logger.Error("Failed to queue pong response:", errClientUnavailable)
				return
			}
		}
	}
}
