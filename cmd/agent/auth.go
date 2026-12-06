package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The signature scheme mirrors internal/nodeauth so a controller signs requests
// for the standalone agent exactly as it does for the full binary.
const (
	signatureLabel     = "nginxui"
	signatureTag       = "nginx-ui-node-v1"
	signatureLifetime  = 60 * time.Second
	signatureClockSkew = 60 * time.Second

	credentialIDHeader   = "X-Nginx-UI-Credential-ID"
	targetInstanceHeader = "X-Nginx-UI-Target-Instance"
	contentDigestHeader  = "Content-Digest"
	signatureInputHeader = "Signature-Input"
	signatureHeader      = "Signature"
	legacySecretHeader   = "X-Node-Secret"

	coveredComponentParameters = "(\"@method\" \"@path\" \"@query\" \"content-digest\" \"x-nginx-ui-credential-id\" \"x-nginx-ui-target-instance\")"

	algorithmEd25519 = "ed25519"
	algorithmHMAC    = "hmac-sha256"

	sharedSecretKeyID   = "node-secret"
	sharedSecretKeyInfo = "nginx-ui/node-shared-secret/hmac-sha256/v1"

	authMethodLegacy = "legacy_secret"
	authMethodPaired = "paired_ed25519"

	maxRequestBodySize int64 = 128 << 20

	replayWindow   = 2 * time.Minute
	maxReplayItems = 10000
)

type principal struct {
	CredentialID         string
	ControllerInstanceID string
	AuthMethod           string
}

type principalKey struct{}

func principalFromContext(ctx context.Context) (*principal, bool) {
	value, ok := ctx.Value(principalKey{}).(*principal)
	return value, ok && value != nil
}

type signatureMetadata struct {
	created      int64
	expires      int64
	nonce        string
	credentialID string
	algorithm    string
	parameters   string
}

type replayEntry struct {
	key       string
	expiresAt time.Time
}

type replayCache struct {
	mu      sync.Mutex
	entries map[string]time.Time
	order   []replayEntry
	limit   int
}

func newReplayCache(limit int) *replayCache {
	if limit <= 0 {
		limit = maxReplayItems
	}
	return &replayCache{entries: make(map[string]time.Time), limit: limit}
}

func (c *replayCache) use(key string, now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()

	for len(c.order) > 0 {
		entry := c.order[0]
		if entry.expiresAt.After(now) {
			break
		}
		c.order = c.order[1:]
		if current, ok := c.entries[entry.key]; ok && current.Equal(entry.expiresAt) {
			delete(c.entries, entry.key)
		}
	}
	if expiresAt, ok := c.entries[key]; ok && expiresAt.After(now) {
		return false
	}
	if len(c.entries) >= c.limit {
		return false
	}
	expiresAt := now.Add(replayWindow)
	c.entries[key] = expiresAt
	c.order = append(c.order, replayEntry{key: key, expiresAt: expiresAt})
	return true
}

type authenticator struct {
	cfg    *agentConfig
	store  *credentialStore
	replay *replayCache
	now    func() time.Time
}

func newAuthenticator(cfg *agentConfig, store *credentialStore) *authenticator {
	return &authenticator{cfg: cfg, store: store, replay: newReplayCache(maxReplayItems), now: time.Now}
}

// verify authenticates a controller request and returns its principal.
func (a *authenticator) verify(r *http.Request) (*principal, error) {
	if r.URL.Query().Has("node_secret") {
		return nil, errors.New("node credentials are not accepted in query parameters")
	}
	if r.Header.Get(signatureInputHeader) != "" || r.Header.Get(signatureHeader) != "" {
		return a.verifySigned(r)
	}
	secret := strings.TrimSpace(r.Header.Get(legacySecretHeader))
	if secret == "" {
		return nil, errors.New("node authentication is required")
	}
	configured := a.cfg.NodeSecret
	if configured == "" || len(secret) != len(configured) ||
		subtle.ConstantTimeCompare([]byte(secret), []byte(configured)) != 1 {
		return nil, errors.New("legacy node authentication failed")
	}
	return &principal{CredentialID: "legacy", ControllerInstanceID: "legacy", AuthMethod: authMethodLegacy}, nil
}

