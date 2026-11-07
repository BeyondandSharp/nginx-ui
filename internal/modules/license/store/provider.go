// Package licensestore exposes the embedded open-source license inventory
// through the storage contract. It is a read-only, database-free provider.
package licensestore

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strconv"
	"sync"

	"github.com/0xJacky/Nginx-UI/internal/license"
	"github.com/0xJacky/Nginx-UI/internal/storage"
	"github.com/0xJacky/Nginx-UI/internal/storageapi"
)

// Collection is the license inventory collection.
const Collection = storageapi.Collection("license/components")

const consumerName = "license-module"

// ErrUnavailable reports a provider that was never enabled.
var ErrUnavailable = errors.New("license storage is unavailable")

// ErrDisabled reports that the license module is disabled.
var ErrDisabled = errors.New("license storage is disabled")

// Provider serves the embedded license inventory read-only.
type Provider struct {
	records []storageapi.Record
	byID    map[string]storageapi.Record
}

type entry struct {
	Scope   string `json:"scope"`
	Name    string `json:"name"`
	License string `json:"license"`
	URL     string `json:"url"`
	Version string `json:"version"`
}

// NewProvider loads the embedded inventory. It returns an error when the data
// has not been generated.
func NewProvider() (*Provider, error) {
	info, err := license.GetLicenseInfo()
	if err != nil {
		return nil, err
	}
	provider := &Provider{byID: make(map[string]storageapi.Record)}
	appendLicense := func(scope string, item license.License) {
		data, err := json.Marshal(entry{
			Scope: scope, Name: item.Name, License: item.License, URL: item.URL, Version: item.Version,
		})
		if err != nil {
			return
		}
		record := storageapi.Record{
			ID: scope + ":" + item.Name + "@" + item.Version, Collection: Collection,
			Version: 1, Data: data,
		}
		provider.records = append(provider.records, record)
		provider.byID[record.ID] = record
	}
	for _, item := range info.Backend {
		appendLicense("backend", item)
	}
	for _, item := range info.Frontend {
		appendLicense("frontend", item)
	}
	return provider, nil
}

// Collections implements storageapi.Provider.
func (p *Provider) Collections() []storageapi.Collection {
	return []storageapi.Collection{Collection}
}

// Operations implements storageapi.Provider.
func (p *Provider) Operations() []string {
	return []string{storageapi.OpGet, storageapi.OpList, storageapi.OpCount}
}

// Serve implements storageapi.Provider.
func (p *Provider) Serve(_ context.Context, caller storageapi.Caller, req storageapi.Request) (storageapi.Response, error) {
	switch req.Op {
	case storageapi.OpGet:
		record, ok := p.byID[req.ID]
		if !ok {
			return fail(storageapi.CodeNotFound, "record not found"), nil
		}
		return storageapi.Response{Record: &record}, nil
	case storageapi.OpList:
		return p.list(req)
	case storageapi.OpCount:
		return p.count(req)
	default:
		return fail(storageapi.CodeUnsupported, "operation "+req.Op+" is not supported"), nil
	}
}

func (p *Provider) list(req storageapi.Request) (storageapi.Response, error) {
	if req.Query == nil {
		return fail(storageapi.CodeUnsupported, "list requires a query"), nil
	}
	scope, err := queryScope(req.Query.Where)
	if err != nil {
		return fail(storageapi.CodeUnsupported, err.Error()), nil
	}
	start := 0
	if req.Query.Cursor != "" {
		decoded, err := base64.RawURLEncoding.DecodeString(req.Query.Cursor)
		if err != nil {
			return fail(storageapi.CodeUnsupported, "invalid cursor"), nil
		}
		position, err := strconv.Atoi(string(decoded))
		if err != nil || position < 0 {
			return fail(storageapi.CodeUnsupported, "invalid cursor"), nil
		}
		start = position + 1
	}
	limit := storageapi.NormalizeLimit(req.Query.Limit)
	records := make([]storageapi.Record, 0, limit)
	next := ""
	lastIndex := -1
	for index := start; index < len(p.records); index++ {
		record := p.records[index]
		if scope != "" && !recordMatchesScope(record, scope) {
			continue
		}
		if len(records) == limit {
			next = base64.RawURLEncoding.EncodeToString([]byte(strconv.Itoa(lastIndex)))
			break
		}
		records = append(records, record)
		lastIndex = index
	}
	return storageapi.Response{Records: records, Next: next}, nil
}

func (p *Provider) count(req storageapi.Request) (storageapi.Response, error) {
	if req.Query == nil {
		return fail(storageapi.CodeUnsupported, "count requires a query"), nil
	}
	scope, err := queryScope(req.Query.Where)
	if err != nil {
		return fail(storageapi.CodeUnsupported, err.Error()), nil
	}
	count := int64(0)
	for _, record := range p.records {
		if scope == "" || recordMatchesScope(record, scope) {
			count++
		}
	}
	return storageapi.Response{Count: count}, nil
}

