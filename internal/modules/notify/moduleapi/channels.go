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

// channelEntry is the provider data payload of one notify/channels record. It
// mirrors encodeChannel() in internal/modules/notify/store/channels.go.
type channelEntry struct {
	Type        string    `json:"type"`
	Description string    `json:"description"`
	Language    string    `json:"language"`
	Enabled     bool      `json:"enabled"`
	CreatedAt   time.Time `json:"created_at"`
}

// channelWrite is the payload sent to the provider on a mutation. The provider
// reads these fields and ignores everything else, so a write does not need the
// creation timestamp.
type channelWrite struct {
	Type        string `json:"type"`
	Description string `json:"description"`
	Language    string `json:"language"`
	Enabled     bool   `json:"enabled"`
}

// channel is the cosy wire form of model.ExternalNotify as the builtin
// handlers returned it. Configuration travels in Secrets and is decoded only
// when the storage grant includes the secrets permission.
type channel struct {
	ID          uint64            `json:"id"`
	CreatedAt   time.Time         `json:"created_at"`
	UpdatedAt   time.Time         `json:"updated_at"`
	Type        string            `json:"type"`
	Description string            `json:"description"`
	Language    string            `json:"language"`
	Config      map[string]string `json:"config"`
	Enabled     bool              `json:"enabled"`
	Version     uint64            `json:"version,omitempty"`
}

func decodeChannel(record storageapi.Record) (channel, error) {
	var entry channelEntry
	if err := json.Unmarshal(record.Data, &entry); err != nil {
		return channel{}, err
	}
	id, err := strconv.ParseUint(record.ID, 10, 64)
	if err != nil {
		return channel{}, err
	}
	item := channel{
		ID:          id,
		CreatedAt:   entry.CreatedAt,
		Type:        entry.Type,
		Description: entry.Description,
		Language:    entry.Language,
		Enabled:     entry.Enabled,
		Version:     record.Version,
	}
	if len(record.Secrets) > 0 {
		config := map[string]string{}
		if err := json.Unmarshal(record.Secrets, &config); err != nil {
			return channel{}, err
		}
		item.Config = config
	}
	return item, nil
}

// channelQuery builds the provider filter, mirroring the way ListChannels
// marshals every filter field as soon as one of them is set.
func channelQuery(values url.Values) storageapi.Query {
	query := storageapi.Query{Collection: ChannelCollection}
	channelType := values.Get("type")
	language := values.Get("language")
	var enabled *bool
	if raw := values.Get("enabled"); raw != "" {
		value := castBool(raw)
		enabled = &value
	}
	if channelType == "" && language == "" && enabled == nil {
		return query
	}
	where, err := json.Marshal(map[string]any{
		"type": channelType, "language": language, "enabled": enabled,
	})
	if err != nil {
		return query
	}
	query.Where = where
	return query
}

// listChannels keeps the cosy page-number response and redacts configuration
// values for a read-only service token.
func (s *Server) listChannels(ctx context.Context, values url.Values, readOnlyToken bool) Response {
	page, pageSize := pagination(values)
	query := channelQuery(values)
	total, err := s.store.Count(ctx, query)
	if err != nil {
		return storageErrorResponse(err)
	}
	channels, err := fetchPage(ctx, s.store, query, page, pageSize, decodeChannel)
	if err != nil {
		return storageErrorResponse(err)
	}
	if readOnlyToken {
		for index := range channels {
			channels[index].Config = redactConfig(channels[index].Config)
		}
	}
	return modulekit.JSONResponse(http.StatusOK, dataList{
		Data: channels,
		Pagination: paginationPayload{
			Total: total, PerPage: pageSize, CurrentPage: page,
			TotalPages: totalPages(total, pageSize),
		},
	})
}

func (s *Server) getChannel(ctx context.Context, id string, readOnlyToken bool) Response {
	record, err := s.store.Get(ctx, ChannelCollection, id)
	if err != nil {
		return storageErrorResponse(err)
	}
	item, err := decodeChannel(record)
	if err != nil {
		return storageErrorResponse(err)
	}
	if readOnlyToken {
		item.Config = redactConfig(item.Config)
	}
	return modulekit.JSONResponse(http.StatusOK, item)
}