func (a *authenticator) verifySigned(r *http.Request) (*principal, error) {
	if r.ContentLength > maxRequestBodySize {
		return nil, fmt.Errorf("node request body is too large: limit is %d bytes", maxRequestBodySize)
	}
	body, err := readBody(r)
	if err != nil {
		return nil, err
	}

	metadata, err := parseSignatureInput(r.Header)
	if err != nil {
		return nil, err
	}
	if credentialID := singleHeaderValue(r.Header, credentialIDHeader); credentialID == "" || credentialID != metadata.credentialID {
		return nil, errors.New("node signature credential identifier mismatch")
	}
	if err := validateSignatureTime(metadata, a.now()); err != nil {
		return nil, err
	}

	if metadata.algorithm == algorithmHMAC {
		return a.verifySharedSecret(r, metadata, body)
	}

	if target := singleHeaderValue(r.Header, targetInstanceHeader); target == "" || target != a.cfg.NodeInstanceID {
		return nil, errors.New("node signature target does not match this instance")
	}
	credential := a.store.usable(metadata.credentialID)
	if credential == nil {
		return nil, errors.New("node signing credential is unknown or revoked")
	}

	signature, err := parseSignature(r.Header, ed25519.SignatureSize)
	if err != nil {
		return nil, err
	}
	base := []byte(buildSignatureBase(r, metadata.parameters))
	if !verifyCredentialSignature(credential, base, signature, a.now()) {
		return nil, errors.New("node request signature is invalid")
	}
	if !a.replay.use(metadata.credentialID+":"+metadata.nonce, a.now()) {
		return nil, errors.New("node request nonce was already used")
	}
	if err := verifyBodyDigest(r, body); err != nil {
		return nil, err
	}
	a.store.touch(metadata.credentialID, a.now())
	return &principal{
		CredentialID:         credential.CredentialID,
		ControllerInstanceID: credential.ControllerInstanceID,
		AuthMethod:           authMethodPaired,
	}, nil
}

func (a *authenticator) verifySharedSecret(r *http.Request, metadata signatureMetadata, body []byte) (*principal, error) {
	if metadata.credentialID != sharedSecretKeyID ||
		singleHeaderValue(r.Header, targetInstanceHeader) != sharedSecretKeyID {
		return nil, errors.New("node signature identifiers do not match a shared secret")
	}
	secret := strings.TrimSpace(a.cfg.NodeSecret)
	if secret == "" {
		return nil, errors.New("node secret is not configured")
	}
	signature, err := parseSignature(r.Header, sha256.Size)
	if err != nil {
		return nil, err
	}
	expected, err := sharedSecretSignature([]byte(secret), []byte(buildSignatureBase(r, metadata.parameters)))
	if err != nil {
		return nil, err
	}
	if subtle.ConstantTimeCompare(signature, expected) != 1 {
		return nil, errors.New("node request signature is invalid")
	}
	if !a.replay.use(sharedSecretKeyID+":"+metadata.nonce, a.now()) {
		return nil, errors.New("node request nonce was already used")
	}
	if err := verifyBodyDigest(r, body); err != nil {
		return nil, err
	}
	return &principal{CredentialID: "legacy", ControllerInstanceID: "legacy", AuthMethod: authMethodLegacy}, nil
}

