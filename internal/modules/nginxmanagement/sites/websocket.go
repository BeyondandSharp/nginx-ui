package sites

import (
	"errors"
	wsutil "github.com/0xJacky/Nginx-UI/internal/websocket"
	"sync"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/helper"
	internalmcp "github.com/0xJacky/Nginx-UI/internal/mcp"
	"github.com/0xJacky/Nginx-UI/internal/sitecheck"
	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/uozi-tech/cosy"
	"github.com/uozi-tech/cosy/logger"
)

// WebSocket message types
const (
	MessageTypeInitial = "initial"
	MessageTypeUpdate  = "update"
	MessageTypeRefresh = "refresh"
	MessageTypePing    = "ping"
	MessageTypePong    = "pong"
)

// ClientMessage represents incoming WebSocket messages from client
type ClientMessage struct {
	Type string `json:"type"`
}

// ServerMessage represents outgoing WebSocket messages to client
type ServerMessage struct {
	Type string                `json:"type"`
	Data []*sitecheck.SiteInfo `json:"data,omitempty"`
}

// PongMessage represents a pong response
type PongMessage struct {
	Type string `json:"type"`
}

// WSManager WebSocket connection manager
type WSManager struct {
	connections map[*websocket.Conn]*WSClient
	mutex       sync.RWMutex
}

var errClientUnavailable = errors.New("websocket client unavailable")

// WSClient wraps a websocket connection and handles serialized writes.
type WSClient struct {
	conn   *websocket.Conn
	send   chan interface{}
	mutex  sync.RWMutex
	closed bool
	// hideSecrets is set for read-only service tokens. Broadcasts reach every
	// client from the same site list, so the redaction is applied per client.
	hideSecrets bool
	// scoped limits broadcasts to the site ids visible on the selected node.
	scoped         bool
	allowedSiteIDs map[uint64]struct{}
}

func (c *WSClient) trySend(v interface{}) bool {
	c.mutex.RLock()
	if c.closed {
		c.mutex.RUnlock()
		return false
	}

	select {
	case c.send <- v:
		c.mutex.RUnlock()
		return true
	default:
		c.mutex.RUnlock()
		return false
	}
}

func (c *WSClient) closeSendChannel() {
	c.mutex.Lock()
	if c.closed {
		c.mutex.Unlock()
		return
	}

	close(c.send)
	c.closed = true
	c.mutex.Unlock()
}

func (c *WSClient) writePump() {
	for message := range c.send {
		c.conn.SetWriteDeadline(time.Now().Add(helper.WebSocketWriteWait))
		if err := c.conn.WriteJSON(message); err != nil {
			logger.Error("Failed to write site websocket message:", err)
			return
		}
	}
}

var wsManager = &WSManager{
	connections: make(map[*websocket.Conn]*WSClient),
}

// newWSClient wraps one connection with the serialized write queue shared by
// every site navigation session.
func newWSClient(conn *websocket.Conn, hideSecrets bool) *WSClient {
	return &WSClient{
		conn:        conn,
		send:        make(chan interface{}, 16),
		hideSecrets: hideSecrets,
	}
}

// AddConnection adds a WebSocket connection to the manager. Passing an allowed
// site-id map scopes broadcasts to those sites; omitting it keeps the legacy
// unscoped behavior used by tests.
func (wm *WSManager) AddConnection(conn *websocket.Conn, hideSecrets bool, allowed ...map[uint64]struct{}) *WSClient {
	wm.mutex.Lock()
	defer wm.mutex.Unlock()
	client := newWSClient(conn, hideSecrets)
	if len(allowed) > 0 {
		client.scoped = true
		client.allowedSiteIDs = allowed[0]
	}
	wm.connections[conn] = client
	return client
}

// RemoveConnection removes a WebSocket connection from the manager
func (wm *WSManager) RemoveConnection(conn *websocket.Conn) {
	wm.mutex.Lock()
	client, ok := wm.connections[conn]
	if ok {
		delete(wm.connections, conn)
	}
	wm.mutex.Unlock()

	if ok {
		client.closeSendChannel()
	}
}

func (wm *WSManager) activeClients() []*WSClient {
	wm.mutex.RLock()
	if len(wm.connections) == 0 {
		wm.mutex.RUnlock()
		return nil
	}

	clients := make([]*WSClient, 0, len(wm.connections))
	for _, client := range wm.connections {
		clients = append(clients, client)
	}
	wm.mutex.RUnlock()

	return clients
}

