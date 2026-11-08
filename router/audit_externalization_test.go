//go:build unembed

package router

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/builtinmodules"
	"github.com/0xJacky/Nginx-UI/internal/moduleaudit"
	auditmodule "github.com/0xJacky/Nginx-UI/internal/modules/audit"
	"github.com/0xJacky/Nginx-UI/internal/storage"
	"github.com/0xJacky/Nginx-UI/internal/storageapi"
	internaluser "github.com/0xJacky/Nginx-UI/internal/user"
	"github.com/stretchr/testify/require"
	cosyRouter "github.com/uozi-tech/cosy/router"
)

type auditTestEnvironment struct {
	token string
}

// setupAuditExternalization prepares the database, the core-owned audit trail
// and the audit artifact. A real core runs auditmodule.Bootstrap from the
// kernel; tests call the same entry point because they do not boot the kernel.
func setupAuditExternalization(t *testing.T) *auditTestEnvironment {
	t.Helper()
	t.Setenv("NGINX_UI_AUDIT_PATH", filepath.Join(t.TempDir(), "audit.jsonl"))
	t.Setenv("NGINX_UI_MODULE_AUDIT_PATH", filepath.Join(t.TempDir(), "module-audit.jsonl"))
	require.NoError(t, auditmodule.Bootstrap())
	t.Cleanup(func() { auditmodule.SetEnabled(false) })

	currentUser := setupRouterTestEnvironment(t)
	payload, err := internaluser.GenerateJWT(currentUser)
	require.NoError(t, err)
	InstallArtifactModule(t, "audit")
	return &auditTestEnvironment{token: payload.Token}
}

// auditRequest re-initializes the router for every call, like the notify
// matrix does, so an asynchronous audit callback cannot retain a pooled Gin
// context from an earlier request.
func auditRequest(t *testing.T, method, path, token string) *httptest.ResponseRecorder {
	t.Helper()
	cosyRouter.Init()
	InitRouter()
	request := httptest.NewRequest(method, path, nil)
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	response := httptest.NewRecorder()
	cosyRouter.GetEngine().ServeHTTP(response, request)
	return response
}

func nonEmptyLines(body string) []string {
	lines := make([]string, 0)
	for _, line := range strings.Split(body, "\n") {
		if strings.TrimSpace(line) != "" {
			lines = append(lines, line)
		}
	}
	return lines
}

// TestAuditModuleIsListedAsAnExternalModule checks that the Plugin Host reports
// the audit artifact instead of a builtin.
func TestAuditModuleIsListedAsAnExternalModule(t *testing.T) {
	env := setupAuditExternalization(t)
	for _, module := range builtinmodules.All() {
		require.NotEqual(t, "audit", module.Manifest().Name, "audit is still compiled into the core")
	}

	response := auditRequest(t, http.MethodGet, "/api/plugins", env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	var payload struct {
		Plugins []struct {
			Manifest struct {
				Name         string   `json:"name"`
				Builtin      bool     `json:"builtin"`
				Permissions  []string `json:"permissions"`
				Capabilities []string `json:"capabilities"`
				LegacyRoutes []struct {
					Prefix string `json:"prefix"`
				} `json:"legacy_routes"`
			} `json:"manifest"`
			Enabled bool `json:"enabled"`
		} `json:"plugins"`
	}
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &payload))
	found := false
	for _, plugin := range payload.Plugins {
		if plugin.Manifest.Name != "audit" {
			continue
		}
		found = true
		require.False(t, plugin.Manifest.Builtin, "audit is still compiled into the core")
		require.True(t, plugin.Enabled)
		require.Contains(t, plugin.Manifest.Permissions, "http")
		require.Contains(t, plugin.Manifest.Permissions, "database")
		require.Contains(t, plugin.Manifest.Capabilities, "store:audit/events")
		require.Contains(t, plugin.Manifest.Capabilities, "store:audit/module-actions")
		prefixes := make([]string, 0, len(plugin.Manifest.LegacyRoutes))
		for _, route := range plugin.Manifest.LegacyRoutes {
			prefixes = append(prefixes, route.Prefix)
		}
		require.Equal(t, []string{"/api/audit"}, prefixes)
	}
	require.True(t, found, "the audit artifact is not registered")
}

