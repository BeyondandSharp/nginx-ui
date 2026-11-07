// Package fileprovider is a standard-library storageapi.Provider that keeps
// records under a module data directory. It protects secret fields with
// AES-256-GCM, versions records, pages by opaque cursor and applies batches
// with rollback. It is the headless file provider from the storage contract.
package fileprovider

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/0xJacky/Nginx-UI/internal/storageapi"
)

const (
	keyFile    = ".storage-key"
	recordExt  = ".json"
	keySize    = 32
	maxListLen = 500
)

// Provider is a file-backed storage provider.
type Provider struct {
	root        string
	key         []byte
	collections []storageapi.Collection
	dirs        map[storageapi.Collection]string
	mu          sync.Mutex
}

type storedRecord struct {
	ID      string          `json:"id"`
	Version uint64          `json:"version"`
	Data    json.RawMessage `json:"data,omitempty"`
	Secrets string          `json:"secrets,omitempty"` // base64 nonce+ciphertext
}

// New opens or creates a file provider at root. The root should be the module
// data directory; the provider never leaves it.
func New(root string, collections ...storageapi.Collection) (*Provider, error) {
	if strings.TrimSpace(root) == "" {
		return nil, errors.New("file provider root is required")
	}
	if len(collections) == 0 {
		return nil, errors.New("file provider needs at least one collection")
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Join(root, ".idempotency"), 0o700); err != nil {
		return nil, err
	}
	key, err := loadOrCreateKey(root)
	if err != nil {
		return nil, err
	}
	provider := &Provider{
		root:        root,
		key:         key,
		collections: append([]storageapi.Collection(nil), collections...),
		dirs:        make(map[storageapi.Collection]string, len(collections)),
	}
	for _, collection := range collections {
		dir, err := collectionDir(root, collection)
		if err != nil {
			return nil, err
		}
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, err
		}
		provider.dirs[collection] = dir
	}
	return provider, nil
}

// Collections implements storageapi.Provider.
func (p *Provider) Collections() []storageapi.Collection {
	return append([]storageapi.Collection(nil), p.collections...)
}

// Operations implements storageapi.Provider.
func (p *Provider) Operations() []string {
	return []string{storageapi.OpGet, storageapi.OpList, storageapi.OpCount, storageapi.OpPut, storageapi.OpDelete, storageapi.OpBatch}
}

// Serve implements storageapi.Provider.
func (p *Provider) Serve(_ context.Context, caller storageapi.Caller, req storageapi.Request) (storageapi.Response, error) {
	switch req.Op {
	case storageapi.OpGet:
		return p.get(caller, req)
	case storageapi.OpList:
		return p.list(caller, req)
	case storageapi.OpCount:
		return p.count(req)
	case storageapi.OpPut, storageapi.OpDelete:
		return p.single(caller, req)
	case storageapi.OpBatch:
		return p.batch(caller, req)
	default:
		return fail(storageapi.CodeUnsupported, "operation "+req.Op+" is not supported"), nil
	}
}