// BroadcastUpdate sends updates to all connected WebSocket clients
func (wm *WSManager) BroadcastUpdate(sites []*sitecheck.SiteInfo) {
	for _, client := range wm.activeClients() {
		if err := sendSiteData(client, MessageTypeUpdate, sites); err == nil {
			continue
		}

		wm.RemoveConnection(client.conn)
		client.conn.Close()
	}
}

// GetManager returns the global WebSocket manager instance
func GetManager() *WSManager {
	return wsManager
}

// InitWebSocketNotifications sets up the callback for site check updates
func InitWebSocketNotifications() {
	sitecheck.SetUpdateCallback(func(sites []*sitecheck.SiteInfo) {
		wsManager.BroadcastUpdate(sites)
	})
}

// siteNavigationService returns the local site-check service. The websocket
// handler reads it through this seam so a test can serve the local path without
// the process-wide service.
var siteNavigationService = func() *sitecheck.Service {
	return sitecheck.GetService()
}

// SiteNavigationWebSocket handles WebSocket connections for real-time site status updates
func SiteNavigationWebSocket(c *gin.Context) {
	// Resolve the target before the upgrade so a runtime node whose agent is
	// unavailable still gets a regular HTTP error instead of a broken socket.
	node, client, err := siteNavigationTarget(c)
	if err != nil {
		cosy.ErrHandler(c, err)
		return
	}

	conn, err := wsutil.Upgrade(c)
	if err != nil {
		logger.Error("WebSocket upgrade failed:", err)
		return
	}

	hideSecrets := internalmcp.IsReadOnlyServiceTokenRequest(c)
	logger.Info("Site navigation WebSocket connection established")
	if node == nil && client == nil {
		// The local site-check service already is the local node's view, so it
		// needs no controller site-id filter.
		serveSiteNavigation(conn, siteNavigationService(), hideSecrets)
	} else {
		// A runtime node owns its nginx tree and network path, so its navigation
		// comes from the node module instead of the controller site-check feed.
		serveRuntimeSiteNavigation(conn, node, client, hideSecrets)
	}
	logger.Info("Site navigation WebSocket connection closed")
}

// serveSiteNavigation runs one site navigation session until the peer closes
// the connection or stops answering pings, then releases the connection.
func serveSiteNavigation(conn *websocket.Conn, service *sitecheck.Service, hideSecrets bool, allowed ...map[uint64]struct{}) {
	// Arm the keepalive before the read loop starts. The read loop below
	// processes the pongs, so a silent peer makes the read time out and the
	// connection leaves the broadcast manager within the pong wait.
	keepalive := helper.StartWebSocketKeepalive(conn)

	client := wsManager.AddConnection(conn, hideSecrets, allowed...)
	defer func() {
		keepalive.Stop()
		wsManager.RemoveConnection(conn)
		conn.Close()
	}()

	go client.writePump()

	// Send initial data
	if err := sendSiteData(client, MessageTypeInitial, service.GetSites()); err != nil {
		logger.Error("Failed to queue initial site data:", err)
		return
	}

	handleClientMessages(client, keepalive, service)
}

// sendSiteData sends site data via WebSocket
func sendSiteData(client *WSClient, msgType string, sites []*sitecheck.SiteInfo) error {
	if client.scoped {
		scoped := sites[:0]
		for _, site := range sites {
			if site == nil {
				continue
			}
			if _, ok := client.allowedSiteIDs[site.SiteID]; ok {
				scoped = append(scoped, site)
			}
		}
		sites = scoped
	}
	if client.hideSecrets {
		sites = redactSiteInfos(sites)
	}
	message := ServerMessage{
		Type: msgType,
		Data: sites,
	}

	if !client.trySend(message) {
		return errClientUnavailable
	}

	return nil
}

// handleClientMessages handles incoming WebSocket messages
func handleClientMessages(client *WSClient, keepalive *helper.WebSocketKeepalive, service *sitecheck.Service) {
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
			logger.Info("Client requested site refresh")
			service.RefreshSites()
		case MessageTypePing:
			pongMsg := PongMessage{Type: MessageTypePong}
			if !client.trySend(pongMsg) {
				logger.Error("Failed to queue pong response:", errClientUnavailable)
				return
			}
		}
	}
}