// TestAuditRoutesThroughArtifact covers authentication, the builtin response
// shapes, the filters and the invalid-since error.
func TestAuditRoutesThroughArtifact(t *testing.T) {
	env := setupAuditExternalization(t)
	now := time.Now().UTC()
	auditmodule.Record(auditmodule.Entry{
		Time: now.Add(-time.Minute), RequestID: "req-old", UserID: "1", IP: "127.0.0.1",
		Method: "POST", Path: "/api/sites", Status: "201", Latency: "10ms",
	})
	auditmodule.Record(auditmodule.Entry{
		Time: now, RequestID: "req-new", UserID: "2", IP: "127.0.0.2",
		Method: "DELETE", Path: "/api/certs/1", Status: "204", Latency: "8ms",
	})
	moduleaudit.Record("dns-node", "dns.records.list")

	response := auditRequest(t, http.MethodGet, "/api/audit/events?limit=10", env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	var events struct {
		Events []auditmodule.Entry `json:"events"`
	}
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &events))
	require.Len(t, events.Events, 2)
	require.Equal(t, "DELETE", events.Events[0].Method)
	require.Equal(t, "req-new", events.Events[0].RequestID)
	require.Equal(t, "127.0.0.2", events.Events[0].IP)
	require.Equal(t, "1", events.Events[1].UserID)

	response = auditRequest(t, http.MethodGet, "/api/audit/events?method=POST", env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &events))
	require.Len(t, events.Events, 1)
	require.Equal(t, "/api/sites", events.Events[0].Path)

	since := time.Now().Add(-90 * time.Second).Format(time.RFC3339)
	response = auditRequest(t, http.MethodGet, "/api/audit/events?"+url.Values{"since": {since}}.Encode(), env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &events))
	require.Len(t, events.Events, 2)

	response = auditRequest(t, http.MethodGet, "/api/audit/events?since=yesterday", env.token)
	require.Equal(t, http.StatusBadRequest, response.Code, response.Body.String())
	require.JSONEq(t, `{"message":"since must be RFC 3339"}`, response.Body.String())

	response = auditRequest(t, http.MethodGet, "/api/audit/module-actions?limit=10", env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	var audits struct {
		Audits []moduleaudit.Entry `json:"audits"`
	}
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &audits))
	require.Len(t, audits.Audits, 1)
	require.Equal(t, "dns.records.list", audits.Audits[0].Action)
	require.Equal(t, "dns-node", audits.Audits[0].Module)
}