func (p *Provider) get(caller storageapi.Caller, req storageapi.Request) (storageapi.Response, error) {
	if req.Query == nil {
		return fail(storageapi.CodeUnsupported, "get requires a collection"), nil
	}
	dir, ok := p.dirs[req.Query.Collection]
	if !ok {
		return fail(storageapi.CodeNotFound, "unknown collection"), nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	stored, err := readStored(dir, req.ID)
	if errors.Is(err, os.ErrNotExist) {
		return fail(storageapi.CodeNotFound, "record not found"), nil
	}
	if err != nil {
		return fail(storageapi.CodeUnavailable, err.Error()), nil
	}
	record, recordErr := p.toRecord(req.Query.Collection, stored, caller, true)
	if recordErr != nil {
		return storageapi.Response{Error: recordErr}, nil
	}
	return storageapi.Response{Record: &record}, nil
}

func (p *Provider) list(caller storageapi.Caller, req storageapi.Request) (storageapi.Response, error) {
	if req.Query == nil {
		return fail(storageapi.CodeUnsupported, "list requires a query"), nil
	}
	dir, ok := p.dirs[req.Query.Collection]
	if !ok {
		return fail(storageapi.CodeNotFound, "unknown collection"), nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fail(storageapi.CodeUnavailable, err.Error()), nil
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		name := strings.TrimSuffix(entry.Name(), recordExt)
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), recordExt) {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	start := 0
	if req.Query.Cursor != "" {
		start = sort.SearchStrings(names, req.Query.Cursor) + 1
	}
	limit := storageapi.NormalizeLimit(req.Query.Limit)
	if limit > maxListLen {
		limit = maxListLen
	}
	end := start + limit
	if end > len(names) {
		end = len(names)
	}
	records := make([]storageapi.Record, 0, end-start)
	for _, name := range names[start:end] {
		id, err := decodeID(name)
		if err != nil {
			continue
		}
		stored, err := readStored(dir, id)
		if err != nil {
			continue
		}
		record, recordErr := p.toRecord(req.Query.Collection, stored, caller, req.Query.WithSecrets)
		if recordErr != nil {
			return storageapi.Response{Error: recordErr}, nil
		}
		records = append(records, record)
	}
	next := ""
	if end < len(names) && end > start {
		next = names[end-1]
	}
	return storageapi.Response{Records: records, Next: next}, nil
}

func (p *Provider) count(req storageapi.Request) (storageapi.Response, error) {
	if req.Query == nil {
		return fail(storageapi.CodeUnsupported, "count requires a query"), nil
	}
	dir, ok := p.dirs[req.Query.Collection]
	if !ok {
		return fail(storageapi.CodeNotFound, "unknown collection"), nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fail(storageapi.CodeUnavailable, err.Error()), nil
	}
	count := int64(0)
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), recordExt) {
			count++
		}
	}
	return storageapi.Response{Count: count}, nil
}

func (p *Provider) single(caller storageapi.Caller, req storageapi.Request) (storageapi.Response, error) {
	if len(req.Mutations) != 1 {
		return fail(storageapi.CodeUnsupported, req.Op+" requires exactly one mutation"), nil
	}
	record, storageErr := p.commit(caller, req.Mutations, "")
	if storageErr != nil {
		return storageapi.Response{Error: storageErr}, nil
	}
	if req.Op == storageapi.OpPut && record != nil {
		return storageapi.Response{Record: record}, nil
	}
	return storageapi.Response{}, nil
}

func (p *Provider) batch(caller storageapi.Caller, req storageapi.Request) (storageapi.Response, error) {
	if len(req.Mutations) == 0 {
		return fail(storageapi.CodeUnsupported, "empty batch"), nil
	}
	if _, storageErr := p.commit(caller, req.Mutations, req.Idempotency); storageErr != nil {
		return storageapi.Response{Error: storageErr}, nil
	}
	return storageapi.Response{}, nil
}

