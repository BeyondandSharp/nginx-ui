package upstream

import (
	"errors"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/agentmodules"
	"github.com/0xJacky/Nginx-UI/internal/collectorapi"
	"github.com/0xJacky/Nginx-UI/internal/helper"
	"github.com/0xJacky/Nginx-UI/internal/middleware"
	"github.com/0xJacky/Nginx-UI/internal/nodecontext"
	"github.com/0xJacky/Nginx-UI/internal/nodemodule"
	internalupstream "github.com/0xJacky/Nginx-UI/internal/upstream"
	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
)

// runtimeAvailability asks the agent's collector module to dial every proxy
// target from the node's network and returns the result map the upstream UI
// already consumes.
func runtimeAvailability(c *gin.Context) (map[string]*internalupstream.Status, error) {
	node, ok := nodecontext.Node(c)
	if !ok {
		return nil, errors.New("runtime node context is missing")
	}
	client, err := nodecontext.Agent(c)
	if err != nil {
		return nil, err
	}
	if err := nodemodule.Ensure(c.Request.Context(), node, client, collectorapi.ModuleName); err != nil {
		return nil, err
	}
	service := internalupstream.GetUpstreamService()
	infos := service.GetTargetInfos()
	targets := make([]collectorapi.Target, 0, len(infos))
	for _, info := range infos {
		targets = append(targets, collectorapi.Target{
			Key:    internalupstream.SocketKey(info.Host, info.Port),
			Host:   info.Host,
			Port:   info.Port,
			Scheme: info.Scheme,
		})
	}
	if len(targets) == 0 {
		return map[string]*internalupstream.Status{}, nil
	}
	snapshot, err := agentmodules.CollectTargets(c.Request.Context(), client, targets)
	if err != nil {
		return nil, err
	}
	results := make(map[string]*internalupstream.Status, len(snapshot.Targets))
	for _, result := range snapshot.Targets {
		results[result.Key] = &internalupstream.Status{
			Online: result.Online, Latency: result.LatencyMs,
		}
	}
	return results, nil
}

func serveRuntimeAvailabilityWS(c *gin.Context) {
	upgrader := websocket.Upgrader{CheckOrigin: middleware.CheckWebSocketOrigin}
	ws, err := upgrader.Upgrade(c.Writer, c.Request, nil)
	if err != nil {
		return
	}
	defer ws.Close()
	keepalive := helper.StartWebSocketKeepaliveReader(ws)
	defer keepalive.Stop()

	send := func() bool {
		results, err := runtimeAvailability(c)
		if err != nil {
			return false
		}
		return writeAvailability(ws, results)
	}
	if !send() {
		return
	}
	ticker := time.NewTicker(availabilityPushInterval)
	defer ticker.Stop()
	for {
		select {
		case <-keepalive.Done():
			return
		case <-ticker.C:
			if !send() {
				return
			}
		}
	}
}
