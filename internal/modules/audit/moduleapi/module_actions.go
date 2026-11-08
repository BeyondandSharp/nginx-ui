package moduleapi

import (
	"context"
	"net/http"
	"net/url"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/storageapi"
)

// moduleActionEntry is the provider payload of one audit/module-actions
// record. It mirrors moduleaudit.Entry in internal/moduleaudit/audit.go.
type moduleActionEntry struct {
	Time   time.Time `json:"time"`
	Module string    `json:"module"`
	Action string    `json:"action"`
}

// listModuleActions keeps the {"audits":[...]} shape, newest first.
func (s *Server) listModuleActions(ctx context.Context, values url.Values) Response {
	query := storageapi.Query{Collection: ModuleActionsCollection}
	actions, err := fetchEntries[moduleActionEntry](ctx, s.store, query, limitFromQuery(values))
	if err != nil {
		return storageErrorResponse(err)
	}
	return jsonResponse(http.StatusOK, map[string]any{"audits": actions})
}
