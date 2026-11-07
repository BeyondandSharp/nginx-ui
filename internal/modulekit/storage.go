package modulekit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/storageapi"
)

// ErrNoStorage reports a module that was not granted storage access.
var ErrNoStorage = errors.New("NGINX_UI_STORAGE_ENDPOINT and NGINX_UI_STORAGE_TOKEN are not set")

const (
	storageGatewayPath = "/request"
	storageTimeout     = 30 * time.Second
	storageMaxBody     = 8 << 20
)

// StorageCollections returns the collections granted to this module.
func StorageCollections() []storageapi.Collection {
	raw := strings.TrimSpace(os.Getenv("NGINX_UI_STORAGE_COLLECTIONS"))
	if raw == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	collections := make([]storageapi.Collection, 0, len(parts))
	for _, part := range parts {
		if name := strings.TrimSpace(part); name != "" {
			collections = append(collections, storageapi.Collection(name))
		}
	}
	return collections
}

// StorageFromEnv builds a Store from the environment the host prepared for an
// artifact module.
func StorageFromEnv() (storageapi.Store, error) {
	endpoint := strings.TrimSpace(os.Getenv("NGINX_UI_STORAGE_ENDPOINT"))
	token := strings.TrimSpace(os.Getenv("NGINX_UI_STORAGE_TOKEN"))
	if endpoint == "" || token == "" {
		return nil, ErrNoStorage
	}
	return Storage(endpoint, token)
}

// Storage returns a Store that sends requests to the storage gateway. The
// endpoint is a URL (http://...) or unix:///path/to/socket.
func Storage(endpoint, token string) (storageapi.Store, error) {
	endpoint = strings.TrimSpace(endpoint)
	token = strings.TrimSpace(token)
	if endpoint == "" || token == "" {
		return nil, ErrNoStorage
	}
	client := &http.Client{Timeout: storageTimeout}
	target := endpoint
	if strings.HasPrefix(endpoint, "unix://") {
		socket := strings.TrimPrefix(endpoint, "unix://")
		transport := &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var dialer net.Dialer
				return dialer.DialContext(ctx, "unix", socket)
			},
		}
		client = &http.Client{Transport: transport, Timeout: storageTimeout}
		target = "http://unix" + storageGatewayPath
	}
	return &httpStore{client: client, endpoint: target, token: token}, nil
}

type httpStore struct {
	client   *http.Client
	endpoint string
	token    string
}

func (s *httpStore) post(ctx context.Context, request storageapi.Request) (storageapi.Response, error) {
	body, err := json.Marshal(request)
	if err != nil {
		return storageapi.Response{}, err
	}
	httpRequest, err := http.NewRequestWithContext(ctx, http.MethodPost, s.endpoint, bytes.NewReader(body))
	if err != nil {
		return storageapi.Response{}, err
	}
	httpRequest.Header.Set("Content-Type", "application/json")
	httpRequest.Header.Set("Authorization", "Bearer "+s.token)
	response, err := s.client.Do(httpRequest)
	if err != nil {
		return storageapi.Response{}, err
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(response.Body, storageMaxBody))
	if err != nil {
		return storageapi.Response{}, err
	}
	if response.StatusCode != http.StatusOK {
		return storageapi.Response{}, fmt.Errorf("storage gateway: %s: %s", response.Status, strings.TrimSpace(string(raw)))
	}
	var result storageapi.Response
	if err := json.Unmarshal(raw, &result); err != nil {
		return storageapi.Response{}, err
	}
	if result.Error != nil {
		return storageapi.Response{}, result.Error
	}
	return result, nil
}

func (s *httpStore) Get(ctx context.Context, collection storageapi.Collection, id string) (storageapi.Record, error) {
	response, err := s.post(ctx, storageapi.Request{
		Op: storageapi.OpGet, ID: id, Query: &storageapi.Query{Collection: collection},
	})
	if err != nil {
		return storageapi.Record{}, err
	}
	if response.Record == nil {
		return storageapi.Record{}, &storageapi.Error{Code: storageapi.CodeNotFound}
	}
	return *response.Record, nil
}

func (s *httpStore) List(ctx context.Context, query storageapi.Query) (storageapi.Page, error) {
	response, err := s.post(ctx, storageapi.Request{Op: storageapi.OpList, Query: &query})
	if err != nil {
		return storageapi.Page{}, err
	}
	return storageapi.Page{Records: response.Records, Next: response.Next}, nil
}

func (s *httpStore) Put(ctx context.Context, record storageapi.Record) (storageapi.Record, error) {
	if record.Collection == "" {
		return storageapi.Record{}, &storageapi.Error{
			Code: storageapi.CodeUnsupported, Message: "record has no collection",
		}
	}
	var guard *uint64
	if record.Version > 0 {
		version := record.Version
		guard = &version
	}
	response, err := s.post(ctx, storageapi.Request{
		Op: storageapi.OpPut,
		Mutations: []storageapi.Mutation{{
			Collection: record.Collection, Op: storageapi.OpPut, Record: &record, IfVersion: guard,
		}},
	})
	if err != nil {
		return storageapi.Record{}, err
	}
	if response.Record == nil {
		return storageapi.Record{}, &storageapi.Error{Code: storageapi.CodeUnavailable}
	}
	return *response.Record, nil
}

func (s *httpStore) Delete(ctx context.Context, collection storageapi.Collection, id string, ifVersion *uint64) error {
	_, err := s.post(ctx, storageapi.Request{
		Op: storageapi.OpDelete,
		Mutations: []storageapi.Mutation{{
			Collection: collection, Op: storageapi.OpDelete, ID: id, IfVersion: ifVersion,
		}},
	})
	return err
}

func (s *httpStore) Batch(ctx context.Context, idempotencyKey string, mutations []storageapi.Mutation) error {
	if len(mutations) == 0 {
		return &storageapi.Error{Code: storageapi.CodeUnsupported, Message: "empty batch"}
	}
	_, err := s.post(ctx, storageapi.Request{
		Op: storageapi.OpBatch, Mutations: mutations, Idempotency: idempotencyKey,
	})
	return err
}
