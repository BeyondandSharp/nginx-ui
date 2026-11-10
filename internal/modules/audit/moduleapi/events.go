package moduleapi

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"github.com/0xJacky/Nginx-UI/internal/modulekit"
	"net/http"
	"net/url"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/storageapi"
)

// eventEntry is the provider payload of one audit/events record. It mirrors
// Entry in internal/modules/audit/store.go, which the builtin handlers returned.
type eventEntry struct {
	Time      time.Time `json:"time"`
	RequestID string    `json:"request_id,omitempty"`
	UserID    string    `json:"user_id,omitempty"`
	IP        string    `json:"ip,omitempty"`
	Method    string    `json:"method"`
	Path      string    `json:"path"`
	Status    string    `json:"status,omitempty"`
	Latency   string    `json:"latency,omitempty"`
}

// eventWhere is the provider-side filter. An empty field matches everything.
// The core interprets method case-insensitively and path as a substring.
type eventWhere struct {
	Method string `json:"method,omitempty"`
	UserID string `json:"user_id,omitempty"`
	Path   string `json:"path,omitempty"`
	Since  string `json:"since,omitempty"`
}

// eventQuery validates the filters and builds the provider query. A malformed
// since value answers the same 400 shape the builtin handler produced before
// any storage request is made.
func eventQuery(values url.Values) (storageapi.Query, *Response) {
	query := storageapi.Query{Collection: EventsCollection}
	where := eventWhere{
		Method: values.Get("method"),
		UserID: values.Get("user_id"),
		Path:   values.Get("path"),
	}
	if since := values.Get("since"); since != "" {
		if _, err := time.Parse(time.RFC3339, since); err != nil {
			response := modulekit.JSONResponse(http.StatusBadRequest, map[string]string{
				"message": "since must be RFC 3339",
			})
			return query, &response
		}
		where.Since = since
	}
	if where == (eventWhere{}) {
		return query, nil
	}
	raw, err := json.Marshal(where)
	if err != nil {
		response := modulekit.ErrorResponse(http.StatusInternalServerError, err.Error())
		return query, &response
	}
	query.Where = raw
	return query, nil
}

// listEvents keeps the {"events":[...]} shape, newest first.
func (s *Server) listEvents(ctx context.Context, values url.Values) Response {
	query, invalid := eventQuery(values)
	if invalid != nil {
		return *invalid
	}
	events, err := fetchEntries[eventEntry](ctx, s.store, query, limitFromQuery(values))
	if err != nil {
		return storageErrorResponse(err)
	}
	return modulekit.JSONResponse(http.StatusOK, map[string]any{"events": events})
}

// exportEvents downloads the matching entries as JSONL (default) or CSV, capped
// at MaxExportEntries like the builtin handler.
func (s *Server) exportEvents(ctx context.Context, values url.Values) Response {
	query, invalid := eventQuery(values)
	if invalid != nil {
		return *invalid
	}
	events, err := fetchEntries[eventEntry](ctx, s.store, query, MaxExportEntries)
	if err != nil {
		return storageErrorResponse(err)
	}
	filename := fmt.Sprintf("audit-%s", time.Now().UTC().Format("20060102"))
	switch values.Get("format") {
	case "csv":
		return exportCSV(events, filename)
	default:
		return exportJSONL(events, filename)
	}
}

// exportCSV keeps the builtin header row and column order.
func exportCSV(events []eventEntry, filename string) Response {
	var buffer bytes.Buffer
	writer := csv.NewWriter(&buffer)
	_ = writer.Write([]string{
		"time", "request_id", "user_id", "ip", "method", "path", "status", "latency",
	})
	for _, entry := range events {
		_ = writer.Write([]string{
			entry.Time.UTC().Format(time.RFC3339), entry.RequestID, entry.UserID, entry.IP,
			entry.Method, entry.Path, entry.Status, entry.Latency,
		})
	}
	writer.Flush()
	return Response{
		Status:      http.StatusOK,
		ContentType: "text/csv; charset=utf-8",
		Headers: map[string]string{
			"Content-Disposition": fmt.Sprintf("attachment; filename=%q", filename+".csv"),
		},
		Body: buffer.Bytes(),
	}
}

// exportJSONL keeps the builtin Content-Type and one JSON object per line.
func exportJSONL(events []eventEntry, filename string) Response {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	for _, entry := range events {
		_ = encoder.Encode(entry)
	}
	return Response{
		Status:      http.StatusOK,
		ContentType: "application/x-ndjson",
		Headers: map[string]string{
			"Content-Disposition": fmt.Sprintf("attachment; filename=%q", filename+".jsonl"),
		},
		Body: buffer.Bytes(),
	}
}
