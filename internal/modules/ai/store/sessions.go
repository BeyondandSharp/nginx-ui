package aistore

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/storageapi"
	"github.com/0xJacky/Nginx-UI/model"
	"gorm.io/gorm"
)

// SessionData is the non-secret document of one LLM session. It mirrors the
// JSON shape the builtin handlers returned, so a migrated handler can serve the
// same payload from a record.
type SessionData struct {
	ID           int                         `json:"id"`
	SessionID    string                      `json:"session_id"`
	Title        string                      `json:"title"`
	Path         string                      `json:"path"`
	Messages     model.LLMCompletionMessages `json:"messages"`
	MessageCount int                         `json:"message_count"`
	IsActive     bool                        `json:"is_active"`
	CreatedAt    time.Time                   `json:"created_at"`
	UpdatedAt    time.Time                   `json:"updated_at"`
}

// SessionFilter is the provider-side filter of a session list. It uses the
// same semantics as the builtin handler: a type wins over a path.
type SessionFilter struct {
	Type string `json:"type"`
	Path string `json:"path"`
}

// sessionCursor is the opaque keyset cursor of the session list. Sessions are
// ordered by updated_at descending, then by session_id descending.
type sessionCursor struct {
	UpdatedAt int64  `json:"updated_at"`
	SessionID string `json:"session_id"`
}

// sessionVersion derives the optimistic version of a row. The table has no
// version column, and the updated timestamp is already the ordering key.
func sessionVersion(session *model.LLMSession) uint64 {
	if session.UpdatedAt.IsZero() {
		return 1
	}
	return uint64(session.UpdatedAt.UnixNano())
}

func encodeSession(session *model.LLMSession) (json.RawMessage, error) {
	return encodeJSON(SessionData{
		ID: session.ID, SessionID: session.SessionID, Title: session.Title, Path: session.Path,
		Messages: session.Messages, MessageCount: session.MessageCount, IsActive: session.IsActive,
		CreatedAt: session.CreatedAt, UpdatedAt: session.UpdatedAt,
	})
}

func decodeSessionData(raw json.RawMessage) (*SessionData, error) {
	var data SessionData
	if err := json.Unmarshal(raw, &data); err != nil {
		return nil, err
	}
	return &data, nil
}

func sessionRecord(session *model.LLMSession) (storageapi.Record, error) {
	data, err := encodeSession(session)
	if err != nil {
		return storageapi.Record{}, err
	}
	return storageapi.Record{
		ID: session.SessionID, Collection: SessionsCollection,
		Version: sessionVersion(session), Data: data,
	}, nil
}

func (p *Provider) serveSessions(caller storageapi.Caller, req storageapi.Request) (storageapi.Response, error) {
	switch req.Op {
	case storageapi.OpGet:
		return p.getSession(req)
	case storageapi.OpList:
		return p.listSessions(req)
	case storageapi.OpCount:
		return p.countSessions(req)
	case storageapi.OpPut:
		return p.putSession(req)
	case storageapi.OpDelete:
		return p.deleteSession(req)
	default:
		return fail(storageapi.CodeUnsupported, "operation "+req.Op+" is not supported"), nil
	}
}

func (p *Provider) getSession(req storageapi.Request) (storageapi.Response, error) {
	if req.ID == "" {
		return fail(storageapi.CodeNotFound, "record not found"), nil
	}
	var session model.LLMSession
	err := p.db.Where("session_id = ?", req.ID).First(&session).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return fail(storageapi.CodeNotFound, "record not found"), nil
	}
	if err != nil {
		return fail(storageapi.CodeUnavailable, err.Error()), nil
	}
	record, err := sessionRecord(&session)
	if err != nil {
		return fail(storageapi.CodeUnavailable, err.Error()), nil
	}
	return storageapi.Response{Record: &record}, nil
}

func (p *Provider) listSessions(req storageapi.Request) (storageapi.Response, error) {
	if req.Query == nil {
		return fail(storageapi.CodeUnsupported, "list requires a query"), nil
	}
	query := req.Query
	rows := p.sessionQuery(query)
	var filter SessionFilter
	if len(query.Where) > 0 {
		if err := json.Unmarshal(query.Where, &filter); err != nil {
			return fail(storageapi.CodeUnsupported, "invalid session filter"), nil
		}
	}
	rows = applySessionFilter(rows, filter)

	limit := storageapi.NormalizeLimit(query.Limit)
	if cursor, ok := decodeSessionCursor(query.Cursor); ok {
		updatedAt := time.Unix(0, cursor.UpdatedAt)
		rows = rows.Where("updated_at < ? OR (updated_at = ? AND session_id < ?)",
			updatedAt, updatedAt, cursor.SessionID)
	}
	var sessions []model.LLMSession
	if err := rows.Order("updated_at DESC").Order("session_id DESC").Limit(limit + 1).Find(&sessions).Error; err != nil {
		return fail(storageapi.CodeUnavailable, err.Error()), nil
	}
	hasMore := len(sessions) > limit
	if hasMore {
		sessions = sessions[:limit]
	}
	records := make([]storageapi.Record, 0, len(sessions))
	for i := range sessions {
		record, err := sessionRecord(&sessions[i])
		if err != nil {
			return fail(storageapi.CodeUnavailable, err.Error()), nil
		}
		records = append(records, record)
	}
	next := ""
	if hasMore && len(sessions) > 0 {
		last := sessions[len(sessions)-1]
		next = encodeSessionCursor(sessionCursor{
			UpdatedAt: last.UpdatedAt.UnixNano(), SessionID: last.SessionID,
		})
	}
	return storageapi.Response{Records: records, Next: next}, nil
}

