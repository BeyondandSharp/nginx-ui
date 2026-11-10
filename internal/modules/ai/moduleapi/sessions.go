package moduleapi

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/0xJacky/Nginx-UI/internal/modulekit"
	"net/http"
	"net/url"
	"path/filepath"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/storageapi"
	"github.com/sashabaranov/go-openai"
)

// session is the JSON shape the builtin handlers returned for an LLM session.
type session struct {
	ID           int                            `json:"id"`
	SessionID    string                         `json:"session_id"`
	Title        string                         `json:"title"`
	Path         string                         `json:"path"`
	Messages     []openai.ChatCompletionMessage `json:"messages"`
	MessageCount int                            `json:"message_count"`
	IsActive     bool                           `json:"is_active"`
	CreatedAt    time.Time                      `json:"created_at"`
	UpdatedAt    time.Time                      `json:"updated_at"`
}

type createSessionPayload struct {
	Title string `json:"title"`
	Path  string `json:"path"`
	Type  string `json:"type"`
}

type updateSessionPayload struct {
	Title    string                         `json:"title,omitempty"`
	Messages []openai.ChatCompletionMessage `json:"messages,omitempty"`
	IsActive *bool                          `json:"is_active,omitempty"`
}

type sessionFilter struct {
	Type string `json:"type"`
	Path string `json:"path"`
}

func (s *Server) listSessions(ctx context.Context, values url.Values) Response {
	filter := sessionFilter{}
	if assistantType := values.Get("type"); assistantType != "" {
		filter.Type = assistantType
	} else if path := decodePathParam(values.Get("path")); path != "" {
		if pathIsRejected(path) {
			return messageResponse(http.StatusForbidden, "path is not under the nginx conf path")
		}
		filter.Path = path
	}
	sessions, err := s.allSessions(ctx, filter)
	if err != nil {
		return storageErrorResponse(err)
	}
	return modulekit.JSONResponse(http.StatusOK, sessions)
}

func (s *Server) getSession(ctx context.Context, id string) Response {
	record, err := s.store.Get(ctx, SessionsCollection, id)
	if err != nil {
		return storageErrorResponse(err)
	}
	item, err := decodeSession(record)
	if err != nil {
		return storageErrorResponse(err)
	}
	return modulekit.JSONResponse(http.StatusOK, item)
}

func (s *Server) createSession(ctx context.Context, body string) Response {
	var payload createSessionPayload
	if response := bindJSON(body, &payload); response != nil {
		return *response
	}
	if payload.Title == "" {
		return validationError("Title", "Title is a required field")
	}
	sessionPath := payload.Path
	if payload.Type == "terminal" {
		sessionPath = TerminalAssistantPath
	} else if sessionPath != "" && pathIsRejected(sessionPath) {
		return messageResponse(http.StatusForbidden, "path is not under the nginx conf path")
	}

	s.deactivatePath(ctx, sessionPath, "")
	record, err := s.putSession(ctx, storageapi.Record{
		Collection: SessionsCollection,
		Data: mustJSON(session{
			Title: payload.Title, Path: sessionPath,
			Messages: []openai.ChatCompletionMessage{}, IsActive: true,
		}),
	})
	if err != nil {
		return storageErrorResponse(err)
	}
	item, err := decodeSession(record)
	if err != nil {
		return storageErrorResponse(err)
	}
	return modulekit.JSONResponse(http.StatusOK, item)
}

func (s *Server) updateSession(ctx context.Context, id string, body string) Response {
	var payload updateSessionPayload
	if response := bindJSON(body, &payload); response != nil {
		return *response
	}
	record, err := s.store.Get(ctx, SessionsCollection, id)
	if err != nil {
		return storageErrorResponse(err)
	}
	item, err := decodeSession(record)
	if err != nil {
		return storageErrorResponse(err)
	}
	if payload.Title != "" {
		item.Title = payload.Title
	}
	if payload.Messages != nil {
		item.Messages = payload.Messages
		item.MessageCount = len(payload.Messages)
	}
	if payload.IsActive != nil {
		item.IsActive = *payload.IsActive
		if *payload.IsActive {
			s.deactivatePath(ctx, item.Path, id)
		}
	}
	updated, err := s.putSession(ctx, storageapi.Record{
		ID: id, Collection: SessionsCollection, Version: record.Version, Data: mustJSON(item),
	})
	if err != nil {
		return storageErrorResponse(err)
	}
	result, err := decodeSession(updated)
	if err != nil {
		return storageErrorResponse(err)
	}
	return modulekit.JSONResponse(http.StatusOK, result)
}

func (s *Server) deleteSession(ctx context.Context, id string) Response {
	if err := s.store.Delete(ctx, SessionsCollection, id, nil); err != nil {
		if storageNotFound(err) {
			return modulekit.JSONResponse(http.StatusNotFound, map[string]any{"message": "Session not found"})
		}
		return storageErrorResponse(err)
	}
	return modulekit.JSONResponse(http.StatusOK, map[string]any{"message": "Session deleted successfully"})
}

func (s *Server) duplicateSession(ctx context.Context, id string) Response {
	record, err := s.store.Get(ctx, SessionsCollection, id)
	if err != nil {
		return storageErrorResponse(err)
	}
	original, err := decodeSession(record)
	if err != nil {
		return storageErrorResponse(err)
	}
	copySession := original
	copySession.ID = 0
	copySession.SessionID = ""
	copySession.Title = original.Title + " (Copy)"
	created, err := s.putSession(ctx, storageapi.Record{
		Collection: SessionsCollection, Data: mustJSON(copySession),
	})
	if err != nil {
		return storageErrorResponse(err)
	}
	item, err := decodeSession(created)
	if err != nil {
		return storageErrorResponse(err)
	}
	return modulekit.JSONResponse(http.StatusOK, item)
}

