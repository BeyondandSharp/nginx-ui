package storage

import (
	"github.com/0xJacky/Nginx-UI/internal/storageapi"
)

// defaultBroker is shared by the module host, the artifact gateway and any
// provider registered at startup or during a module lifecycle.
var defaultBroker = NewBroker()

// DefaultBroker returns the process-wide broker.
func DefaultBroker() *Broker { return defaultBroker }

// RegisterProvider adds a provider to the process-wide broker.
func RegisterProvider(provider storageapi.Provider) error {
	return defaultBroker.Register(provider)
}
