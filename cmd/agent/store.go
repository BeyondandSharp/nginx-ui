package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const (
	credentialStatusActive   = "active"
	credentialStatusRotating = "rotating"
	credentialStatusRevoked  = "revoked"

	// credentialRotationRecoveryGrace keeps the previous key usable for a short
	// while after a rotation, so a controller that already signed with it is not
	// locked out mid-flight.
	credentialRotationRecoveryGrace = 10 * time.Minute
)

// controllerCredential mirrors the node side record of a controller key pair.
// The agent keeps it in a JSON file instead of a database.
type controllerCredential struct {
	CredentialID         string     `json:"credential_id"`
	ControllerInstanceID string     `json:"controller_instance_id"`
	PublicKey            []byte     `json:"public_key"`
	PreviousPublicKey    []byte     `json:"previous_public_key,omitempty"`
	PreviousValidUntil   *time.Time `json:"previous_valid_until,omitempty"`
	PendingPublicKey     []byte     `json:"pending_public_key,omitempty"`
	Status               string     `json:"status"`
	CreatedAt            time.Time  `json:"created_at"`
	LastUsedAt           *time.Time `json:"last_used_at,omitempty"`
	RevokedAt            *time.Time `json:"revoked_at,omitempty"`
}

// credentialStore persists controller credentials with 0600 permissions.
type credentialStore struct {
	mu          sync.Mutex
	path        string
	credentials []*controllerCredential
}

func openCredentialStore(path string) (*credentialStore, error) {
	store := &credentialStore{path: path}
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return store, nil
		}
		return nil, err
	}
	if len(raw) == 0 {
		return store, nil
	}
	if err := json.Unmarshal(raw, &store.credentials); err != nil {
		return nil, err
	}
	return store, nil
}

func (s *credentialStore) saveLocked() error {
	raw, err := json.MarshalIndent(s.credentials, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	if err := fsRenameWithRetry(tmp, s.path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// usable returns the credential a signed request may authenticate with.
func (s *credentialStore) usable(credentialID string) *controllerCredential {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, credential := range s.credentials {
		if credential.CredentialID != credentialID {
			continue
		}
		if credential.RevokedAt != nil {
			return nil
		}
		if credential.Status != credentialStatusActive && credential.Status != credentialStatusRotating {
			return nil
		}
		return credential
	}
	return nil
}

func (s *credentialStore) touch(credentialID string, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, credential := range s.credentials {
		if credential.CredentialID == credentialID {
			used := now
			credential.LastUsedAt = &used
			_ = s.saveLocked()
			return
		}
	}
}

// issue revokes every credential of the controller instance and stores a new one.
func (s *credentialStore) issue(controllerInstanceID string, publicKey []byte, now time.Time) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	for _, credential := range s.credentials {
		if credential.ControllerInstanceID == controllerInstanceID && credential.RevokedAt == nil {
			revoked := now
			credential.RevokedAt = &revoked
			credential.Status = credentialStatusRevoked
		}
	}

	credentialID, err := newUUID()
	if err != nil {
		return "", err
	}
	s.credentials = append(s.credentials, &controllerCredential{
		CredentialID:         credentialID,
		ControllerInstanceID: controllerInstanceID,
		PublicKey:            append([]byte(nil), publicKey...),
		Status:               credentialStatusActive,
		CreatedAt:            now,
	})
	if err := s.saveLocked(); err != nil {
		return "", err
	}
	return credentialID, nil
}

func (s *credentialStore) beginRotation(credentialID string, publicKey []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, credential := range s.credentials {
		if credential.CredentialID != credentialID || credential.RevokedAt != nil {
			continue
		}
		credential.PendingPublicKey = append([]byte(nil), publicKey...)
		credential.Status = credentialStatusRotating
		return s.saveLocked()
	}
	return errors.New("credential not found")
}

func (s *credentialStore) confirmRotation(credentialID string, now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, credential := range s.credentials {
		if credential.CredentialID != credentialID || credential.RevokedAt != nil {
			continue
		}
		if len(credential.PendingPublicKey) == 0 {
			if credential.Status == credentialStatusActive {
				return nil
			}
			return errors.New("credential has no pending rotation")
		}
		previousValidUntil := now.Add(credentialRotationRecoveryGrace)
		credential.PreviousPublicKey = credential.PublicKey
		credential.PreviousValidUntil = &previousValidUntil
		credential.PublicKey = credential.PendingPublicKey
		credential.PendingPublicKey = nil
		credential.Status = credentialStatusActive
		return s.saveLocked()
	}
	return errors.New("credential not found")
}

// dataDirFile joins a file name to the configuration directory.
func dataDirFile(cfg *agentConfig, name string) string {
	return filepath.Join(cfg.DataDir, name)
}
