package main

import (
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type certRecord struct {
	ID       uint64 `json:"id"`
	Name     string `json:"name"`
	KeyType  string `json:"key_type"`
	CertPath string `json:"ssl_certificate_path"`
	KeyPath  string `json:"ssl_certificate_key_path"`
}

type certStore struct {
	mu      sync.Mutex
	path    string
	nextID  uint64
	records []certRecord
}

func openCertStore(path string) (*certStore, error) {
	store := &certStore{path: path, nextID: 1}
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
	var payload struct {
		NextID  uint64       `json:"next_id"`
		Records []certRecord `json:"records"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, err
	}
	store.nextID = payload.NextID
	if store.nextID == 0 {
		store.nextID = 1
	}
	store.records = payload.Records
	return store, nil
}

func (c *certStore) saveLocked() error {
	payload := struct {
		NextID  uint64       `json:"next_id"`
		Records []certRecord `json:"records"`
	}{NextID: c.nextID, Records: c.records}
	raw, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return err
	}
	tmp := c.path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	if err := fsRenameWithRetry(tmp, c.path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func (c *certStore) find(name, keyType string) *certRecord {
	c.mu.Lock()
	defer c.mu.Unlock()
	for index := range c.records {
		if c.records[index].Name == name && c.records[index].KeyType == keyType {
			record := c.records[index]
			return &record
		}
	}
	return nil
}

func (c *certStore) upsert(record certRecord) (uint64, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for index := range c.records {
		if c.records[index].Name == record.Name && c.records[index].KeyType == record.KeyType {
			c.records[index].CertPath = record.CertPath
			c.records[index].KeyPath = record.KeyPath
			id := c.records[index].ID
			return id, c.saveLocked()
		}
	}
	record.ID = c.nextID
	c.nextID++
	c.records = append(c.records, record)
	return record.ID, c.saveLocked()
}

func (c *certStore) remove(certPath, keyPath string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	kept := make([]certRecord, 0, len(c.records))
	for _, record := range c.records {
		if fsHostSamePath(record.CertPath, certPath) && fsHostSamePath(record.KeyPath, keyPath) {
			continue
		}
		kept = append(kept, record)
	}
	c.records = kept
	return c.saveLocked()
}

func normalizeKeyType(value string) string {
	switch strings.ToUpper(strings.TrimSpace(value)) {
	case "RSA3072", "3072":
		return "RSA3072"
	case "RSA4096", "4096":
		return "RSA4096"
	case "RSA8192", "8192":
		return "RSA8192"
	case "EC256", "P256":
		return "EC256"
	case "EC384", "P384":
		return "EC384"
	default:
		return "RSA2048"
	}
}

func keyTypeAliases(keyType string) []string {
	switch keyType {
	case "EC256":
		return []string{"EC256", "P256"}
	case "EC384":
		return []string{"EC384", "P384"}
	case "RSA3072":
		return []string{"RSA3072", "3072"}
	case "RSA4096":
		return []string{"RSA4096", "4096"}
	case "RSA8192":
		return []string{"RSA8192", "8192"}
	default:
		return []string{"RSA2048", "2048"}
	}
}

// certificateDirName mirrors internal/cert.certificateDirName.
func certificateDirName(identifiers []string, keyType string) string {
	suffix := "_" + keyType
	joined := strings.Join(identifiers, "_")
	if len(joined)+len(suffix) <= 255 {
		return joined + suffix
	}
	sum := sha256.Sum256([]byte(joined))
	digest := "_" + hex.EncodeToString(sum[:8])
	prefix := ""
	if len(identifiers) > 0 {
		prefix = identifiers[0]
	}
	if limit := 255 - len(digest) - len(suffix); len(prefix) > limit {
		prefix = strings.ToValidUTF8(prefix[:limit], "")
	}
	return prefix + digest + suffix
}

func (s *server) defaultCertPaths(serverName []string, keyType string) (string, string) {
	dir := filepath.Join(s.nginx.confDir(), "ssl",
		fsHostTargetCertificateDirName(certificateDirName(serverName, keyType)))
	return filepath.Join(dir, "fullchain.cer"), filepath.Join(dir, "private.key")
}

var reservedCertDirs = map[string]bool{
	"sites-available":   true,
	"sites-enabled":     true,
	"streams-available": true,
	"streams-enabled":   true,
	"modules-enabled":   true,
}

var reservedCertNames = map[string]bool{
	"nginx.conf": true, "mime.types": true, "fastcgi_params": true, "fastcgi.conf": true,
	"scgi_params": true, "uwsgi_params": true, "proxy_params": true,
	"koi-utf": true, "koi-win": true, "win-utf": true,
}

func certError(code int32, message string, params ...string) *cosyError {
	return &cosyError{Scope: "cert", Code: code, Message: message, Params: params}
}

func (s *server) validateCertWritePath(path string) (string, error) {
	// The controller derives wildcard certificate directories with "#" on
	// Windows, but a controller writing for a non-Windows target still sends
	// "*"; map the directory component before validating and writing.
	path = fsHostMapCertificatePath(path)
	if path == "" || !filepath.IsAbs(path) {
		return "", certError(50007, "certificate path must be absolute")
	}
	resolved, err := resolveExistingSymlinks(path)
	if err != nil {
		return "", certError(50007, "certificate path must be absolute")
	}
	root, err := resolveExistingSymlinks(s.nginx.confDir())
	if err != nil {
		return "", certError(50002, "cert path is not under the nginx conf dir")
	}
	relative, err := filepath.Rel(root, resolved)
	if err != nil || relative == "." || relative == ".." ||
		strings.HasPrefix(relative, ".."+string(filepath.Separator)) || filepath.IsAbs(relative) {
		return "", certError(50002, "cert path is not under the nginx conf dir")
	}
	first := strings.ToLower(strings.SplitN(filepath.ToSlash(relative), "/", 2)[0])
	if reservedCertDirs[first] {
		return "", certError(50046, "invalid certificate {0}: {1}", path, "path is reserved for nginx configuration")
	}
	if strings.EqualFold(filepath.Ext(resolved), ".conf") {
		return "", certError(50046, "invalid certificate {0}: {1}", path, "path is reserved for nginx configuration")
	}
	if reservedCertNames[strings.ToLower(filepath.Base(resolved))] {
		return "", certError(50046, "invalid certificate {0}: {1}", path, "path is reserved for nginx configuration")
	}
	if existing, readErr := os.ReadFile(path); readErr == nil {
		switch strings.ToLower(filepath.Ext(resolved)) {
		case ".pem", ".crt", ".cer", ".key":
		default:
			if !containsCertificateMaterial(existing) {
				return "", certError(50046, "invalid certificate {0}: {1}", path,
					"existing file is not a certificate or private key")
			}
		}
	}
	return resolved, nil
}

func containsCertificateMaterial(content []byte) bool {
	for len(content) > 0 {
		block, rest := pem.Decode(content)
		if block == nil {
			return false
		}
		if strings.Contains(block.Type, "PRIVATE KEY") || block.Type == "CERTIFICATE" {
			return true
		}
		content = rest
	}
	return false
}

func validateCertificatePEM(content string) error {
	if strings.TrimSpace(content) == "" {
		return certError(50051, "certificate and private key are required")
	}
	rest := []byte(content)
	blocks := 0
	for len(rest) > 0 {
		block, remainder := pem.Decode(rest)
		if block == nil {
			break
		}
		if block.Type != "CERTIFICATE" {
			return certError(50003, "failed to decode certificate")
		}
		if _, err := x509.ParseCertificate(block.Bytes); err != nil {
			return certError(50004, "failed to parse certificate")
		}
		blocks++
		rest = remainder
	}
	if blocks == 0 {
		return certError(50003, "failed to decode certificate")
	}
	return nil
}

func validatePrivateKeyPEM(content string) error {
	if strings.TrimSpace(content) == "" {
		return certError(50051, "certificate and private key are required")
	}
	rest := []byte(content)
	keys := 0
	for len(rest) > 0 {
		block, remainder := pem.Decode(rest)
		if block == nil {
			break
		}
		switch block.Type {
		case "PRIVATE KEY", "RSA PRIVATE KEY", "EC PRIVATE KEY":
			keys++
		case "EC PARAMETERS":
		default:
			return certError(50048, "invalid private key")
		}
		rest = remainder
	}
	if keys != 1 {
		return certError(50048, "invalid private key")
	}
	return nil
}

type certSyncRequest struct {
	Name                  string `json:"name"`
	SSLCertificatePath    string `json:"ssl_certificate_path"`
	SSLCertificateKeyPath string `json:"ssl_certificate_key_path"`
	SSLCertificate        string `json:"ssl_certificate"`
	SSLCertificateKey     string `json:"ssl_certificate_key"`
	KeyType               string `json:"key_type"`
	Delegated             bool   `json:"delegated"`
}

func (s *server) handleCertSync(w http.ResponseWriter, r *http.Request) {
	var request certSyncRequest
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		writeJSON(w, http.StatusNotAcceptable, map[string]any{
			"scope": "validate", "code": 406, "message": "Requested with wrong parameters",
		})
		return
	}

	certPath, err := s.validateCertWritePath(request.SSLCertificatePath)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, err)
		return
	}
	keyPath, err := s.validateCertWritePath(request.SSLCertificateKeyPath)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, err)
		return
	}
	if fsHostSamePath(certPath, keyPath) {
		writeJSON(w, http.StatusInternalServerError,
			certError(50051, "certificate and private key are required"))
		return
	}
	if err := validateCertificatePEM(request.SSLCertificate); err != nil {
		writeJSON(w, http.StatusInternalServerError, err)
		return
	}
	if err := validatePrivateKeyPEM(request.SSLCertificateKey); err != nil {
		writeJSON(w, http.StatusInternalServerError, err)
		return
	}
	if _, err := tls.X509KeyPair([]byte(request.SSLCertificate), []byte(request.SSLCertificateKey)); err != nil {
		writeJSON(w, http.StatusInternalServerError,
			certError(50049, "certificate and private key do not match"))
		return
	}

	keyType := normalizeKeyType(request.KeyType)
	id, err := s.certs.upsert(certRecord{
		Name:     request.Name,
		KeyType:  keyType,
		CertPath: certPath,
		KeyPath:  keyPath,
	})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, certError(50000, err.Error()))
		return
	}

	// Nothing to do when both files already hold this exact content.
	if filesMatch(certPath, request.SSLCertificate) && filesMatch(keyPath, request.SSLCertificateKey) {
		writeJSON(w, http.StatusOK, map[string]any{"message": "ok", "id": id})
		return
	}

	s.applyMu.Lock()
	defer s.applyMu.Unlock()

	certSnapshot := snapshotFile(certPath)
	keySnapshot := snapshotFile(keyPath)

	healthyOutput, healthyErr := s.nginx.test()
	wasHealthy := !controlFailed(healthyOutput, healthyErr)

	if err := os.MkdirAll(filepath.Dir(certPath), 0o755); err != nil {
		writeJSON(w, http.StatusInternalServerError, certError(50000, err.Error()))
		return
	}
	if err := os.MkdirAll(filepath.Dir(keyPath), 0o755); err != nil {
		writeJSON(w, http.StatusInternalServerError, certError(50000, err.Error()))
		return
	}
	if err := writeFileAtomic(certPath, []byte(request.SSLCertificate), 0o644); err != nil {
		writeJSON(w, http.StatusInternalServerError, certError(50000, err.Error()))
		return
	}
	if err := writeFileAtomic(keyPath, []byte(request.SSLCertificateKey), 0o600); err != nil {
		writeJSON(w, http.StatusInternalServerError, certError(50000, err.Error()))
		return
	}

	restore := func() {
		restoreSnapshot(certSnapshot)
		restoreSnapshot(keySnapshot)
	}

	testOutput, testErr := s.nginx.test()
	if controlFailed(testOutput, testErr) {
		if wasHealthy {
			restore()
			writeJSON(w, http.StatusInternalServerError,
				certError(50000, "nginx error: {0}", controlMessage(testOutput, testErr)))
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"message": "ok", "id": id, "reload_pending": true})
		return
	}

	reloadOutput, reloadErr := s.nginx.reload()
	if controlFailed(reloadOutput, reloadErr) {
		if wasHealthy {
			restore()
			_, _ = s.nginx.test()
			_, _ = s.nginx.reload()
			writeJSON(w, http.StatusInternalServerError,
				certError(50000, "nginx error: {0}", controlMessage(reloadOutput, reloadErr)))
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"message": "ok", "id": id, "reload_pending": true})
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{"message": "ok", "id": id})
}

func filesMatch(path, content string) bool {
	if content == "" {
		return false
	}
	existing, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	return string(existing) == content
}

func snapshotFile(path string) fileSnapshot {
	snapshot := fileSnapshot{path: path, mode: 0o644}
	if info, err := os.Stat(path); err == nil && !info.IsDir() {
		if content, readErr := os.ReadFile(path); readErr == nil {
			snapshot.content = content
			snapshot.mode = info.Mode().Perm()
			snapshot.existed = true
		}
	}
	return snapshot
}

func restoreSnapshot(snapshot fileSnapshot) {
	if snapshot.existed {
		_ = writeFileAtomic(snapshot.path, snapshot.content, snapshot.mode)
		return
	}
	_ = os.Remove(snapshot.path)
}

func (s *server) handleCertSyncPaths(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Name       string   `json:"name"`
		ServerName []string `json:"server_name"`
		KeyType    string   `json:"key_type"`
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		writeJSON(w, http.StatusNotAcceptable, map[string]any{
			"scope": "validate", "code": 406, "message": "Requested with wrong parameters",
		})
		return
	}
	keyType := normalizeKeyType(request.KeyType)
	confDir := s.nginx.confDir()

	for _, alias := range keyTypeAliases(keyType) {
		record := s.certs.find(request.Name, alias)
		if record == nil {
			continue
		}
		if record.CertPath != "" && record.KeyPath != "" &&
			isUnderDirectory(record.CertPath, confDir) && isUnderDirectory(record.KeyPath, confDir) {
			writeJSON(w, http.StatusOK, map[string]any{
				"ssl_certificate_path":     record.CertPath,
				"ssl_certificate_key_path": record.KeyPath,
			})
			return
		}
	}

	certPath, keyPath := s.defaultCertPaths(request.ServerName, keyType)
	writeJSON(w, http.StatusOK, map[string]any{
		"ssl_certificate_path":     certPath,
		"ssl_certificate_key_path": keyPath,
	})
}

func (s *server) handleCertSyncRemove(w http.ResponseWriter, r *http.Request) {
	var request struct {
		SSLCertificatePath    string `json:"ssl_certificate_path"`
		SSLCertificateKeyPath string `json:"ssl_certificate_key_path"`
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		writeJSON(w, http.StatusNotAcceptable, map[string]any{
			"scope": "validate", "code": 406, "message": "Requested with wrong parameters",
		})
		return
	}

	confDir := s.nginx.confDir()
	certPath := fsHostMapCertificatePath(request.SSLCertificatePath)
	keyPath := fsHostMapCertificatePath(request.SSLCertificateKeyPath)
	paths := []string{certPath, keyPath}
	for _, path := range paths {
		if path == "" || !isUnderDirectory(path, confDir) {
			writeJSON(w, http.StatusInternalServerError,
				&cosyError{Scope: "cert", Code: 50006,
					Message: "path: {0} is not under the nginx conf dir: {1}",
					Params:  []string{path, confDir}})
			return
		}
	}

	removed := make([]fileSnapshot, 0, 2)
	for _, path := range paths {
		snapshot := snapshotFile(path)
		if !snapshot.existed {
			continue
		}
		if err := os.Remove(path); err != nil {
			for _, restore := range removed {
				restoreSnapshot(restore)
			}
			writeJSON(w, http.StatusInternalServerError, certError(50000, err.Error()))
			return
		}
		removed = append(removed, snapshot)
	}

	if len(removed) > 0 {
		if output, err := s.nginx.test(); err != nil {
			for _, snapshot := range removed {
				restoreSnapshot(snapshot)
			}
			message := strings.TrimSpace(output)
			if message == "" {
				message = err.Error()
			}
			writeJSON(w, http.StatusInternalServerError,
				certError(50071, "the Nginx configuration still loads the certificate: {0}", message))
			return
		}
	}

	_ = s.certs.remove(certPath, keyPath)
	writeJSON(w, http.StatusOK, map[string]any{"message": "ok"})
}

var _ = fmt.Sprintf
var _ = time.Now

// certSyncMaxRecords bounds one GET /api/cert_sync response; the remaining
// records are dropped and the response carries truncated:true.
const certSyncMaxRecords = 512

// certSyncHashLimit caps how much of one certificate or key file is hashed.
// Larger files are reported with exists:false and no digest instead of making
// the agent read them.
const certSyncHashLimit = 4 << 20

// certSyncReadBuffer is the streaming hash chunk, so hashing never loads a
// whole certificate into memory.
const certSyncReadBuffer = 64 * 1024

// certSyncRecord is the read-only view of one certStore record. It never
// carries certificate or key content, only paths, metadata and digests.
type certSyncRecord struct {
	ID                    uint64 `json:"id"`
	Name                  string `json:"name"`
	KeyType               string `json:"key_type"`
	SSLCertificatePath    string `json:"ssl_certificate_path"`
	SSLCertificateKeyPath string `json:"ssl_certificate_key_path"`
	CertSHA256            string `json:"cert_sha256"`
	KeySHA256             string `json:"key_sha256"`
	CertSize              int64  `json:"cert_size"`
	KeySize               int64  `json:"key_size"`
	CertMTime             int64  `json:"cert_mtime"`
	KeyMTime              int64  `json:"key_mtime"`
	CertExists            bool   `json:"cert_exists"`
	KeyExists             bool   `json:"key_exists"`
}

type certSyncListResponse struct {
	Records   []certSyncRecord `json:"records"`
	Truncated bool             `json:"truncated,omitempty"`
}

// snapshot copies the stored records under the lock so hashing can run without
// blocking certificate sync writes.
func (c *certStore) snapshot() []certRecord {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]certRecord(nil), c.records...)
}

// handleCertSyncList answers GET /api/cert_sync with the records the agent knows
// about plus streaming sha256 digests and existence flags
// (design/certs-logs-upgrade.md §2.9). It is read-only and never returns key
// material.
func (s *server) handleCertSyncList(w http.ResponseWriter, r *http.Request) {
	var records []certRecord
	if s.certs != nil {
		records = s.certs.snapshot()
	}
	truncated := false
	if len(records) > certSyncMaxRecords {
		records = records[:certSyncMaxRecords]
		truncated = true
	}

	confDir := s.nginx.confDir()
	result := make([]certSyncRecord, 0, len(records))
	for _, record := range records {
		item := certSyncRecord{
			ID:                    record.ID,
			Name:                  record.Name,
			KeyType:               record.KeyType,
			SSLCertificatePath:    record.CertPath,
			SSLCertificateKeyPath: record.KeyPath,
		}
		item.CertSHA256, item.CertSize, item.CertMTime, item.CertExists =
			hashCertSyncFile(record.CertPath, confDir)
		item.KeySHA256, item.KeySize, item.KeyMTime, item.KeyExists =
			hashCertSyncFile(record.KeyPath, confDir)
		result = append(result, item)
	}

	writeJSON(w, http.StatusOK, certSyncListResponse{Records: result, Truncated: truncated})
}

// hashCertSyncFile streams a file below confDir through sha256. Paths outside
// confDir, missing files, non-regular files and files over the size cap return
// an empty digest and exists:false: the caller must not read them.
func hashCertSyncFile(path, confDir string) (digest string, size, mtime int64, exists bool) {
	if path == "" || !filepath.IsAbs(path) {
		return "", 0, 0, false
	}
	root, err := resolveExistingSymlinks(confDir)
	if err != nil {
		return "", 0, 0, false
	}
	resolved, err := resolveExistingSymlinks(path)
	if err != nil {
		return "", 0, 0, false
	}
	relative, err := filepath.Rel(root, resolved)
	if err != nil || relative == "." || filepath.IsAbs(relative) ||
		relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return "", 0, 0, false
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.Mode().IsRegular() {
		return "", 0, 0, false
	}
	size = info.Size()
	mtime = info.ModTime().Unix()
	if size > certSyncHashLimit {
		return "", size, mtime, false
	}
	file, err := os.Open(resolved)
	if err != nil {
		return "", size, mtime, false
	}
	defer file.Close()

	hasher := sha256.New()
	written, err := io.CopyBuffer(hasher, io.LimitReader(file, certSyncHashLimit+1), make([]byte, certSyncReadBuffer))
	if err != nil || written > certSyncHashLimit {
		return "", size, mtime, false
	}
	return hex.EncodeToString(hasher.Sum(nil)), size, mtime, true
}
