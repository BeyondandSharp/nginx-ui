package storagehost

import (
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/event"
	"github.com/0xJacky/Nginx-UI/internal/storageapi"
	"github.com/stretchr/testify/require"
)

type captureHub struct {
	events chan event.Event
}

func (h *captureHub) BroadcastMessage(name string, data any) {
	h.events <- event.Event{Type: event.Type(name), Data: data}
}

func TestStorageChangeEventPayload(t *testing.T) {
	hub := &captureHub{events: make(chan event.Event, 2)}
	event.SetWebSocketHub(hub)
	t.Cleanup(func() { event.SetWebSocketHub(nil) })

	publishStorageChange("demo/items", "7", storageapi.OpPut, 3)
	published := <-hub.events
	require.Equal(t, event.Type("demo/items.changed"), published.Type)
	data, ok := published.Data.(map[string]any)
	require.True(t, ok)
	require.Equal(t, storageapi.EventSchema, data["schema"])
	require.Equal(t, "demo/items", data["collection"])
	require.Equal(t, "7", data["id"])
	require.Equal(t, storageapi.OpPut, data["operation"])
	require.Equal(t, uint64(3), data["version"])

	publishStorageChange("demo/items", "7", storageapi.OpDelete, 0)
	deleted := <-hub.events
	data, ok = deleted.Data.(map[string]any)
	require.True(t, ok)
	require.Equal(t, uint64(0), data["version"])
}