// readBody buffers the request body so the handler can read it after the
// signature check consumed the stream.
func readBody(r *http.Request) ([]byte, error) {
	if r.Body == nil || r.Body == http.NoBody {
		return nil, nil
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxRequestBodySize+1))
	_ = r.Body.Close()
	if err != nil {
		return nil, fmt.Errorf("read signed request body: %w", err)
	}
	if int64(len(body)) > maxRequestBodySize {
		return nil, fmt.Errorf("node request body is too large: limit is %d bytes", maxRequestBodySize)
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	r.ContentLength = int64(len(body))
	return body, nil
}

func verifyBodyDigest(r *http.Request, body []byte) error {
	received := singleHeaderValue(r.Header, contentDigestHeader)
	if received == "" {
		return errors.New("node request content digest is missing or invalid")
	}
	digest := sha256.Sum256(body)
	expected := "sha-256=:" + base64.StdEncoding.EncodeToString(digest[:]) + ":"
	if subtle.ConstantTimeCompare([]byte(received), []byte(expected)) != 1 {
		return errors.New("node request content digest mismatch")
	}
	return nil
}

func sharedSecretSignature(secret, base []byte) ([]byte, error) {
	key, err := hkdf.Key(sha256.New, secret, []byte(signatureTag), sharedSecretKeyInfo, 32)
	if err != nil {
		return nil, fmt.Errorf("derive node secret signing key: %w", err)
	}
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write(base)
	return mac.Sum(nil), nil
}

func verifyCredentialSignature(credential *controllerCredential, base, signature []byte, now time.Time) bool {
	if len(credential.PublicKey) == ed25519.PublicKeySize &&
		ed25519.Verify(ed25519.PublicKey(credential.PublicKey), base, signature) {
		return true
	}
	return credential.PreviousValidUntil != nil &&
		now.Before(*credential.PreviousValidUntil) &&
		len(credential.PreviousPublicKey) == ed25519.PublicKeySize &&
		ed25519.Verify(ed25519.PublicKey(credential.PreviousPublicKey), base, signature)
}

func parseSignatureInput(header http.Header) (signatureMetadata, error) {
	value := singleHeaderValue(header, signatureInputHeader)
	prefix := signatureLabel + "=" + coveredComponentParameters + ";created="
	if value == "" || !strings.HasPrefix(value, prefix) {
		return signatureMetadata{}, errors.New("node signature input is missing or unsupported")
	}

	remaining := strings.TrimPrefix(value, signatureLabel+"="+coveredComponentParameters)
	created, remaining, err := consumeIntegerParameter(remaining, "created")
	if err != nil {
		return signatureMetadata{}, err
	}
	expires, remaining, err := consumeIntegerParameter(remaining, "expires")
	if err != nil {
		return signatureMetadata{}, err
	}
	nonce, remaining, err := consumeQuotedParameter(remaining, "nonce")
	if err != nil || len(nonce) != 22 || !validIdentifier(nonce) {
		return signatureMetadata{}, errors.New("invalid node signature nonce")
	}
	credentialID, remaining, err := consumeQuotedParameter(remaining, "keyid")
	if err != nil || !validIdentifier(credentialID) {
		return signatureMetadata{}, errors.New("invalid node signature key identifier")
	}
	algorithm, remaining, err := consumeQuotedParameter(remaining, "alg")
	if err != nil || (algorithm != algorithmEd25519 && algorithm != algorithmHMAC) {
		return signatureMetadata{}, errors.New("unsupported node signature algorithm")
	}
	tag, remaining, err := consumeQuotedParameter(remaining, "tag")
	if err != nil || tag != signatureTag || remaining != "" {
		return signatureMetadata{}, errors.New("invalid node signature tag")
	}

	return signatureMetadata{
		created:      created,
		expires:      expires,
		nonce:        nonce,
		credentialID: credentialID,
		algorithm:    algorithm,
		parameters:   strings.TrimPrefix(value, signatureLabel+"="),
	}, nil
}

