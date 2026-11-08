// Package acme holds the ACME handlers that stay in the core for the
// runtime-node fallback and the certificate issuance WebSocket. The management
// HTTP API ships as the nginx-acme-controller-module artifact, which links this
// package as a transitional bridge.
//
// The ACME account and DNS credential storage providers are core-owned: they
// are registered during startup so issuance and the runtime-node fallback keep
// reading the stores when the management artifact is disabled or removed.
package acme

import (
	acmestore "github.com/0xJacky/Nginx-UI/internal/modules/acme/store"
	"github.com/0xJacky/Nginx-UI/internal/storage"
	"github.com/0xJacky/Nginx-UI/model"
)

// Bootstrap registers the ACME account and DNS credential storage providers on
// the core broker during startup. Issuance and the runtime-node fallback read
// the stores even when the acme management artifact is disabled or removed, so
// the core owns this bootstrap.
func Bootstrap() error {
	db := model.UseDB()
	if db == nil {
		return acmestore.ErrUnavailable
	}
	broker := storage.DefaultBroker()
	if err := acmestore.Initialize(db, broker); err != nil {
		return err
	}
	return acmestore.InitializeDnsCredentials(db, broker)
}