// getSessionByPath is the compatibility endpoint over the file-based session
// storage. It returns the session of the path, creating it on first use.
func (s *Server) getSessionByPath(ctx context.Context, values url.Values) Response {
	path := decodePathParam(values.Get("path"))
	if pathIsRejected(path) {
		return messageResponse(http.StatusForbidden, "path is not under the nginx conf path")
	}
	record, err := s.sessionByPath(ctx, path)
	if err != nil {
		return storageErrorResponse(err)
	}
	item, err := decodeSession(record)
	if err != nil {
		return storageErrorResponse(err)
	}
	return modulekit.JSONResponse(http.StatusOK, map[string]any{
		"name": item.Path, "content": item.Messages,
	})
}

func (s *Server) createOrUpdateSessionByPath(ctx context.Context, body string) Response {
	var payload struct {
		FileName string                         `json:"file_name"`
		Messages []openai.ChatCompletionMessage `json:"messages"`
	}
	if response := bindJSON(body, &payload); response != nil {
		return *response
	}
	if pathIsRejected(payload.FileName) {
		return messageResponse(http.StatusForbidden, "path is not under the nginx conf path")
	}
	existing, findErr := s.findSessionByPath(ctx, payload.FileName)
	if findErr != nil {
		return storageErrorResponse(findErr)
	}
	if existing == nil {
		title := "Chat for " + filepath.Base(payload.FileName)
		s.deactivatePath(ctx, payload.FileName, "")
		if _, err := s.putSession(ctx, storageapi.Record{
			Collection: SessionsCollection,
			Data: mustJSON(session{
				Title: title, Path: payload.FileName, Messages: payload.Messages,
				MessageCount: len(payload.Messages), IsActive: true,
			}),
		}); err != nil {
			return storageErrorResponse(err)
		}
	} else {
		item, err := decodeSession(*existing)
		if err != nil {
			return storageErrorResponse(err)
		}
		item.Messages = payload.Messages
		item.MessageCount = len(payload.Messages)
		if _, err := s.putSession(ctx, storageapi.Record{
			ID: item.SessionID, Collection: SessionsCollection,
			Version: existing.Version, Data: mustJSON(item),
		}); err != nil {
			return storageErrorResponse(err)
		}
	}
	return modulekit.JSONResponse(http.StatusOK, map[string]any{"message": "ok"})
}

// sessionByPath returns the first session of the path, creating a new one when
// the path has none.
func (s *Server) sessionByPath(ctx context.Context, path string) (storageapi.Record, error) {
	record, err := s.findSessionByPath(ctx, path)
	if err != nil {
		return storageapi.Record{}, err
	}
	if record != nil {
		return *record, nil
	}
	title := "Chat for " + filepath.Base(path)
	s.deactivatePath(ctx, path, "")
	return s.putSession(ctx, storageapi.Record{
		Collection: SessionsCollection,
		Data: mustJSON(session{
			Title: title, Path: path, Messages: []openai.ChatCompletionMessage{}, IsActive: true,
		}),
	})
}

func (s *Server) findSessionByPath(ctx context.Context, path string) (*storageapi.Record, error) {
	page, err := s.store.List(ctx, storageapi.Query{
		Collection: SessionsCollection,
		Where:      mustJSON(sessionFilter{Path: path}),
		Limit:      1,
	})
	if err != nil {
		return nil, err
	}
	if len(page.Records) == 0 {
		return nil, nil
	}
	return &page.Records[0], nil
}

// deactivatePath turns off every active session of the path, keeping the one
// identified by exceptID active. Errors are ignored, as the builtin handler did.
func (s *Server) deactivatePath(ctx context.Context, path, exceptID string) {
	if path == "" {
		return
	}
	sessions, err := s.allSessions(ctx, sessionFilter{Path: path})
	if err != nil {
		return
	}
	for _, item := range sessions {
		if !item.IsActive || item.SessionID == exceptID {
			continue
		}
		record, err := s.store.Get(ctx, SessionsCollection, item.SessionID)
		if err != nil {
			continue
		}
		item.IsActive = false
		if _, err := s.putSession(ctx, storageapi.Record{
			ID: item.SessionID, Collection: SessionsCollection,
			Version: record.Version, Data: mustJSON(item),
		}); err != nil {
			continue
		}
	}
}

// allSessions walks every provider page so the response keeps the builtin
// behavior of returning all sessions.
func (s *Server) allSessions(ctx context.Context, filter sessionFilter) ([]session, error) {
	items := make([]session, 0)
	cursor := ""
	for {
		page, err := s.store.List(ctx, storageapi.Query{
			Collection: SessionsCollection, Where: mustJSON(filter),
			Cursor: cursor, Limit: storageapi.MaxLimit,
		})
		if err != nil {
			return nil, err
		}
		for _, record := range page.Records {
			item, err := decodeSession(record)
			if err != nil {
				return nil, err
			}
			items = append(items, item)
		}
		if page.Next == "" {
			return items, nil
		}
		cursor = page.Next
	}
}

func (s *Server) putSession(ctx context.Context, record storageapi.Record) (storageapi.Record, error) {
	return s.store.Put(ctx, record)
}

func decodeSession(record storageapi.Record) (session, error) {
	var item session
	if err := json.Unmarshal(record.Data, &item); err != nil {
		return session{}, err
	}
	return item, nil
}

func mustJSON(value any) json.RawMessage {
	raw, err := json.Marshal(value)
	if err != nil {
		return nil
	}
	return raw
}

func storageNotFound(err error) bool {
	var storageErr *storageapi.Error
	if errors.As(err, &storageErr) {
		return storageErr.Code == storageapi.CodeNotFound
	}
	return false
}