// commit validates every mutation first, then writes files with rollback. It
// returns the stored record when the batch is a single put.
func (p *Provider) commit(caller storageapi.Caller, mutations []storageapi.Mutation, idempotency string) (*storageapi.Record, *storageapi.Error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	var idempotencyFile string
	if idempotency != "" {
		idempotencyFile = p.idempotencyPath(caller.Module, idempotency)
		if _, err := os.Stat(idempotencyFile); err == nil {
			return nil, nil
		}
	}
	type change struct {
		collection storageapi.Collection
		id         string
		record     *storedRecord // nil deletes
	}
	affected := make(map[storageapi.Collection]map[string]storedRecord)
	var changes []change
	var lastPut *storageapi.Record
	for _, mutation := range mutations {
		dir, ok := p.dirs[mutation.Collection]
		if !ok {
			return nil, &storageapi.Error{Code: storageapi.CodeNotFound, Message: "unknown collection"}
		}
		current, loaded := affected[mutation.Collection]
		if !loaded {
			current = make(map[string]storedRecord)
			if err := loadCollection(dir, current); err != nil {
				return nil, &storageapi.Error{Code: storageapi.CodeUnavailable, Message: err.Error()}
			}
			affected[mutation.Collection] = current
		}
		switch mutation.Op {
		case storageapi.OpPut:
			if mutation.Record == nil {
				return nil, &storageapi.Error{Code: storageapi.CodeUnsupported, Message: "put requires a record"}
			}
			stored, storageErr := p.preparePut(mutation, current)
			if storageErr != nil {
				return nil, storageErr
			}
			current[stored.ID] = *stored
			changes = append(changes, change{collection: mutation.Collection, id: stored.ID, record: stored})
			record, recordErr := p.toRecord(mutation.Collection, *stored, caller, false)
			if recordErr != nil {
				return nil, recordErr
			}
			lastPut = &record
		case storageapi.OpDelete:
			currentRecord, exists := current[mutation.ID]
			if !exists {
				return nil, &storageapi.Error{Code: storageapi.CodeNotFound, Message: "record not found"}
			}
			if mutation.IfVersion != nil && currentRecord.Version != *mutation.IfVersion {
				return nil, &storageapi.Error{Code: storageapi.CodeConflict, Message: "stale version"}
			}
			delete(current, mutation.ID)
			changes = append(changes, change{collection: mutation.Collection, id: mutation.ID})
		default:
			return nil, &storageapi.Error{Code: storageapi.CodeUnsupported, Message: "unsupported mutation " + mutation.Op}
		}
	}
	undoLog := make([]undoEntry, 0, len(changes))
	for _, item := range changes {
		dir := p.dirs[item.collection]
		path := filepath.Join(dir, encodeID(item.id)+recordExt)
		original, readErr := os.ReadFile(path)
		existed := readErr == nil
		if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
			rollback(undoLog)
			return nil, &storageapi.Error{Code: storageapi.CodeUnavailable, Message: readErr.Error()}
		}
		undoLog = append(undoLog, undoEntry{path: path, content: original, existed: existed})
	}
	for index, item := range changes {
		path := undoLog[index].path
		if item.record == nil {
			if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
				rollback(undoLog)
				return nil, &storageapi.Error{Code: storageapi.CodeUnavailable, Message: err.Error()}
			}
			continue
		}
		content, err := json.Marshal(item.record)
		if err != nil {
			rollback(undoLog)
			return nil, &storageapi.Error{Code: storageapi.CodeUnavailable, Message: err.Error()}
		}
		if err := writeAtomic(path, content); err != nil {
			rollback(undoLog)
			return nil, &storageapi.Error{Code: storageapi.CodeUnavailable, Message: err.Error()}
		}
	}
	if idempotencyFile != "" {
		_ = os.WriteFile(idempotencyFile, []byte("1"), 0o600)
	}
	return lastPut, nil
}

func (p *Provider) preparePut(mutation storageapi.Mutation, current map[string]storedRecord) (*storedRecord, *storageapi.Error) {
	record := *mutation.Record
	if record.ID == "" {
		record.ID = newID()
	}
	existing, exists := current[record.ID]
	var version uint64
	if mutation.IfVersion != nil {
		if !exists {
			return nil, &storageapi.Error{Code: storageapi.CodeNotFound, Message: "record not found"}
		}
		if existing.Version != *mutation.IfVersion {
			return nil, &storageapi.Error{Code: storageapi.CodeConflict, Message: "stale version"}
		}
		version = existing.Version + 1
	} else {
		if exists {
			return nil, &storageapi.Error{Code: storageapi.CodeConflict, Message: "record already exists"}
		}
		version = 1
	}
	secrets, err := p.seal(record.Secrets)
	if err != nil {
		return nil, &storageapi.Error{Code: storageapi.CodeUnavailable, Message: err.Error()}
	}
	return &storedRecord{ID: record.ID, Version: version, Data: record.Data, Secrets: secrets}, nil
}

