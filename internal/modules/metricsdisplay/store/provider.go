// Package metricsstore exposes the core analytics state to the metrics-display
// artifact through the read-only storage contract. The collector snapshot, the
// analytics history and the node map stay in the core; the artifact consumes
// the rendered payloads through the store:metrics/... grants of its manifest.
//
// Writes are not supported: the collection is a view over live process state,
// not module data. A consumer only ever calls Get with one of the record IDs
// declared in internal/modules/metricsdisplay/moduleapi.
package metricsstore

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"

	"github.com/0xJacky/Nginx-UI/internal/modules/metricsdisplay/analytic"
	"github.com/0xJacky/Nginx-UI/internal/modules/metricsdisplay/moduleapi"
	"github.com/0xJacky/Nginx-UI/internal/storage"
	"github.com/0xJacky/Nginx-UI/internal/storageapi"
)

// Provider renders the analytics collections on demand.
type Provider struct{}

// NewProvider returns the read-only analytics provider.
func NewProvider() *Provider {
	return &Provider{}
}

// Collections implements storageapi.Provider.
func (p *Provider) Collections() []storageapi.Collection {
	return []storageapi.Collection{moduleapi.AnalyticsCollection, moduleapi.NodesCollection}
}

// Operations implements storageapi.Provider. The provider is read-only.
func (p *Provider) Operations() []string {
	return []string{storageapi.OpGet}
}

// Serve implements storageapi.Provider.
func (p *Provider) Serve(ctx context.Context, _ storageapi.Caller, req storageapi.Request) (storageapi.Response, error) {
	if req.Op != storageapi.OpGet {
		return fail(storageapi.CodeUnsupported, "operation "+req.Op+" is not supported"), nil
	}
	if req.Query == nil {
		return fail(storageapi.CodeUnsupported, "get requires a collection"), nil
	}
	collection := req.Query.Collection
	var (
		payload any
		err     error
	)
	switch collection {
	case moduleapi.AnalyticsCollection:
		payload, err = analyticsPayload(ctx, req.ID)
	case moduleapi.NodesCollection:
		payload, err = nodesPayload(req.ID)
	default:
		return fail(storageapi.CodeNotFound, "no provider for "+string(collection)), nil
	}
	if err != nil {
		return fail(storageapi.CodeUnavailable, err.Error()), nil
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return fail(storageapi.CodeUnavailable, err.Error()), nil
	}
	return storageapi.Response{Record: &storageapi.Record{
		ID: req.ID, Collection: collection, Version: 1, Data: raw,
	}}, nil
}

func analyticsPayload(ctx context.Context, id string) (any, error) {
	switch id {
	case moduleapi.HTTPInitRecord:
		return analytic.InitPayload(ctx), nil
	case moduleapi.WSStatRecord:
		return analytic.StatPayload(ctx)
	case moduleapi.WSIntroStatRecord:
		return analytic.NodeStatPayload(), nil
	case moduleapi.WSIntroInfoRecord:
		return analytic.NodeIntroPayload(true), nil
	default:
		return nil, fmt.Errorf("unknown analytics record %q", id)
	}
}

func nodesPayload(id string) (any, error) {
	if id != moduleapi.NodesSnapshotRecord {
		return nil, fmt.Errorf("unknown nodes record %q", id)
	}
	return analytic.NodesSnapshotPayload(), nil
}

func fail(code, message string) storageapi.Response {
	return storageapi.Response{Error: &storageapi.Error{Code: code, Message: message}}
}

var (
	bootstrapOnce sync.Once
	bootstrapErr  error
)

// Bootstrap registers the analytics provider on the process broker during core
// startup. It is idempotent so a test can call it as many times as it needs.
func Bootstrap() error {
	bootstrapOnce.Do(func() {
		bootstrapErr = storage.RegisterProvider(NewProvider())
	})
	return bootstrapErr
}