// channelCreatePayload mirrors the binding rules of the builtin create handler:
// type, language and config are required, enabled defaults to true.
type channelCreatePayload struct {
	Type        string            `json:"type"`
	Description string            `json:"description"`
	Language    string            `json:"language"`
	Config      map[string]string `json:"config"`
	Enabled     *bool             `json:"enabled"`
}

// channelModifyPayload mirrors the builtin modify handler: every field is
// optional and an omitted config keeps the stored configuration.
type channelModifyPayload struct {
	Type        *string           `json:"type"`
	Description *string           `json:"description"`
	Language    *string           `json:"language"`
	Config      map[string]string `json:"config"`
	Enabled     *bool             `json:"enabled"`
}

func (s *Server) createChannel(ctx context.Context, body string) Response {
	var payload channelCreatePayload
	if response := bindChannelBody(body, &payload); response != nil {
		return *response
	}
	missing := ""
	switch {
	case payload.Type == "":
		missing = "type"
	case payload.Language == "":
		missing = "language"
	case payload.Config == nil:
		missing = "config"
	}
	if missing != "" {
		return validationError(missing, missing+" is a required field")
	}
	enabled := true
	if payload.Enabled != nil {
		enabled = *payload.Enabled
	}
	data, err := json.Marshal(channelWrite{
		Type: payload.Type, Description: payload.Description,
		Language: payload.Language, Enabled: enabled,
	})
	if err != nil {
		return storageErrorResponse(err)
	}
	secrets, err := json.Marshal(payload.Config)
	if err != nil {
		return storageErrorResponse(err)
	}
	record, err := s.store.Put(ctx, storageapi.Record{
		Collection: ChannelCollection, Data: data, Secrets: secrets,
	})
	if err != nil {
		return storageErrorResponse(err)
	}
	item, err := decodeChannel(record)
	if err != nil {
		return storageErrorResponse(err)
	}
	return modulekit.JSONResponse(http.StatusOK, item)
}

func (s *Server) updateChannel(ctx context.Context, id string, body string) Response {
	var payload channelModifyPayload
	if response := bindChannelBody(body, &payload); response != nil {
		return *response
	}
	record, err := s.store.Get(ctx, ChannelCollection, id)
	if err != nil {
		return storageErrorResponse(err)
	}
	current, err := decodeChannel(record)
	if err != nil {
		return storageErrorResponse(err)
	}
	if payload.Type != nil {
		current.Type = *payload.Type
	}
	if payload.Description != nil {
		current.Description = *payload.Description
	}
	if payload.Language != nil {
		current.Language = *payload.Language
	}
	if payload.Config != nil {
		current.Config = payload.Config
	}
	if payload.Enabled != nil {
		current.Enabled = *payload.Enabled
	}
	data, err := json.Marshal(channelWrite{
		Type: current.Type, Description: current.Description,
		Language: current.Language, Enabled: current.Enabled,
	})
	if err != nil {
		return storageErrorResponse(err)
	}
	var secrets json.RawMessage
	if current.Config != nil {
		secrets, err = json.Marshal(current.Config)
		if err != nil {
			return storageErrorResponse(err)
		}
	}
	updated, err := s.store.Put(ctx, storageapi.Record{
		ID: id, Collection: ChannelCollection, Version: current.Version,
		Data: data, Secrets: secrets,
	})
	if err != nil {
		return storageErrorResponse(err)
	}
	item, err := decodeChannel(updated)
	if err != nil {
		return storageErrorResponse(err)
	}
	return modulekit.JSONResponse(http.StatusOK, item)
}

func (s *Server) deleteChannel(ctx context.Context, id string) Response {
	if err := s.store.Delete(ctx, ChannelCollection, id, nil); err != nil {
		return storageErrorResponse(err)
	}
	return modulekit.NoContentResponse()
}

// bindChannelBody decodes the JSON action body. A malformed body answers the
// same 406 shape cosy produced for a payload error.
func bindChannelBody(body string, target any) *Response {
	if body == "" {
		response := validationError("body", "EOF")
		return &response
	}
	if err := json.Unmarshal([]byte(body), target); err != nil {
		response := validationError("body", err.Error())
		return &response
	}
	return nil
}