func recordMatchesScope(record storageapi.Record, scope string) bool {
	var item entry
	if err := json.Unmarshal(record.Data, &item); err != nil {
		return false
	}
	return item.Scope == scope
}

func queryScope(where json.RawMessage) (string, error) {
	if len(where) == 0 {
		return "", nil
	}
	var filter struct {
		Scope string `json:"scope"`
	}
	if err := json.Unmarshal(where, &filter); err != nil {
		return "", err
	}
	return filter.Scope, nil
}

func fail(code, message string) storageapi.Response {
	return storageapi.Response{Error: &storageapi.Error{Code: code, Message: message}}
}

var (
	stateMu  sync.Mutex
	client   storageapi.Store
	provider *Provider
	broker   *storage.Broker
	disabled bool
)

// Enable loads the inventory and registers the provider.
func Enable(target *storage.Broker) error {
	stateMu.Lock()
	defer stateMu.Unlock()
	if provider != nil && broker == target && client != nil {
		return nil
	}
	if provider != nil && broker != nil {
		broker.Unregister(provider)
	}
	instance, err := NewProvider()
	if err != nil {
		return err
	}
	if err := target.Register(instance); err != nil {
		return err
	}
	target.Grant(consumerName, Collection)
	readClient, err := target.Client(consumerName, nil)
	if err != nil {
		return err
	}
	provider = instance
	broker = target
	client = readClient
	disabled = false
	return nil
}

// Disable unregisters the provider.
func Disable() {
	stateMu.Lock()
	defer stateMu.Unlock()
	if provider != nil && broker != nil {
		broker.Unregister(provider)
	}
	provider = nil
	client = nil
	disabled = true
}

func readClient() (storageapi.Store, error) {
	stateMu.Lock()
	defer stateMu.Unlock()
	if client != nil {
		return client, nil
	}
	if disabled {
		return nil, ErrDisabled
	}
	return nil, ErrUnavailable
}

// ComponentInfo rebuilds the public ComponentInfo from provider records.
func ComponentInfo(ctx context.Context) (*license.ComponentInfo, error) {
	read, err := readClient()
	if err != nil {
		return nil, err
	}
	info := &license.ComponentInfo{Backend: []license.License{}, Frontend: []license.License{}}
	cursor := ""
	for {
		result, err := read.List(ctx, storageapi.Query{Collection: Collection, Cursor: cursor, Limit: storageapi.MaxLimit})
		if err != nil {
			return nil, err
		}
		for _, record := range result.Records {
			var item entry
			if err := json.Unmarshal(record.Data, &item); err != nil {
				return nil, err
			}
			component := license.License{Name: item.Name, License: item.License, URL: item.URL, Version: item.Version}
			if item.Scope == "backend" {
				info.Backend = append(info.Backend, component)
			} else if item.Scope == "frontend" {
				info.Frontend = append(info.Frontend, component)
			}
		}
		if result.Next == "" {
			break
		}
		cursor = result.Next
	}
	return info, nil
}

// Licenses returns the components of one scope.
func Licenses(ctx context.Context, scope string) ([]license.License, error) {
	read, err := readClient()
	if err != nil {
		return nil, err
	}
	where, err := json.Marshal(map[string]any{"scope": scope})
	if err != nil {
		return nil, err
	}
	licenses := []license.License{}
	cursor := ""
	for {
		result, err := read.List(ctx, storageapi.Query{
			Collection: Collection, Where: where, Cursor: cursor, Limit: storageapi.MaxLimit,
		})
		if err != nil {
			return nil, err
		}
		for _, record := range result.Records {
			var item entry
			if err := json.Unmarshal(record.Data, &item); err != nil {
				return nil, err
			}
			licenses = append(licenses, license.License{
				Name: item.Name, License: item.License, URL: item.URL, Version: item.Version,
			})
		}
		if result.Next == "" {
			break
		}
		cursor = result.Next
	}
	return licenses, nil
}

// Stats reports the same counters as the original license service.
func Stats(ctx context.Context) (map[string]any, error) {
	info, err := ComponentInfo(ctx)
	if err != nil {
		return nil, err
	}
	distribution := make(map[string]int)
	for _, item := range info.Backend {
		distribution[item.License]++
	}
	for _, item := range info.Frontend {
		distribution[item.License]++
	}
	return map[string]any{
		"total_backend":        len(info.Backend),
		"total_frontend":       len(info.Frontend),
		"total":                len(info.Backend) + len(info.Frontend),
		"license_distribution": distribution,
	}, nil
}
