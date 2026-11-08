package runtimecore

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	bolt "go.etcd.io/bbolt"
)

// Local store buckets. The store is deliberately small: it records what this
// shell applied and what exists locally so the controller can offer an explicit
// import. It is not a copy of the controller database.
var (
	bucketJournal   = []byte("journal")
	bucketApplied   = []byte("applied_files")
	bucketInventory = []byte("inventory")
	bucketState     = []byte("apply_state")
)

const localStoreFileName = "agent.db"

// AppliedFile is the last known state of a file written by the controller.
type AppliedFile struct {
	Path   string    `json:"path"`
	SHA256 string    `json:"sha256"`
	Size   int64     `json:"size,omitempty"`
	At     time.Time `json:"at"`
	Reason string    `json:"reason,omitempty"`
}

// localStore is the shell's embedded key-value database.
type localStore struct {
	db *bolt.DB
}

func openLocalStore(dataDir string) (*localStore, error) {
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, fmt.Errorf("runtimecore: create data directory: %w", err)
	}
	path := filepath.Join(dataDir, localStoreFileName)
	db, err := bolt.Open(path, 0o600, &bolt.Options{Timeout: 5 * time.Second})
	if err != nil {
		return nil, fmt.Errorf("runtimecore: open local store: %w", err)
	}
	store := &localStore{db: db}
	if err := db.Update(func(tx *bolt.Tx) error {
		for _, name := range [][]byte{bucketJournal, bucketApplied, bucketInventory, bucketState} {
			if _, err := tx.CreateBucketIfNotExists(name); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("runtimecore: initialize local store: %w", err)
	}
	if err := store.migrateJournalJSON(dataDir); err != nil {
		_ = db.Close()
		return nil, err
	}
	return store, nil
}

func (s *localStore) Close() error { return s.db.Close() }

// migrateJournalJSON imports the legacy journal.json once and renames it so a
// downgrade does not lose it.
func (s *localStore) migrateJournalJSON(dataDir string) error {
	legacy := filepath.Join(dataDir, "journal.json")
	content, err := os.ReadFile(legacy)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("runtimecore: read legacy journal: %w", err)
	}
	var journal agentapi.Journal
	if err := json.Unmarshal(content, &journal); err != nil {
		return fmt.Errorf("runtimecore: parse legacy journal: %w", err)
	}
	if len(journal.Entries) > 0 {
		if err := s.replaceJournal(journal.Entries); err != nil {
			return err
		}
	}
	if err := os.Rename(legacy, legacy+".migrated"); err != nil {
		return fmt.Errorf("runtimecore: retire legacy journal: %w", err)
	}
	return nil
}

// AppendJournal appends one record and keeps at most max entries.
func (s *localStore) AppendJournal(record agentapi.ApplyRecord, max int) error {
	return s.db.Update(func(tx *bolt.Tx) error {
		bucket := tx.Bucket(bucketJournal)
		entries, err := journalFromBucket(bucket)
		if err != nil {
			return err
		}
		entries = append(entries, record)
		if max > 0 && len(entries) > max {
			entries = entries[len(entries)-max:]
		}
		return writeJournal(bucket, entries)
	})
}

func (s *localStore) replaceJournal(entries []agentapi.ApplyRecord) error {
	return s.db.Update(func(tx *bolt.Tx) error {
		if err := tx.DeleteBucket(bucketJournal); err != nil {
			return err
		}
		recreated, err := tx.CreateBucket(bucketJournal)
		if err != nil {
			return err
		}
		return writeJournal(recreated, entries)
	})
}

func journalFromBucket(bucket *bolt.Bucket) ([]agentapi.ApplyRecord, error) {
	entries := make([]agentapi.ApplyRecord, 0)
	err := bucket.ForEach(func(_ []byte, value []byte) error {
		var record agentapi.ApplyRecord
		if err := json.Unmarshal(value, &record); err != nil {
			return err
		}
		entries = append(entries, record)
		return nil
	})
	return entries, err
}

func writeJournal(bucket *bolt.Bucket, entries []agentapi.ApplyRecord) error {
	if err := bucket.ForEach(func(key, _ []byte) error { return bucket.Delete(key) }); err != nil {
		return err
	}
	for index, record := range entries {
		payload, err := json.Marshal(record)
		if err != nil {
			return err
		}
		key := make([]byte, 8)
		binary.BigEndian.PutUint64(key, uint64(index))
		if err := bucket.Put(key, payload); err != nil {
			return err
		}
	}
	return nil
}

// Journal returns the stored records in append order.
func (s *localStore) Journal() (agentapi.Journal, error) {
	var entries []agentapi.ApplyRecord
	err := s.db.View(func(tx *bolt.Tx) error {
		var err error
		entries, err = journalFromBucket(tx.Bucket(bucketJournal))
		return err
	})
	return agentapi.Journal{Entries: entries}, err
}

// RecordApplied persists the last write state of every applied file.
func (s *localStore) RecordApplied(files []agentapi.FileState, at time.Time, reason string) error {
	if len(files) == 0 {
		return nil
	}
	return s.db.Update(func(tx *bolt.Tx) error {
		bucket := tx.Bucket(bucketApplied)
		for _, file := range files {
			state := AppliedFile{Path: file.Path, SHA256: file.SHA256, Size: file.Size, At: at, Reason: reason}
			payload, err := json.Marshal(state)
			if err != nil {
				return err
			}
			if err := bucket.Put([]byte(file.Path), payload); err != nil {
				return err
			}
		}
		return nil
	})
}

// AppliedFiles returns the stored last-write state, ordered by path.
func (s *localStore) AppliedFiles() ([]AppliedFile, error) {
	items := make([]AppliedFile, 0)
	err := s.db.View(func(tx *bolt.Tx) error {
		return tx.Bucket(bucketApplied).ForEach(func(_ []byte, value []byte) error {
			var state AppliedFile
			if err := json.Unmarshal(value, &state); err != nil {
				return err
			}
			items = append(items, state)
			return nil
		})
	})
	return items, err
}

// ReplaceInventory stores the current local inventory.
func (s *localStore) ReplaceInventory(entries []agentapi.InventoryEntry) error {
	return s.db.Update(func(tx *bolt.Tx) error {
		if err := tx.DeleteBucket(bucketInventory); err != nil {
			return err
		}
		bucket, err := tx.CreateBucket(bucketInventory)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			payload, err := json.Marshal(entry)
			if err != nil {
				return err
			}
			if err := bucket.Put([]byte(entry.Path), payload); err != nil {
				return err
			}
		}
		return nil
	})
}

// Inventory returns the stored inventory.
func (s *localStore) Inventory() ([]agentapi.InventoryEntry, error) {
	items := make([]agentapi.InventoryEntry, 0)
	err := s.db.View(func(tx *bolt.Tx) error {
		return tx.Bucket(bucketInventory).ForEach(func(_ []byte, value []byte) error {
			var entry agentapi.InventoryEntry
			if err := json.Unmarshal(value, &entry); err != nil {
				return err
			}
			items = append(items, entry)
			return nil
		})
	})
	return items, err
}

// SetState stores one opaque controller revision marker.
func (s *localStore) SetState(key, value string) error {
	return s.db.Update(func(tx *bolt.Tx) error {
		return tx.Bucket(bucketState).Put([]byte(key), []byte(value))
	})
}

// State returns one stored marker.
func (s *localStore) State(key string) (string, error) {
	var value string
	err := s.db.View(func(tx *bolt.Tx) error {
		value = string(tx.Bucket(bucketState).Get([]byte(key)))
		return nil
	})
	return value, err
}
