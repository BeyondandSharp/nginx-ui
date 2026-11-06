package agent

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/nodeauth/signing"
	"github.com/google/uuid"
)

const (
	credentialStatusActive   = "active"
	credentialStatusRotating = "rotating"
	credentialStatusRevoked  = "revoked"

	rotationRecoveryGrace = 10 * time.Minute
	touchPersistInterval  = time.Minute
)

// Store persists the agent instance identity and the controller public keys
// this agent trusts. It implements signing.Store with owner-only JSON files
// instead of a database.
type Store struct {
	mu              sync.Mutex
	credentials     []storedCredential
	credentialsPath string
	instancePath    string
	instanceID      string
	lastPersist     time.Time
	now             func() time.Time
}

// PairResult is the identity an agent issues during pairing.
type PairResult struct {
	CredentialID     string
	TargetInstanceID string
}

type storedCredential struct {
	CredentialID         string     `json:"credential_id"`
	ControllerInstanceID string     `json:"controller_instance_id"`
	PublicKey            string     `json:"public_key"`
	PreviousPublicKey    string     `json:"previous_public_key,omitempty"`
	PreviousValidUntil   *time.Time `json:"previous_valid_until,omitempty"`
	PendingPublicKey     string     `json:"pending_public_key,omitempty"`
	Status               string     `json:"status"`
	RevokedAt            *time.Time `json:"revoked_at,omitempty"`
	CreatedAt            time.Time  `json:"created_at"`
	LastUsedAt           *time.Time `json:"last_used_at,omitempty"`
}

type credentialFile struct {
	Credentials []storedCredential `json:"credentials"`
}

// OpenStore loads or initializes the agent state below dataDir. instanceID, when
// non-empty, overrides the persisted identity.
func OpenStore(dataDir, instanceID string) (*Store, error) {
	if dataDir == "" {
		return nil, errors.New("agent data directory is required")
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, fmt.Errorf("create agent data directory: %w", err)
	}
	store := &Store{
		credentialsPath: filepath.Join(dataDir, "credentials.json"),
		instancePath:    filepath.Join(dataDir, "instance"),
		now:             time.Now,
	}
	if err := store.loadInstance(instanceID); err != nil {
		return nil, err
	}
	if err := store.loadCredentials(); err != nil {
		return nil, err
	}
	return store, nil
}

// InstanceID returns the stable identity advertised in Info and used as the
// signature target.
func (s *Store) InstanceID() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.instanceID
}

// LookupControllerCredential implements signing.Store.
func (s *Store) LookupControllerCredential(_ context.Context, credentialID string) (*signing.Credential, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	index := s.find(credentialID)
	if index < 0 {
		return nil, signing.ErrCredentialUnknown
	}
	record := s.credentials[index]
	if record.Status != credentialStatusActive && record.Status != credentialStatusRotating {
		return nil, signing.ErrCredentialUnknown
	}
	if record.RevokedAt != nil {
		return nil, signing.ErrCredentialUnknown
	}
	publicKey, err := base64.RawURLEncoding.DecodeString(record.PublicKey)
	if err != nil || len(publicKey) != ed25519.PublicKeySize {
		return nil, signing.ErrCredentialUnknown
	}
	var previous []byte
	if record.PreviousPublicKey != "" {
		previous, _ = base64.RawURLEncoding.DecodeString(record.PreviousPublicKey)
	}
	return &signing.Credential{
		CredentialID:         record.CredentialID,
		ControllerInstanceID: record.ControllerInstanceID,
		PublicKey:            publicKey,
		PreviousPublicKey:    previous,
		PreviousValidUntil:   record.PreviousValidUntil,
	}, nil
}

// TouchControllerCredential implements signing.Store. Persistence is throttled
// so a busy controller does not rewrite the file on every request.
func (s *Store) TouchControllerCredential(_ context.Context, credentialID string, at time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	index := s.find(credentialID)
	if index < 0 {
		return signing.ErrCredentialUnknown
	}
	s.credentials[index].LastUsedAt = &at
	if !s.lastPersist.IsZero() && at.Sub(s.lastPersist) < touchPersistInterval {
		return nil
	}
	return s.persistLocked()
}

