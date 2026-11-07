package plugins

import (
	"fmt"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/0xJacky/Nginx-UI/internal/storage"
)

// storageTokenTTL bounds an artifact storage token. Long-lived workers need a
// refresh mechanism; see docs/guide/module-storage-contract.md.
const storageTokenTTL = 24 * time.Hour

var storageHost struct {
	once     sync.Once
	broker   *storage.Broker
	gateway  *storage.Gateway
	endpoint string
	err      error
}

// storageEndpoint starts the loopback gateway on first use and returns its
// broker and request URL.
func storageEndpoint() (*storage.Broker, *storage.Gateway, string, error) {
	storageHost.once.Do(func() {
		broker := storage.DefaultBroker()
		key, err := storage.NewKey()
		if err != nil {
			storageHost.err = err
			return
		}
		gateway := storage.NewGateway(broker, key)
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			storageHost.err = err
			return
		}
		mux := http.NewServeMux()
		mux.Handle(storage.GatewayPath, gateway)
		server := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
		go func() { _ = server.Serve(listener) }()
		storageHost.broker = broker
		storageHost.gateway = gateway
		storageHost.endpoint = fmt.Sprintf("http://%s%s", listener.Addr().String(), storage.GatewayPath)
	})
	if storageHost.err != nil {
		return nil, nil, "", storageHost.err
	}
	return storageHost.broker, storageHost.gateway, storageHost.endpoint, nil
}

// storageEnvFor returns the storage environment for an artifact module. A
// module without a database permission or without a store grant gets none.
func storageEnvFor(manifest agentapi.ModuleManifest) (map[string]string, error) {
	collections := storage.GrantsFromManifest(manifest)
	if len(collections) == 0 {
		return nil, nil
	}
	broker, gateway, endpoint, err := storageEndpoint()
	if err != nil {
		return nil, err
	}
	broker.Grant(manifest.Name, collections...)
	return gateway.Env(endpoint, storage.Scope{
		Module:      manifest.Name,
		Collections: collections,
		Secrets:     storage.GrantsSecrets(manifest),
		ExpiresAt:   time.Now().Add(storageTokenTTL).Unix(),
	})
}
