package storage

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/storageapi"
)

const (
	// GatewayPath is the path the gateway serves on its listener.
	GatewayPath = "/request"
	// DefaultTokenTTL is how long an artifact storage token stays valid.
	DefaultTokenTTL = 15 * time.Minute
	// maxGatewayBody bounds one gateway request.
	maxGatewayBody = 8 << 20
)

// Scope is the identity and grants a storage token carries. It is bound to one
// module, one node and a short expiry.
type Scope struct {
	Module      string                  `json:"module"`
	Collections []storageapi.Collection `json:"collections"`
	NodeID      uint64                  `json:"node_id,omitempty"`
	Secrets     bool                    `json:"secrets,omitempty"`
	ExpiresAt   int64                   `json:"expires_at"`
}

// TokenEnv names are delivered to an artifact module's environment.
const (
	EnvEndpoint    = "NGINX_UI_STORAGE_ENDPOINT"
	EnvToken       = "NGINX_UI_STORAGE_TOKEN"
	EnvCollections = "NGINX_UI_STORAGE_COLLECTIONS"
)

// NewKey returns a random per-process token key.
func NewKey() ([]byte, error) {
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	return key, nil
}

// IssueToken signs a scoped token with the gateway key.
func IssueToken(key []byte, scope Scope) (string, error) {
	if len(key) == 0 {
		return "", errors.New("storage token key is required")
	}
	if scope.Module == "" {
		return "", errors.New("storage token needs a module")
	}
	if scope.ExpiresAt == 0 {
		scope.ExpiresAt = time.Now().Add(DefaultTokenTTL).Unix()
	}
	payload, err := json.Marshal(scope)
	if err != nil {
		return "", err
	}
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write(payload)
	return base64.RawURLEncoding.EncodeToString(payload) + "." +
		base64.RawURLEncoding.EncodeToString(mac.Sum(nil)), nil
}

// VerifyToken validates the signature and expiry and returns the scope.
func VerifyToken(key []byte, raw string, now time.Time) (Scope, error) {
	parts := strings.Split(raw, ".")
	if len(parts) != 2 {
		return Scope{}, errors.New("invalid storage token")
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return Scope{}, errors.New("invalid storage token payload")
	}
	signature, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return Scope{}, errors.New("invalid storage token signature")
	}
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write(payload)
	if !hmac.Equal(signature, mac.Sum(nil)) {
		return Scope{}, errors.New("storage token signature mismatch")
	}
	var scope Scope
	if err := json.Unmarshal(payload, &scope); err != nil {
		return Scope{}, errors.New("invalid storage token payload")
	}
	if scope.Module == "" || scope.ExpiresAt == 0 {
		return Scope{}, errors.New("incomplete storage token")
	}
	if !now.Before(time.Unix(scope.ExpiresAt, 0)) {
		return Scope{}, errors.New("storage token expired")
	}
	return scope, nil
}

// Gateway serves storage requests for artifact modules over a loopback or Unix
// socket listener. The host creates one and starts it next to the module host.
type Gateway struct {
	broker storageapi.Broker
	key    []byte
	now    func() time.Time
}

// NewGateway returns a gateway that verifies tokens with key and forwards to
// broker.
func NewGateway(broker storageapi.Broker, key []byte) *Gateway {
	return &Gateway{broker: broker, key: key, now: time.Now}
}

// Env returns the environment an artifact module needs to reach the gateway.
func (g *Gateway) Env(endpoint string, scope Scope) (map[string]string, error) {
	token, err := IssueToken(g.key, scope)
	if err != nil {
		return nil, err
	}
	collections := make([]string, 0, len(scope.Collections))
	for _, collection := range scope.Collections {
		collections = append(collections, string(collection))
	}
	return map[string]string{
		EnvEndpoint:    endpoint,
		EnvToken:       token,
		EnvCollections: strings.Join(collections, ","),
	}, nil
}

// ServeHTTP implements the gateway protocol: POST GatewayPath with a bearer
// token and a storageapi.Request body.
func (g *Gateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	if token == "" || token == r.Header.Get("Authorization") {
		http.Error(w, "missing bearer token", http.StatusUnauthorized)
		return
	}
	scope, err := VerifyToken(g.key, token, g.now())
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxGatewayBody))
	if err != nil {
		http.Error(w, "read request", http.StatusBadRequest)
		return
	}
	var req storageapi.Request
	if err := json.Unmarshal(body, &req); err != nil {
		http.Error(w, "decode request", http.StatusBadRequest)
		return
	}
	for _, collection := range requestCollections(req) {
		if !scopeAllows(scope, collection) {
			writeGatewayResponse(w, storageapi.Response{Error: &storageapi.Error{
				Code: storageapi.CodeDenied, Message: "collection " + string(collection) + " is outside the token scope",
			}})
			return
		}
	}
	resp, err := g.broker.Serve(r.Context(), storageapi.Caller{
		Module: scope.Module, NodeID: scope.NodeID, Secrets: scope.Secrets,
	}, req)
	if err != nil {
		writeGatewayResponse(w, storageapi.Response{Error: &storageapi.Error{
			Code: storageapi.CodeUnavailable, Message: err.Error(),
		}})
		return
	}
	writeGatewayResponse(w, resp)
}

func scopeAllows(scope Scope, collection storageapi.Collection) bool {
	for _, granted := range scope.Collections {
		if granted == collection {
			return true
		}
	}
	return false
}

func writeGatewayResponse(w http.ResponseWriter, response storageapi.Response) {
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(response); err != nil {
		http.Error(w, "write response", http.StatusInternalServerError)
	}
}