func consumeIntegerParameter(input, name string) (int64, string, error) {
	prefix := ";" + name + "="
	if !strings.HasPrefix(input, prefix) {
		return 0, input, fmt.Errorf("missing node signature parameter %s", name)
	}
	input = strings.TrimPrefix(input, prefix)
	end := strings.IndexByte(input, ';')
	if end < 1 {
		return 0, input, fmt.Errorf("invalid node signature parameter %s", name)
	}
	value, err := strconv.ParseInt(input[:end], 10, 64)
	if err != nil || value < 0 {
		return 0, input, fmt.Errorf("invalid node signature parameter %s", name)
	}
	return value, input[end:], nil
}

func consumeQuotedParameter(input, name string) (string, string, error) {
	prefix := ";" + name + "=\""
	if !strings.HasPrefix(input, prefix) {
		return "", input, fmt.Errorf("missing node signature parameter %s", name)
	}
	input = strings.TrimPrefix(input, prefix)
	end := strings.IndexByte(input, '"')
	if end < 0 {
		return "", input, fmt.Errorf("invalid node signature parameter %s", name)
	}
	value := input[:end]
	if strings.ContainsAny(value, "\\\r\n") {
		return "", input, fmt.Errorf("invalid node signature parameter %s", name)
	}
	return value, input[end+1:], nil
}

func parseSignature(header http.Header, expectedSize int) ([]byte, error) {
	value := singleHeaderValue(header, signatureHeader)
	prefix := signatureLabel + "=:"
	if !strings.HasPrefix(value, prefix) || !strings.HasSuffix(value, ":") {
		return nil, errors.New("node signature is missing or invalid")
	}
	encoded := strings.TrimSuffix(strings.TrimPrefix(value, prefix), ":")
	signature, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || len(signature) != expectedSize {
		return nil, errors.New("node signature is missing or invalid")
	}
	return signature, nil
}

func validateSignatureTime(metadata signatureMetadata, now time.Time) error {
	created := time.Unix(metadata.created, 0)
	expires := time.Unix(metadata.expires, 0)
	if !expires.After(created) || expires.Sub(created) > signatureLifetime {
		return errors.New("node signature lifetime is invalid")
	}
	if created.After(now.Add(signatureClockSkew)) {
		return errors.New("node signature creation time is in the future")
	}
	if expires.Before(now.Add(-signatureClockSkew)) {
		return errors.New("node signature is expired")
	}
	return nil
}

func buildSignatureBase(r *http.Request, parameters string) string {
	path := r.URL.EscapedPath()
	if path == "" {
		path = "/"
	}
	query := "?" + r.URL.RawQuery
	return fmt.Sprintf(
		"\"@method\": %s\n\"@path\": %s\n\"@query\": %s\n\"content-digest\": %s\n\"x-nginx-ui-credential-id\": %s\n\"x-nginx-ui-target-instance\": %s\n\"@signature-params\": %s",
		strings.ToUpper(r.Method),
		path,
		query,
		r.Header.Get(contentDigestHeader),
		r.Header.Get(credentialIDHeader),
		r.Header.Get(targetInstanceHeader),
		parameters,
	)
}

func singleHeaderValue(header http.Header, name string) string {
	values := header.Values(name)
	if len(values) != 1 {
		return ""
	}
	return strings.TrimSpace(values[0])
}

func validIdentifier(value string) bool {
	if value == "" || len(value) > 128 {
		return false
	}
	for _, char := range value {
		if (char >= 'a' && char <= 'z') ||
			(char >= 'A' && char <= 'Z') ||
			(char >= '0' && char <= '9') ||
			char == '-' || char == '_' {
			continue
		}
		return false
	}
	return true
}

// requireNode wraps a handler with node authentication.
func (a *authenticator) requireNode(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		verified, err := a.verify(r)
		if err != nil {
			writeJSON(w, http.StatusForbidden, map[string]any{"message": "Authorization failed"})
			return
		}
		ctx := context.WithValue(r.Context(), principalKey{}, verified)
		next(w, r.WithContext(ctx))
	}
}
