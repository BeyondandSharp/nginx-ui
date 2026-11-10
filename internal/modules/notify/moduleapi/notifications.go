package moduleapi

import (
	"context"
	"encoding/json"
	"github.com/0xJacky/Nginx-UI/internal/modulekit"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/storageapi"
)

// notificationEntry is the provider payload of one notify/notifications
// record. It mirrors encode() in internal/modules/notify/store/provider.go.
type notificationEntry struct {
	Type      int       `json:"type"`
	Title     string    `json:"title"`
	Content   string    `json:"content"`
	URL       string    `json:"url"`
	Details   any       `json:"details,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// notification is the cosy wire form of model.Notification as the builtin
// handlers returned it. updated_at stays zero because the provider payload
// does not carry it, matching the builtin read path.
type notification struct {
	ID        uint64    `json:"id"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	Type      int       `json:"type"`
	Title     string    `json:"title"`
	Content   string    `json:"content"`
	URL       string    `json:"url"`
	Details   any       `json:"details"`
}

func decodeNotification(record storageapi.Record) (notification, error) {
	var entry notificationEntry
	if err := json.Unmarshal(record.Data, &entry); err != nil {
		return notification{}, err
	}
	id, err := strconv.ParseUint(record.ID, 10, 64)
	if err != nil {
		return notification{}, err
	}
	return notification{
		ID:        id,
		CreatedAt: entry.CreatedAt,
		Type:      entry.Type,
		Title:     entry.Title,
		Content:   entry.Content,
		URL:       entry.URL,
		Details:   entry.Details,
	}, nil
}

// notificationQuery builds the provider filter. The provider understands the
// type field only.
func notificationQuery(values url.Values) storageapi.Query {
	query := storageapi.Query{Collection: NotificationCollection}
	raw := values.Get("type")
	if raw == "" {
		return query
	}
	where, err := json.Marshal(map[string]any{"type": castInt(raw)})
	if err != nil {
		return query
	}
	query.Where = where
	return query
}

// listNotifications keeps the cosy page-number response while reading through
// the provider: count the type filter, then walk its cursor pages for the
// requested offset.
func (s *Server) listNotifications(ctx context.Context, values url.Values) Response {
	page, pageSize := pagination(values)
	query := notificationQuery(values)
	total, err := s.store.Count(ctx, query)
	if err != nil {
		return storageErrorResponse(err)
	}
	notifications, err := fetchPage(ctx, s.store, query, page, pageSize, decodeNotification)
	if err != nil {
		return storageErrorResponse(err)
	}
	return modulekit.JSONResponse(http.StatusOK, dataList{
		Data: notifications,
		Pagination: paginationPayload{
			Total: total, PerPage: pageSize, CurrentPage: page,
			TotalPages: totalPages(total, pageSize),
		},
	})
}

func (s *Server) getNotification(ctx context.Context, id string) Response {
	record, err := s.store.Get(ctx, NotificationCollection, id)
	if err != nil {
		return storageErrorResponse(err)
	}
	item, err := decodeNotification(record)
	if err != nil {
		return storageErrorResponse(err)
	}
	return modulekit.JSONResponse(http.StatusOK, item)
}

func (s *Server) deleteNotification(ctx context.Context, id string) Response {
	if err := s.store.Delete(ctx, NotificationCollection, id, nil); err != nil {
		return storageErrorResponse(err)
	}
	return modulekit.NoContentResponse()
}

// deleteAllNotifications walks the provider pages and deletes every record,
// like notifystore.DeleteAll. The SQLite auto-increment reset the builtin
// handler performed is database-specific and stays out of the artifact.
func (s *Server) deleteAllNotifications(ctx context.Context) Response {
	for {
		page, err := s.store.List(ctx, storageapi.Query{Collection: NotificationCollection, Limit: storageapi.MaxLimit})
		if err != nil {
			return storageErrorResponse(err)
		}
		if len(page.Records) == 0 {
			return modulekit.JSONResponse(http.StatusOK, map[string]string{"message": "ok"})
		}
		for _, record := range page.Records {
			if err := s.store.Delete(ctx, NotificationCollection, record.ID, nil); err != nil {
				return storageErrorResponse(err)
			}
		}
	}
}