// Pair registers a controller public key. A repeated pairing from the same
// controller replaces its previous credential so retries do not accumulate.
func (s *Store) Pair(_ context.Context, controllerInstanceID string, publicKey ed25519.PublicKey) (PairResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(publicKey) != ed25519.PublicKeySize {
		return PairResult{}, errors.New("invalid Ed25519 public key")
	}
	now := s.now()
	kept := make([]storedCredential, 0, len(s.credentials))
	for _, record := range s.credentials {
		if record.ControllerInstanceID == controllerInstanceID {
			continue
		}
		kept = append(kept, record)
	}
	s.credentials = kept
	record := storedCredential{
		CredentialID:         uuid.NewString(),
		ControllerInstanceID: controllerInstanceID,
		PublicKey:            base64.RawURLEncoding.EncodeToString(publicKey),
		Status:               credentialStatusActive,
		CreatedAt:            now,
	}
	s.credentials = append(s.credentials, record)
	if err := s.persistLocked(); err != nil {
		return PairResult{}, err
	}
	return PairResult{CredentialID: record.CredentialID, TargetInstanceID: s.instanceID}, nil
}

// BeginRotation records the controller's pending public key.
func (s *Store) BeginRotation(credentialID string, publicKey ed25519.PublicKey) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(publicKey) != ed25519.PublicKeySize {
		return errors.New("invalid Ed25519 public key")
	}
	index := s.find(credentialID)
	if index < 0 {
		return signing.ErrCredentialUnknown
	}
	record := &s.credentials[index]
	if record.RevokedAt != nil {
		return signing.ErrCredentialUnknown
	}
	record.PendingPublicKey = base64.RawURLEncoding.EncodeToString(publicKey)
	record.Status = credentialStatusRotating
	return s.persistLocked()
}

// ConfirmRotation promotes the pending key and keeps the previous key valid for
// the recovery grace period.
func (s *Store) ConfirmRotation(credentialID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	index := s.find(credentialID)
	if index < 0 {
		return signing.ErrCredentialUnknown
	}
	record := &s.credentials[index]
	if record.PendingPublicKey == "" {
		if record.Status == credentialStatusActive {
			return nil
		}
		return errors.New("credential has no pending rotation")
	}
	record.PreviousPublicKey = record.PublicKey
	validUntil := s.now().Add(rotationRecoveryGrace)
	record.PreviousValidUntil = &validUntil
	record.PublicKey = record.PendingPublicKey
	record.PendingPublicKey = ""
	record.Status = credentialStatusActive
	return s.persistLocked()
}

// Revoke removes a credential.
func (s *Store) Revoke(credentialID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	index := s.find(credentialID)
	if index < 0 {
		return nil
	}
	now := s.now()
	s.credentials[index].Status = credentialStatusRevoked
	s.credentials[index].RevokedAt = &now
	return s.persistLocked()
}

func (s *Store) find(credentialID string) int {
	for i := range s.credentials {
		if s.credentials[i].CredentialID == credentialID {
			return i
		}
	}
	return -1
}

func (s *Store) loadInstance(override string) error {
	if override != "" {
		if _, err := uuid.Parse(override); err != nil {
			return fmt.Errorf("invalid instance ID: %w", err)
		}
		s.instanceID = override
		return s.writeInstance()
	}
	content, err := os.ReadFile(s.instancePath)
	if err == nil {
		value := string(content)
		if _, parseErr := uuid.Parse(value); parseErr == nil {
			s.instanceID = value
			return nil
		}
		return errors.New("agent instance file is corrupt; remove it to generate a new identity")
	}
	if !os.IsNotExist(err) {
		return fmt.Errorf("read agent instance: %w", err)
	}
	s.instanceID = uuid.NewString()
	return s.writeInstance()
}

func (s *Store) writeInstance() error {
	return writePrivateFile(s.instancePath, []byte(s.instanceID))
}

func (s *Store) loadCredentials() error {
	content, err := os.ReadFile(s.credentialsPath)
	if os.IsNotExist(err) {
		s.credentials = nil
		return nil
	}
	if err != nil {
		return fmt.Errorf("read agent credentials: %w", err)
	}
	var file credentialFile
	if err := json.Unmarshal(content, &file); err != nil {
		return fmt.Errorf("agent credentials file is corrupt: %w", err)
	}
	s.credentials = file.Credentials
	return nil
}

func (s *Store) persistLocked() error {
	payload, err := json.MarshalIndent(credentialFile{Credentials: s.credentials}, "", "  ")
	if err != nil {
		return err
	}
	if err := writePrivateFile(s.credentialsPath, payload); err != nil {
		return err
	}
	s.lastPersist = s.now()
	return nil
}

func writePrivateFile(path string, content []byte) error {
	dir := filepath.Dir(path)
	temporary, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	name := temporary.Name()
	defer os.Remove(name)
	if err := temporary.Chmod(0o600); err != nil {
		_ = temporary.Close()
		return err
	}
	if _, err := temporary.Write(content); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Sync(); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	return os.Rename(name, path)
}
