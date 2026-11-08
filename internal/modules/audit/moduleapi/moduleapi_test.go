package moduleapi_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/moduleaudit"
	auditmodule "github.com/0xJacky/Nginx-UI/internal/modules/audit"
	"github.com/0xJacky/Nginx-UI/internal/modules/audit/moduleapi"
	"github.com/0xJacky/Nginx-UI/internal/storage"
	"github.com/stretchr/testify/require"
)

const testModule = "audit"

// newTestServer builds an in-process storage broker with the grants the audit
// manifest declares and records into temporary audit files.
func newTestServer(t *testing.T) *moduleapi.Server {
	t.Helper()
	t.Setenv("NGINX_UI_AUDIT_PATH", filepath.Join(t.TempDir(), "audit.jsonl"))
	t.Setenv("NGINX_UI_MODULE_AUDIT_PATH", filepath.Join(t.TempDir(), "module-audit.jsonl"))
	enableRecording(t)

	broker := storage.NewBroker()
	require.NoError(t, broker.Register(auditmodule.NewProvider()))
	broker.Grant(testModule, auditmodule.EventsCollection, auditmodule.ModuleActionsCollection)
	client, err := broker.Client(testModule, nil)
	require.NoError(t, err)
	return moduleapi.New(client)
}

// enableRecording pins the process-wide recording switch for one test, because
// the core audit middleware owns it in production.
func enableRecording(t *testing.T) {
	t.Helper()
	auditmodule.SetEnabled(true)
	t.Cleanup(func() { auditmodule.SetEnabled(false) })
}

func serve(t *testing.T, server *moduleapi.Server, method, path, query string) moduleapi.Response {
	t.Helper()
	return server.Serve(context.Background(), moduleapi.Params{
		Method: method, Path: path, Query: query,
	})
}

func decodeEvents(t *testing.T, response moduleapi.Response) []map[string]any {
	t.Helper()
	require.Equal(t, http.StatusOK, response.Status, string(response.Body))
	var payload struct {
		Events []map[string]any `json:"events"`
	}
	require.NoError(t, json.Unmarshal(response.Body, &payload))
	return payload.Events
}

func seedEvents(t *testing.T) {
	t.Helper()
	now := time.Now().UTC()
	auditmodule.Record(auditmodule.Entry{
		Time: now.Add(-2 * time.Minute), RequestID: "req-1", UserID: "1", IP: "127.0.0.1",
		Method: "POST", Path: "/api/sites", Status: "201", Latency: "12ms",
	})
	auditmodule.Record(auditmodule.Entry{
		Time: now.Add(-time.Minute), RequestID: "req-2", UserID: "2", IP: "127.0.0.2",
		Method: "GET", Path: "/api/settings", Status: "200", Latency: "3ms",
	})
	auditmodule.Record(auditmodule.Entry{
		Time: now, RequestID: "req-3", UserID: "1", IP: "127.0.0.3",
		Method: "DELETE", Path: "/api/certs/1", Status: "204", Latency: "8ms",
	})
}

func TestEventListKeepsBuiltinShapeAndFilters(t *testing.T) {
	server := newTestServer(t)
	seedEvents(t)

	events := decodeEvents(t, serve(t, server, http.MethodGet, "/api/audit/events", "limit=2"))
	require.Len(t, events, 2)
	require.Equal(t, "DELETE", events[0]["method"])
	require.Equal(t, "/api/certs/1", events[0]["path"])
	require.Equal(t, "req-3", events[0]["request_id"])
	require.Equal(t, "GET", events[1]["method"])

	events = decodeEvents(t, serve(t, server, http.MethodGet, "/api/audit/events", "method=post"))
	require.Len(t, events, 1)
	require.Equal(t, "/api/sites", events[0]["path"])

	events = decodeEvents(t, serve(t, server, http.MethodGet, "/api/audit/events", "user_id=1"))
	require.Len(t, events, 2)

	events = decodeEvents(t, serve(t, server, http.MethodGet, "/api/audit/events", "path=settings"))
	require.Len(t, events, 1)

	since := time.Now().Add(-90 * time.Second).Format(time.RFC3339)
	events = decodeEvents(t, serve(t, server, http.MethodGet, "/api/audit/events", url.Values{"since": {since}}.Encode()))
	require.Len(t, events, 2)

	// A limit outside 1..1000 falls back to the builtin default of 100.
	require.Len(t, decodeEvents(t, serve(t, server, http.MethodGet, "/api/audit/events", "limit=5000")), 3)

	// A malformed since keeps the builtin 400 body.
	response := serve(t, server, http.MethodGet, "/api/audit/events", "since=yesterday")
	require.Equal(t, http.StatusBadRequest, response.Status)
	require.JSONEq(t, `{"message":"since must be RFC 3339"}`, string(response.Body))
}