// TestAuditExportFormats keeps the builtin filenames, headers and cap.
func TestAuditExportFormats(t *testing.T) {
	env := setupAuditExternalization(t)
	now := time.Now().UTC()
	auditmodule.Record(auditmodule.Entry{
		Time: now.Add(-time.Minute), RequestID: "req-old", Method: "POST", Path: "/api/sites", Status: "201",
	})
	auditmodule.Record(auditmodule.Entry{
		Time: now, RequestID: "req-new", Method: "GET", Path: "/api/settings", Status: "200",
	})
	filename := "audit-" + time.Now().UTC().Format("20060102")

	response := auditRequest(t, http.MethodGet, "/api/audit/events/export?format=csv&method=POST", env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Contains(t, response.Header().Get("Content-Type"), "text/csv")
	require.Equal(t, `attachment; filename="`+filename+`.csv"`, response.Header().Get("Content-Disposition"))
	body := response.Body.String()
	require.Contains(t, body, "time,request_id,user_id,ip,method,path,status,latency")
	require.Contains(t, body, "/api/sites")
	require.NotContains(t, body, "/api/settings")

	response = auditRequest(t, http.MethodGet, "/api/audit/events/export", env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, "application/x-ndjson", response.Header().Get("Content-Type"))
	require.Equal(t, `attachment; filename="`+filename+`.jsonl"`, response.Header().Get("Content-Disposition"))
	require.Len(t, nonEmptyLines(response.Body.String()), 2)

	response = auditRequest(t, http.MethodGet, "/api/audit/events/export?format=csv&since=yesterday", env.token)
	require.Equal(t, http.StatusBadRequest, response.Code, response.Body.String())
}

// TestAuditExportCap keeps the 10000-entry truncation cap.
func TestAuditExportCap(t *testing.T) {
	env := setupAuditExternalization(t)
	now := time.Now().UTC()
	for index := 0; index < 10005; index++ {
		auditmodule.Record(auditmodule.Entry{Time: now, Method: "POST", Path: "/api/cap", Status: "200"})
	}

	response := auditRequest(t, http.MethodGet, "/api/audit/events/export", env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Len(t, nonEmptyLines(response.Body.String()), 10000)
}

// TestAuditRoutesRejectAnonymousAndInvalidTokens keeps the authentication
// boundary of the migrated prefix.
func TestAuditRoutesRejectAnonymousAndInvalidTokens(t *testing.T) {
	setupAuditExternalization(t)
	for _, token := range []string{"", "not-a-valid-credential"} {
		for _, path := range []string{
			"/api/audit/events",
			"/api/audit/events/export",
			"/api/audit/module-actions",
		} {
			response := auditRequest(t, http.MethodGet, path, token)
			require.Equal(t, http.StatusForbidden, response.Code, "%s: %s", path, response.Body.String())
			require.JSONEq(t, `{"message":"Authorization failed"}`, response.Body.String())
		}
	}
}

// TestAuditProviderRejectsWrites proves the artifact cannot write audit records
// through the storage gateway.
func TestAuditProviderRejectsWrites(t *testing.T) {
	setupAuditExternalization(t)
	broker := storage.DefaultBroker()
	broker.Grant("audit-writer-attempt", auditmodule.EventsCollection)
	client, err := broker.Client("audit-writer-attempt", []storageapi.Collection{auditmodule.EventsCollection})
	require.NoError(t, err)

	_, err = client.Put(context.Background(), storageapi.Record{
		Collection: auditmodule.EventsCollection, Data: json.RawMessage(`{"method":"POST"}`),
	})
	requireStorageCode(t, err, storageapi.CodeUnsupported)
	err = client.Delete(context.Background(), auditmodule.EventsCollection, "0", nil)
	requireStorageCode(t, err, storageapi.CodeUnsupported)
}

func requireStorageCode(t *testing.T, err error, code string) {
	t.Helper()
	var storageErr *storageapi.Error
	require.True(t, errors.As(err, &storageErr), "expected a storage error, got %v", err)
	require.Equal(t, code, storageErr.Code)
}

// TestAuditModuleLifecycle covers disable, enable, remove, purge and reinstall.
// The artifact serves the migrated prefix; a missing artifact is a 404 rather
// than a fallback to a compiled handler.
func TestAuditModuleLifecycle(t *testing.T) {
	env := setupAuditExternalization(t)
	eventsStatus := func() int {
		return auditRequest(t, http.MethodGet, "/api/audit/events", env.token).Code
	}
	require.Equal(t, http.StatusOK, eventsStatus())

	response := auditRequest(t, http.MethodPost, "/api/plugins/audit/disable", env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, http.StatusNotFound, eventsStatus())

	response = auditRequest(t, http.MethodPost, "/api/plugins/audit/enable", env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, http.StatusOK, eventsStatus())

	response = auditRequest(t, http.MethodDelete, "/api/plugins/audit", env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, http.StatusNotFound, eventsStatus())
	response = auditRequest(t, http.MethodGet, "/api/audit/module-actions", env.token)
	require.Equal(t, http.StatusNotFound, response.Code, response.Body.String())

	InstallArtifactModule(t, "audit")
	require.Equal(t, http.StatusOK, eventsStatus())

	response = auditRequest(t, http.MethodDelete, "/api/plugins/audit?purge=true", env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, http.StatusNotFound, eventsStatus())

	InstallArtifactModule(t, "audit")
	require.Equal(t, http.StatusOK, eventsStatus())
}

// TestAuditRecordingSurvivesModuleRemoval proves request recording is
// core-owned: a mutating request is recorded while the artifact is uninstalled,
// and the trail is readable again after reinstalling it.
func TestAuditRecordingSurvivesModuleRemoval(t *testing.T) {
	env := setupAuditExternalization(t)
	UninstallArtifactModule(t, "audit")
	require.True(t, auditmodule.Enabled(), "recording must not follow the module lifecycle")
	require.Equal(t, http.StatusNotFound, auditRequest(t, http.MethodGet, "/api/audit/events", env.token).Code)

	// Re-removing an already removed module succeeds and is a mutating
	// request, so the core audit middleware records it with no artifact
	// installed.
	response := auditRequest(t, http.MethodDelete, "/api/plugins/audit", env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	// The audit callback runs asynchronously after the request, so wait for the
	// entry instead of assuming it was written before the next request.
	require.Eventually(t, func() bool {
		entries := auditmodule.List(50, auditmodule.Filter{Path: "/api/plugins/audit"})
		for _, entry := range entries {
			if entry.Method == http.MethodDelete {
				return true
			}
		}
		return false
	}, 5*time.Second, 20*time.Millisecond, "the core did not record a request while the audit artifact was removed")

	InstallArtifactModule(t, "audit")
	response = auditRequest(t, http.MethodGet, "/api/audit/events?limit=50", env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	var events struct {
		Events []auditmodule.Entry `json:"events"`
	}
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &events))
	found := false
	for _, event := range events.Events {
		if event.Path == "/api/plugins/audit" && event.Method == http.MethodDelete {
			found = true
		}
	}
	require.True(t, found, "the trail lost the request recorded while the artifact was removed")
}