func (p *Provider) toRecord(collection storageapi.Collection, stored storedRecord, caller storageapi.Caller, withSecrets bool) (storageapi.Record, *storageapi.Error) {
	record := storageapi.Record{
		ID: stored.ID, Collection: collection, Version: stored.Version, Data: stored.Data,
	}
	if !caller.Secrets || !withSecrets {
		return record, nil
	}
	secrets, err := p.open(stored.Secrets)
	if err != nil {
		return storageapi.Record{}, &storageapi.Error{Code: storageapi.CodeUnavailable, Message: "decrypt secrets: " + err.Error()}
	}
	record.Secrets = secrets
	return record, nil
}

func (p *Provider) seal(plain json.RawMessage) (string, error) {
	if len(plain) == 0 {
		return "", nil
	}
	block, err := aes.NewCipher(p.key)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	sealed := gcm.Seal(nonce, nonce, plain, nil)
	return base64.RawURLEncoding.EncodeToString(sealed), nil
}

func (p *Provider) open(encoded string) (json.RawMessage, error) {
	if encoded == "" {
		return nil, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(p.key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	if len(raw) < gcm.NonceSize() {
		return nil, errors.New("ciphertext is truncated")
	}
	nonce, ciphertext := raw[:gcm.NonceSize()], raw[gcm.NonceSize():]
	plain, err := gcm.Open(nil, nonce, ciphertext, nil)
	if err != nil {
		return nil, err
	}
	return plain, nil
}

func loadCollection(dir string, records map[string]storedRecord) error {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), recordExt) {
			continue
		}
		id, err := decodeID(strings.TrimSuffix(entry.Name(), recordExt))
		if err != nil {
			continue
		}
		stored, err := readStored(dir, id)
		if err != nil {
			return err
		}
		records[id] = stored
	}
	return nil
}

func readStored(dir, id string) (storedRecord, error) {
	raw, err := os.ReadFile(filepath.Join(dir, encodeID(id)+recordExt))
	if err != nil {
		return storedRecord{}, err
	}
	var stored storedRecord
	if err := json.Unmarshal(raw, &stored); err != nil {
		return storedRecord{}, err
	}
	return stored, nil
}

func writeAtomic(path string, content []byte) error {
	temp := path + ".tmp"
	if err := os.WriteFile(temp, content, 0o600); err != nil {
		return err
	}
	return os.Rename(temp, path)
}

type undoEntry struct {
	path    string
	content []byte
	existed bool
}

func rollback(undoLog []undoEntry) {
	for index := len(undoLog) - 1; index >= 0; index-- {
		item := undoLog[index]
		if item.existed {
			_ = os.WriteFile(item.path, item.content, 0o600)
			continue
		}
		_ = os.Remove(item.path)
	}
}

func (p *Provider) idempotencyPath(module, key string) string {
	sum := sha256.Sum256([]byte(module + "\x00" + key))
	return filepath.Join(p.root, ".idempotency", hex.EncodeToString(sum[:]))
}

func loadOrCreateKey(root string) ([]byte, error) {
	path := filepath.Join(root, keyFile)
	raw, err := os.ReadFile(path)
	if err == nil {
		if len(raw) != keySize {
			return nil, errors.New("storage key has an invalid size")
		}
		return raw, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	key := make([]byte, keySize)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	if err := os.WriteFile(path, key, 0o600); err != nil {
		return nil, err
	}
	return key, nil
}

func collectionDir(root string, collection storageapi.Collection) (string, error) {
	parts := strings.Split(string(collection), "/")
	if len(parts) != 2 {
		return "", fmt.Errorf("collection %q must look like <owner>/<name>", collection)
	}
	for _, part := range parts {
		if part == "" || part == "." || part == ".." || strings.ContainsAny(part, `/\`) {
			return "", fmt.Errorf("invalid collection %q", collection)
		}
	}
	return filepath.Join(root, parts[0], parts[1]), nil
}

func encodeID(id string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(id))
}

func decodeID(encoded string) (string, error) {
	raw, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

func newID() string {
	buffer := make([]byte, 12)
	if _, err := rand.Read(buffer); err != nil {
		return "record"
	}
	return hex.EncodeToString(buffer)
}

func fail(code, message string) storageapi.Response {
	return storageapi.Response{Error: &storageapi.Error{Code: code, Message: message}}
}