func TestExportJSONLAndCSV(t *testing.T) {
	server := newTestServer(t)
	seedEvents(t)
	filename := "audit-" + time.Now().UTC().Format("20060102")

	response := serve(t, server, http.MethodGet, "/api/audit/events/export", "format=csv&method=POST")
	require.Equal(t, http.StatusOK, response.Status, string(response.Body))
	require.Equal(t, "text/csv; charset=utf-8", response.ContentType)
	require.Equal(t, `attachment; filename="`+filename+`.csv"`, response.Headers["Content-Disposition"])
	body := string(response.Body)
	require.Contains(t, body, "time,request_id,user_id,ip,method,path,status,latency")
	require.Contains(t, body, "/api/sites")
	require.NotContains(t, body, "/api/settings")

	response = serve(t, server, http.MethodGet, "/api/audit/events/export", "")
	require.Equal(t, http.StatusOK, response.Status, string(response.Body))
	require.Equal(t, "application/x-ndjson", response.ContentType)
	require.Equal(t, `attachment; filename="`+filename+`.jsonl"`, response.Headers["Content-Disposition"])
	lines := nonEmptyLines(bodyOf(response))
	require.Len(t, lines, 3)
	var first auditmodule.Entry
	require.NoError(t, json.Unmarshal([]byte(lines[0]), &first))
	require.Equal(t, "DELETE", first.Method)
}

// TestExportCapsAt10000 keeps the builtin truncation cap.
func TestExportCapsAt10000(t *testing.T) {
	server := newTestServer(t)
	now := time.Now().UTC()
	for index := 0; index < 10005; index++ {
		auditmodule.Record(auditmodule.Entry{
			Time: now, Method: "POST", Path: "/api/cap", UserID: "1", Status: "200",
		})
	}

	response := serve(t, server, http.MethodGet, "/api/audit/events/export", "")
	require.Equal(t, http.StatusOK, response.Status)
	require.Len(t, nonEmptyLines(bodyOf(response)), moduleapi.MaxExportEntries)
}

func TestModuleActionsKeepBuiltinShape(t *testing.T) {
	server := newTestServer(t)
	moduleaudit.Record("dns-node", "dns.records.list")
	moduleaudit.Record("acme-node", "acme.issue")

	response := serve(t, server, http.MethodGet, "/api/audit/module-actions", "limit=10")
	require.Equal(t, http.StatusOK, response.Status, string(response.Body))
	var payload struct {
		Audits []moduleaudit.Entry `json:"audits"`
	}
	require.NoError(t, json.Unmarshal(response.Body, &payload))
	require.Len(t, payload.Audits, 2)
	require.Equal(t, "acme.issue", payload.Audits[0].Action)
	require.Equal(t, "dns-node", payload.Audits[1].Module)

	// A missing limit keeps the builtin default of 100 and does not change the
	// response shape.
	require.Contains(t, string(serve(t, server, http.MethodGet, "/api/audit/module-actions", "").Body), `"audits"`)
}

func TestUnknownRoutesAnswerNotFound(t *testing.T) {
	server := newTestServer(t)
	for _, target := range []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/api/audit/unknown"},
		{http.MethodPost, "/api/audit/events"},
		{http.MethodGet, "/api/audit/events/exported"},
	} {
		response := serve(t, server, target.method, target.path, "")
		require.Equal(t, http.StatusNotFound, response.Status, "%s %s", target.method, target.path)
	}
}

func bodyOf(response moduleapi.Response) string {
	return string(response.Body)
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
