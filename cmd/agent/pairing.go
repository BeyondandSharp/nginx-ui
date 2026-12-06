package main

import (
	"crypto/ed25519"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"
)

const (
	upgradeConfirmationDomain = "nginx-ui-legacy-upgrade-response-v1"
	upgradeKeyInfo            = "nginx-ui/legacy-upgrade/hmac-sha256/v1"
)

type upgradeRequest struct {
	ControllerInstanceID string `json:"controller_instance_id"`
	PublicKey            string `json:"public_key"`
}

type upgradeResponse struct {
	CredentialID     string `json:"credential_id"`
	TargetInstanceID string `json:"target_instance_id"`
	Confirmation     string `json:"confirmation"`
}

type rotateRequest struct {
	PublicKey string `json:"public_key"`
}

// signUpgradeConfirmation mirrors internal/nodeauth.SignUpgradeConfirmation so
// the controller can prove it reached the node that holds the shared secret.
func signUpgradeConfirmation(secret []byte, controllerInstanceID string, publicKey []byte,
	credentialID, targetInstanceID string,
) (string, error) {
	if !validIdentifier(controllerInstanceID) {
		return "", errors.New("invalid legacy upgrade controller instance ID")
	}
	if len(publicKey) != ed25519.PublicKeySize {
		return "", errors.New("invalid legacy upgrade public key")
	}
	if !validIdentifier(credentialID) || !validIdentifier(targetInstanceID) {
		return "", errors.New("invalid legacy upgrade confirmation identifier")
	}

	key, err := hkdf.Key(sha256.New, secret, []byte(controllerInstanceID), upgradeKeyInfo, 32)
	if err != nil {
		return "", err
	}
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(upgradeConfirmationDomain))
	length := make([]byte, 4)
	for _, part := range [][]byte{publicKey, []byte(credentialID), []byte(targetInstanceID)} {
		binary.BigEndian.PutUint32(length, uint32(len(part)))
		_, _ = mac.Write(length)
		_, _ = mac.Write(part)
	}
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil)), nil
}

func isUUID(value string) bool {
	if len(value) != 36 {
		return false
	}
	for i, char := range value {
		switch i {
		case 8, 13, 18, 23:
			if char != '-' {
				return false
			}
		default:
			isHex := (char >= '0' && char <= '9') ||
				(char >= 'a' && char <= 'f') ||
				(char >= 'A' && char <= 'F')
			if !isHex {
				return false
			}
		}
	}
	return true
}

func (s *server) handlePairUpgrade(w http.ResponseWriter, r *http.Request) {
	verified, ok := principalFromContext(r.Context())
	if !ok || verified.AuthMethod != authMethodLegacy {
		writeJSON(w, http.StatusForbidden, map[string]any{"message": "legacy node authentication is required"})
		return
	}
	secret := strings.TrimSpace(s.cfg.NodeSecret)
	if secret == "" {
		writeJSON(w, http.StatusForbidden, map[string]any{"message": "node secret is not configured"})
		return
	}

	var request upgradeRequest
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"message": err.Error()})
		return
	}
	if !isUUID(request.ControllerInstanceID) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"message": "invalid controller instance ID"})
		return
	}
	publicKey, err := base64.RawURLEncoding.DecodeString(request.PublicKey)
	if err != nil || len(publicKey) != ed25519.PublicKeySize {
		writeJSON(w, http.StatusBadRequest, map[string]any{"message": "invalid Ed25519 public key"})
		return
	}

	credentialID, err := s.store.issue(request.ControllerInstanceID, publicKey, time.Now())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"message": err.Error()})
		return
	}
	confirmation, err := signUpgradeConfirmation([]byte(secret), request.ControllerInstanceID,
		publicKey, credentialID, s.cfg.NodeInstanceID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"message": err.Error()})
		return
	}
	writeJSON(w, http.StatusCreated, upgradeResponse{
		CredentialID:     credentialID,
		TargetInstanceID: s.cfg.NodeInstanceID,
		Confirmation:     confirmation,
	})
}

func (s *server) handleRotationBegin(w http.ResponseWriter, r *http.Request) {
	verified, ok := principalFromContext(r.Context())
	if !ok || verified.CredentialID != r.PathValue("credential_id") {
		writeJSON(w, http.StatusForbidden, map[string]any{"message": "credential does not own this rotation"})
		return
	}
	var request rotateRequest
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"message": err.Error()})
		return
	}
	publicKey, err := base64.RawURLEncoding.DecodeString(request.PublicKey)
	if err != nil || len(publicKey) != ed25519.PublicKeySize {
		writeJSON(w, http.StatusBadRequest, map[string]any{"message": "invalid Ed25519 public key"})
		return
	}
	if err := s.store.beginRotation(verified.CredentialID, publicKey); err != nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"message": "credential not found"})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) handleRotationConfirm(w http.ResponseWriter, r *http.Request) {
	verified, ok := principalFromContext(r.Context())
	if !ok || verified.CredentialID != r.PathValue("credential_id") {
		writeJSON(w, http.StatusForbidden, map[string]any{"message": "credential does not own this rotation"})
		return
	}
	if err := s.store.confirmRotation(verified.CredentialID, time.Now()); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"message": err.Error()})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