func (p *Provider) countSessions(req storageapi.Request) (storageapi.Response, error) {
	if req.Query == nil {
		return fail(storageapi.CodeUnsupported, "count requires a query"), nil
	}
	rows := p.sessionQuery(req.Query)
	var filter SessionFilter
	if len(req.Query.Where) > 0 {
		if err := json.Unmarshal(req.Query.Where, &filter); err != nil {
			return fail(storageapi.CodeUnsupported, "invalid session filter"), nil
		}
	}
	rows = applySessionFilter(rows, filter)
	var total int64
	if err := rows.Count(&total).Error; err != nil {
		return fail(storageapi.CodeUnavailable, err.Error()), nil
	}
	return storageapi.Response{Count: total}, nil
}

func (p *Provider) sessionQuery(*storageapi.Query) *gorm.DB {
	return p.db.Model(&model.LLMSession{})
}

// applySessionFilter mirrors the builtin filter: an explicit type selects the
// terminal assistant or every other session, otherwise a path narrows the list.
func applySessionFilter(query *gorm.DB, filter SessionFilter) *gorm.DB {
	switch filter.Type {
	case "terminal":
		return query.Where("path = ?", TerminalAssistantPath)
	case "nginx":
		return query.Where("path <> ?", TerminalAssistantPath)
	}
	if filter.Path != "" {
		return query.Where("path = ?", filter.Path)
	}
	return query
}

func (p *Provider) putSession(req storageapi.Request) (storageapi.Response, error) {
	if len(req.Mutations) != 1 || req.Mutations[0].Record == nil {
		return fail(storageapi.CodeUnsupported, "put requires one record"), nil
	}
	mutation := req.Mutations[0]
	data, err := decodeSessionData(mutation.Record.Data)
	if err != nil {
		return fail(storageapi.CodeUnsupported, "invalid session record"), nil
	}

	sessionID := mutation.Record.ID
	if sessionID == "" {
		sessionID = data.SessionID
	}
	var existing model.LLMSession
	found := true
	if sessionID == "" {
		found = false
	} else {
		err = p.db.Where("session_id = ?", sessionID).First(&existing).Error
		switch {
		case errors.Is(err, gorm.ErrRecordNotFound):
			found = false
		case err != nil:
			return fail(storageapi.CodeUnavailable, err.Error()), nil
		}
	}

	if mutation.IfVersion != nil {
		if !found {
			return fail(storageapi.CodeNotFound, "record not found"), nil
		}
		if sessionVersion(&existing) != *mutation.IfVersion {
			return fail(storageapi.CodeConflict, "stale version"), nil
		}
	}

	if found {
		existing.Title = data.Title
		existing.Path = data.Path
		existing.Messages = data.Messages
		existing.MessageCount = data.MessageCount
		existing.IsActive = data.IsActive
		if err := p.db.Save(&existing).Error; err != nil {
			return fail(storageapi.CodeUnavailable, err.Error()), nil
		}
		record, err := sessionRecord(&existing)
		if err != nil {
			return fail(storageapi.CodeUnavailable, err.Error()), nil
		}
		return storageapi.Response{Record: &record}, nil
	}

	session := &model.LLMSession{
		SessionID: sessionID, Title: data.Title, Path: data.Path,
		Messages: data.Messages, MessageCount: data.MessageCount, IsActive: data.IsActive,
	}
	if err := p.db.Create(session).Error; err != nil {
		return fail(storageapi.CodeUnavailable, err.Error()), nil
	}
	record, err := sessionRecord(session)
	if err != nil {
		return fail(storageapi.CodeUnavailable, err.Error()), nil
	}
	return storageapi.Response{Record: &record}, nil
}

func (p *Provider) deleteSession(req storageapi.Request) (storageapi.Response, error) {
	if len(req.Mutations) != 1 {
		return fail(storageapi.CodeUnsupported, "delete requires one mutation"), nil
	}
	mutation := req.Mutations[0]
	id := mutation.ID
	if id == "" && mutation.Record != nil {
		id = mutation.Record.ID
	}
	if id == "" {
		return fail(storageapi.CodeNotFound, "record not found"), nil
	}
	var session model.LLMSession
	err := p.db.Where("session_id = ?", id).First(&session).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return fail(storageapi.CodeNotFound, "record not found"), nil
	}
	if err != nil {
		return fail(storageapi.CodeUnavailable, err.Error()), nil
	}
	if mutation.IfVersion != nil && sessionVersion(&session) != *mutation.IfVersion {
		return fail(storageapi.CodeConflict, "stale version"), nil
	}
	if err := p.db.Delete(&session).Error; err != nil {
		return fail(storageapi.CodeUnavailable, err.Error()), nil
	}
	return storageapi.Response{}, nil
}

func encodeSessionCursor(cursor sessionCursor) string {
	raw, err := json.Marshal(cursor)
	if err != nil {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString(raw)
}

func decodeSessionCursor(raw string) (sessionCursor, bool) {
	if raw == "" {
		return sessionCursor{}, false
	}
	decoded, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return sessionCursor{}, false
	}
	var cursor sessionCursor
	if err := json.Unmarshal(decoded, &cursor); err != nil {
		return sessionCursor{}, false
	}
	return cursor, true
}
