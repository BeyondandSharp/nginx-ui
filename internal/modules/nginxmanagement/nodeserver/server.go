package nodeserver

import (
	"context"
	"errors"
	"fmt"
	"os"

	accesslist "github.com/0xJacky/Nginx-UI/internal/modules/nginxmanagement/access_list"
	configapi "github.com/0xJacky/Nginx-UI/internal/modules/nginxmanagement/config"
	"github.com/0xJacky/Nginx-UI/internal/modules/nginxmanagement/moduleapi"
	"github.com/0xJacky/Nginx-UI/internal/modules/nginxmanagement/sites"
	snippetapi "github.com/0xJacky/Nginx-UI/internal/modules/nginxmanagement/snippet"
	"github.com/0xJacky/Nginx-UI/internal/modules/nginxmanagement/streams"
	"github.com/0xJacky/Nginx-UI/internal/modules/nginxmanagement/template"
	"github.com/0xJacky/Nginx-UI/internal/modules/nginxmanagement/upstream"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// Server is a bootstrapped node module: the node database plus the relocated
// nginx-management handlers mounted on a private Gin engine.
type Server struct {
	api   *moduleapi.Server
	store *Store
}

// Bootstrap opens the node database, maps the agent environment onto
// settings.NginxSettings and mounts the node record and file routes.
func Bootstrap(cfg Config) (*Server, error) {
	store, err := Open(cfg)
	if err != nil {
		return nil, err
	}
	server, err := NewServer(store, cfg.Getenv)
	if err != nil {
		_ = store.Close()
		return nil, err
	}
	return server, nil
}

// NewServer builds the handler engine on an already open node database. The
// store stays owned by the caller; Server.Close closes it through the returned
// server only when the server was built by Bootstrap.
func NewServer(store *Store, getenv func(string) string) (*Server, error) {
	if store == nil {
		return nil, errors.New("node server requires an open store")
	}
	if getenv == nil {
		getenv = os.Getenv
	}
	api, err := moduleapi.Bootstrap(moduleapi.BootstrapOptions{
		Mode:         moduleapi.ExternalDatabase,
		LoadSettings: func() error { return loadSettings(getenv) },
		OpenDatabase: func() (*gorm.DB, error) { return store.DB(), nil },
		ResolveUser:  resolveNodeUser,
		Mount:        mountNodeRoutes,
		// The node store reports a concrete error before this, but keep the
		// message explicit if a future opener yields no handle.
		DatabaseInitError: "node database init failed",
	})
	if err != nil {
		return nil, err
	}
	return &Server{api: api, store: store}, nil
}

// Store returns the node database the server reads.
func (s *Server) Store() *Store {
	return s.store
}

// Serve routes one HTTP action through the node engine. The response keeps the
// status, content type, headers and bytes the relocated handler produced.
func (s *Server) Serve(ctx context.Context, params moduleapi.Params) moduleapi.Response {
	return s.api.Serve(ctx, params)
}

// Close closes the node database.
func (s *Server) Close() error {
	if s == nil || s.store == nil {
		return nil
	}
	return s.store.Close()
}

// mountNodeRoutes mounts the routes the node module serves. The ingress,
// certificate import, auto-cert and HTTPS onboarding routes stay
// controller-side: they own certificate materials and the ingress apply queue.
func mountNodeRoutes(api *gin.RouterGroup) {
	sites.RegisterNodeHTTP(api)
	streams.RegisterNodeHTTP(api)
	snippetapi.RegisterNodeHTTP(api)
	accesslist.RegisterNodeHTTP(api)
	configapi.RegisterNodeHTTP(api)
	template.RegisterNodeHTTP(api)
	upstream.RegisterNodeHTTP(api)
}

// resolveNodeUser reconstructs the authenticated caller of a dispatched
// request. A node database has no users table (users stay controller-owned),
// so the module keeps the forwarded id and uses a stable synthetic name for the
// audit strings the file handlers record. No authorization decision is made
// here: the controller authenticated the caller before it dispatched the
// request.
func resolveNodeUser(id uint64) (*model.User, error) {
	if id == 0 {
		return nil, errors.New("invalid caller")
	}
	return &model.User{
		Model: model.Model{ID: id},
		Name:  fmt.Sprintf("nginx-management-node:%d", id),
	}, nil
}
