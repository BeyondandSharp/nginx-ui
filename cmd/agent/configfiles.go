package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const encodedPathPrefix = "b64_"

func unescapeURL(path string) string {
	decoded := path
	for {
		next, err := url.PathUnescape(decoded)
		if err != nil || next == decoded {
			break
		}
		decoded = next
	}
	return decoded
}

func decodePathParam(value string) (string, bool) {
	remainder, ok := strings.CutPrefix(value, encodedPathPrefix)
	if !ok || remainder == "" {
		return value, false
	}
	decoded, err := base64.RawURLEncoding.DecodeString(remainder)
	if err != nil {
		decoded, err = base64.URLEncoding.DecodeString(remainder)
		if err != nil {
			return value, false
		}
	}
	if !utf8.Valid(decoded) || strings.ContainsRune(string(decoded), 0) {
		return value, false
	}
	return string(decoded), true
}

func normalizeConfRelativePath(path string) string {
	path = strings.TrimSpace(path)
	path = strings.TrimLeft(path, "/\\")
	if path == "" || path == "." {
		return ""
	}
	return path
}

// resolveExistingSymlinks resolves the longest existing prefix of path so a
// target that does not exist yet is still compared against real directories.
func resolveExistingSymlinks(path string) (string, error) {
	clean := filepath.Clean(path)
	current := clean
	var tail []string
	for {
		resolved, err := filepath.EvalSymlinks(current)
		if err == nil {
			for i := len(tail) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, tail[i])
			}
			return resolved, nil
		}
		if !fsIsNotExist(err) {
			return "", err
		}
		parent := filepath.Dir(current)
		if parent == current {
			return clean, nil
		}
		tail = append(tail, filepath.Base(current))
		current = parent
	}
}

func isUnderDirectory(path, directory string) bool {
	resolvedPath, err := resolveExistingSymlinks(path)
	if err != nil {
		return false
	}
	resolvedDirectory, err := resolveExistingSymlinks(directory)
	if err != nil {
		return false
	}
	resolvedPath = filepath.Clean(resolvedPath)
	resolvedDirectory = filepath.Clean(resolvedDirectory)
	return fsHostPathWithin(resolvedPath, resolvedDirectory)
}

func configPathError(path, confDir string) *cosyError {
	return &cosyError{
		Scope:   "config",
		Code:    50006,
		Message: "path: {0} is not under the nginx conf dir: {1}",
		Params:  []string{path, confDir},
	}
}

func (s *server) resolveConfPath(parts ...string) (string, error) {
	confPath := filepath.Clean(s.nginx.confDir())
	resolved := []string{confPath}
	for _, part := range parts {
		normalized := normalizeConfRelativePath(part)
		if normalized == "" {
			continue
		}
		resolved = append(resolved, normalized)
	}
	resolvedPath := filepath.Clean(filepath.Join(resolved...))
	if !isUnderDirectory(resolvedPath, confPath) {
		return "", configPathError(resolvedPath, confPath)
	}
	return resolvedPath, nil
}

func (s *server) resolveAbsOrRel(path string) (string, error) {
	confPath := filepath.Clean(s.nginx.confDir())
	if filepath.IsAbs(path) {
		resolved := filepath.Clean(path)
		if !isUnderDirectory(resolved, confPath) {
			return "", configPathError(resolved, confPath)
		}
		return resolved, nil
	}
	return s.resolveConfPath(path)
}

// validateConfigContent keeps the denylist the full binary enforces. It is
// always applied to content written by a node principal: the standalone agent
// never grants the restricted-directive allowance, and POST
// /api/agent/files/apply enforces the same denylist even when its request body
// carries allow_restricted_directives=true. The controller's 2FA gate is not a
// substitute for this check; the node is the last line of defense.
func validateConfigContent(content string) error {
	if !utf8.ValidString(content) {
		return &cosyError{Scope: "config", Code: 40014, Message: "Config content is not valid UTF-8"}
	}
	for _, char := range content {
		if char < 0x20 && char != '\n' && char != '\r' && char != '\t' {
			return &cosyError{Scope: "config", Code: 40015, Message: "Config content contains control characters"}
		}
	}
	lower := strings.ToLower(content)
	for _, line := range strings.Split(lower, "\n") {
		trimmed := strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(trimmed, "js_"), strings.HasPrefix(trimmed, "perl"):
			return &cosyError{Scope: "config", Code: 40016, Message: "Restricted directive is not allowed"}
		case strings.HasPrefix(trimmed, "load_module") &&
			(strings.Contains(trimmed, "ngx_http_js_module.so") ||
				strings.Contains(trimmed, "ngx_stream_js_module.so") ||
				strings.Contains(trimmed, "ngx_http_perl_module.so")):
			return &cosyError{Scope: "config", Code: 40017, Message: "Restricted module is not allowed"}
		case trimmed == "user root":
			return &cosyError{Scope: "config", Code: 40018, Message: "Restricted directive is not allowed"}
		case strings.HasPrefix(trimmed, "env perl"):
			return &cosyError{Scope: "config", Code: 40019, Message: "Restricted directive is not allowed"}
		}
	}
	return nil
}

type fileSnapshot struct {
	path    string
	content []byte
	mode    os.FileMode
	existed bool
}

type writeRequest struct {
	path    string
	content []byte
	mode    os.FileMode
}

// applyWrites writes every file, tests the configuration and reloads nginx.
// A configuration nginx rejects is rolled back completely.
func (s *server) applyWrites(files []writeRequest) error {
	s.applyMu.Lock()
	defer s.applyMu.Unlock()

	snapshots := make([]fileSnapshot, 0, len(files))
	for _, file := range files {
		snapshot := fileSnapshot{path: file.path, mode: file.mode}
		if info, err := os.Stat(file.path); err == nil && !info.IsDir() {
			if content, readErr := os.ReadFile(file.path); readErr == nil {
				snapshot.content = content
				snapshot.mode = info.Mode().Perm()
				snapshot.existed = true
			}
		}
		snapshots = append(snapshots, snapshot)
	}

	restore := func() {
		for _, snapshot := range snapshots {
			if snapshot.existed {
				_ = writeFileAtomic(snapshot.path, snapshot.content, snapshot.mode)
				continue
			}
			_ = os.Remove(snapshot.path)
		}
	}

	for _, file := range files {
		if err := os.MkdirAll(filepath.Dir(file.path), 0o755); err != nil {
			restore()
			return err
		}
		if err := writeFileAtomic(file.path, file.content, file.mode); err != nil {
			restore()
			return err
		}
	}

	testOutput, testErr := s.nginx.test()
	if controlFailed(testOutput, testErr) {
		restore()
		return &cosyError{Scope: "nginx", Code: 50000,
			Message: "nginx error: {0}", Params: []string{controlMessage(testOutput, testErr)}}
	}
	reloadOutput, reloadErr := s.nginx.reload()
	if controlFailed(reloadOutput, reloadErr) {
		restore()
		return &cosyError{Scope: "nginx", Code: 50000,
			Message: "nginx error: {0}", Params: []string{controlMessage(reloadOutput, reloadErr)}}
	}
	return nil
}

func writeFileAtomic(path string, content []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	temp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	tempPath := temp.Name()
	defer func() { _ = os.Remove(tempPath) }()

	if err := temp.Chmod(0o600); err != nil {
		_ = temp.Close()
		return err
	}
	if _, err := temp.Write(content); err != nil {
		_ = temp.Close()
		return err
	}
	if err := temp.Sync(); err != nil {
		_ = temp.Close()
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tempPath, mode); err != nil {
		return err
	}
	return fsRenameWithRetry(tempPath, path)
}

func configResponse(values map[string]any) map[string]any {
	response := map[string]any{
		"index":          uint64(0),
		"name":           "",
		"content":        "",
		"modified_at":    time.Now(),
		"is_dir":         false,
		"namespace_id":   uint64(0),
		"status":         "",
		"dir":            "",
		"sync_overwrite": false,
	}
	for key, value := range values {
		response[key] = value
	}
	return response
}

func (s *server) handleConfigBasePath(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"base_path": s.nginx.confDir()})
}

func (s *server) handleConfigList(w http.ResponseWriter, r *http.Request) {
	dir, encoded := decodePathParam(queryDefault(r, "dir", "/"))
	if !encoded {
		dir = unescapeURL(dir)
	}
	dir = strings.TrimSpace(dir)
	if dir != "/" && strings.HasSuffix(dir, "/") {
		dir = strings.TrimSuffix(dir, "/")
	}

	fullDir, err := s.resolveConfPath(dir)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, err)
		return
	}
	entries, err := os.ReadDir(fullDir)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError,
			&cosyError{Scope: "config", Code: 50000, Message: err.Error()})
		return
	}

	search := strings.ToLower(strings.TrimSpace(queryValue(r, "search")))
	sortBy := queryDefault(r, "sort_by", "name")
	order := queryDefault(r, "order", "asc")

	type item struct {
		name     string
		modified time.Time
		size     int64
		isDir    bool
	}
	items := make([]item, 0, len(entries))
	for _, entry := range entries {
		if search != "" && !strings.Contains(strings.ToLower(entry.Name()), search) {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		items = append(items, item{
			name:     entry.Name(),
			modified: info.ModTime(),
			size:     info.Size(),
			isDir:    entry.IsDir(),
		})
	}

	ascending := order != "desc"
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].isDir != items[j].isDir {
			if ascending {
				return items[i].isDir
			}
			return !items[i].isDir
		}
		switch sortBy {
		case "modified_at":
			if ascending {
				return items[i].modified.Before(items[j].modified)
			}
			return items[i].modified.After(items[j].modified)
		default:
			if ascending {
				return items[i].name < items[j].name
			}
			return items[i].name > items[j].name
		}
	})

	if len(items) == 0 {
		writeJSON(w, http.StatusOK, map[string]any{"data": nil})
		return
	}

	data := make([]map[string]any, 0, len(items))
	for _, entry := range items {
		values := map[string]any{
			"name":        entry.name,
			"modified_at": entry.modified,
			"is_dir":      entry.isDir,
			"status":      "enabled",
			"dir":         dir,
		}
		if entry.size > 0 {
			values["size"] = entry.size
		}
		data = append(data, configResponse(values))
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": data})
}

func (s *server) handleConfigGet(w http.ResponseWriter, r *http.Request) {
	path, encoded := decodePathParam(queryValue(r, "path"))
	if !encoded {
		path = unescapeURL(path)
	}
	absPath, err := s.resolveAbsOrRel(path)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, err)
		return
	}
	info, err := os.Stat(absPath)
	if err != nil || info.IsDir() {
		writeJSON(w, http.StatusInternalServerError,
			&cosyError{Scope: "config", Code: 50000, Message: "file not found"})
		return
	}
	content, err := os.ReadFile(absPath)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError,
			&cosyError{Scope: "config", Code: 50000, Message: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, configResponse(map[string]any{
		"name":        info.Name(),
		"content":     string(content),
		"filepath":    absPath,
		"modified_at": info.ModTime(),
		"dir":         filepath.Dir(absPath),
	}))
}

type addConfigRequest struct {
	Name      string `json:"name"`
	BaseDir   string `json:"base_dir"`
	Content   string `json:"content"`
	Overwrite bool   `json:"overwrite"`
}

func (s *server) handleConfigAdd(w http.ResponseWriter, r *http.Request) {
	var request addConfigRequest
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		writeJSON(w, http.StatusNotAcceptable, map[string]any{
			"scope": "validate", "code": 406, "message": "Requested with wrong parameters",
		})
		return
	}
	if strings.TrimSpace(request.Name) == "" {
		writeJSON(w, http.StatusNotAcceptable, map[string]any{
			"scope": "validate", "code": 406, "message": "Requested with wrong parameters",
		})
		return
	}

	baseDir := unescapeURL(request.BaseDir)
	name := unescapeURL(request.Name)
	dir, err := s.resolveConfPath(baseDir)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, err)
		return
	}
	path, err := s.resolveConfPath(baseDir, name)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, err)
		return
	}
	if err := validateConfigContent(request.Content); err != nil {
		writeJSON(w, http.StatusInternalServerError, err)
		return
	}
	if !request.Overwrite {
		if _, statErr := os.Stat(path); statErr == nil {
			writeJSON(w, http.StatusNotAcceptable, map[string]any{"message": "File exists"})
			return
		}
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		writeJSON(w, http.StatusInternalServerError,
			&cosyError{Scope: "config", Code: 50000, Message: err.Error()})
		return
	}
	if err := s.applyWrites([]writeRequest{{path: path, content: []byte(request.Content), mode: 0o644}}); err != nil {
		writeJSON(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, configResponse(map[string]any{
		"name":        request.Name,
		"content":     request.Content,
		"filepath":    path,
		"modified_at": time.Now(),
	}))
}

type editConfigRequest struct {
	Content       string   `json:"content"`
	Path          string   `json:"path"`
	SyncOverwrite bool     `json:"sync_overwrite"`
	SyncNodeIds   []uint64 `json:"sync_node_ids"`
}

func (s *server) handleConfigEdit(w http.ResponseWriter, r *http.Request) {
	var request editConfigRequest
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		writeJSON(w, http.StatusNotAcceptable, map[string]any{
			"scope": "validate", "code": 406, "message": "Requested with wrong parameters",
		})
		return
	}
	absPath, err := s.resolveAbsOrRel(request.Path)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, err)
		return
	}
	if info, statErr := os.Stat(absPath); statErr != nil || info.IsDir() {
		writeJSON(w, http.StatusNotFound, map[string]any{"message": "file not found"})
		return
	}
	if err := validateConfigContent(request.Content); err != nil {
		writeJSON(w, http.StatusInternalServerError, err)
		return
	}
	if err := s.applyWrites([]writeRequest{{path: absPath, content: []byte(request.Content), mode: 0o644}}); err != nil {
		writeJSON(w, http.StatusInternalServerError, err)
		return
	}
	values := map[string]any{
		"name":           filepath.Base(absPath),
		"content":        request.Content,
		"filepath":       absPath,
		"modified_at":    time.Now(),
		"dir":            filepath.Dir(absPath),
		"sync_overwrite": request.SyncOverwrite,
	}
	if len(request.SyncNodeIds) > 0 {
		values["sync_node_ids"] = request.SyncNodeIds
	}
	writeJSON(w, http.StatusOK, configResponse(values))
}

func (s *server) handleConfigMkdir(w http.ResponseWriter, r *http.Request) {
	var request struct {
		BasePath   string `json:"base_path"`
		FolderName string `json:"folder_name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		writeJSON(w, http.StatusNotAcceptable, map[string]any{
			"scope": "validate", "code": 406, "message": "Requested with wrong parameters",
		})
		return
	}
	fullPath, err := s.resolveConfPath(unescapeURL(request.BasePath), unescapeURL(request.FolderName))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, err)
		return
	}
	if err := os.Mkdir(fullPath, 0o755); err != nil {
		writeJSON(w, http.StatusInternalServerError,
			&cosyError{Scope: "config", Code: 50000, Message: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"message": "ok"})
}

func (s *server) handleConfigRename(w http.ResponseWriter, r *http.Request) {
	var request struct {
		BasePath string `json:"base_path"`
		OrigName string `json:"orig_name"`
		NewName  string `json:"new_name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		writeJSON(w, http.StatusNotAcceptable, map[string]any{
			"scope": "validate", "code": 406, "message": "Requested with wrong parameters",
		})
		return
	}
	if request.OrigName == request.NewName {
		writeJSON(w, http.StatusOK, map[string]any{"message": "ok"})
		return
	}
	basePath := unescapeURL(request.BasePath)
	origPath, err := s.resolveConfPath(basePath, unescapeURL(request.OrigName))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, err)
		return
	}
	newPath, err := s.resolveConfPath(basePath, unescapeURL(request.NewName))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, err)
		return
	}
	if _, statErr := os.Stat(origPath); statErr != nil {
		writeJSON(w, http.StatusInternalServerError,
			&cosyError{Scope: "config", Code: 50000, Message: statErr.Error()})
		return
	}
	if _, statErr := os.Stat(newPath); statErr == nil {
		writeJSON(w, http.StatusNotAcceptable, map[string]any{"message": "target file already exists"})
		return
	}
	if err := fsRenameWithRetry(origPath, newPath); err != nil {
		writeJSON(w, http.StatusInternalServerError,
			&cosyError{Scope: "config", Code: 50000, Message: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"path": strings.TrimLeft(filepath.Join(request.BasePath, request.NewName),
			"/"+string(filepath.Separator)),
	})
}

func (s *server) handleConfigDelete(w http.ResponseWriter, r *http.Request) {
	var request struct {
		BasePath string `json:"base_path"`
		Name     string `json:"name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil || strings.TrimSpace(request.Name) == "" {
		writeJSON(w, http.StatusNotAcceptable, map[string]any{
			"scope": "validate", "code": 406, "message": "Requested with wrong parameters",
		})
		return
	}
	confDir := filepath.Clean(s.nginx.confDir())
	fullPath, err := s.resolveConfPath(unescapeURL(request.BasePath), unescapeURL(request.Name))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, err)
		return
	}
	if fsHostSamePath(filepath.Clean(fullPath), confDir) {
		writeJSON(w, http.StatusInternalServerError,
			&cosyError{Scope: "config", Code: 50013, Message: "cannot delete the nginx conf dir"})
		return
	}
	if isProtectedPath(fullPath, request.Name, s.nginx.confEntryFile()) {
		writeJSON(w, http.StatusInternalServerError,
			&cosyError{Scope: "config", Code: 50010, Message: "cannot delete protected path"})
		return
	}
	if _, statErr := os.Stat(fullPath); statErr != nil {
		writeJSON(w, http.StatusInternalServerError,
			&cosyError{Scope: "config", Code: 50011, Message: "file not found"})
		return
	}
	if err := os.RemoveAll(fullPath); err != nil {
		writeJSON(w, http.StatusInternalServerError,
			&cosyError{Scope: "config", Code: 50000, Message: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"message": "deleted successfully"})
}

func isProtectedPath(fullPath, name, entry string) bool {
	if fsHostSamePath(fullPath, entry) {
		return true
	}
	protected := []string{"sites-enabled", "sites-available", "streams-enabled", "streams-available", "conf.d"}
	for _, value := range protected {
		if fsHostSamePath(name, value) ||
			strings.HasSuffix(fsHostPathKey(fullPath), fsHostPathKey(string(filepath.Separator)+value)) {
			return true
		}
	}
	return false
}

func (s *server) handleConfigHistories(w http.ResponseWriter, r *http.Request) {
	pageSize := 10
	if raw := queryValue(r, "page_size"); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil && parsed > 0 {
			pageSize = parsed
		}
	}
	page := 1
	if raw := queryValue(r, "page"); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil && parsed > 0 {
			page = parsed
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"data": []any{},
		"pagination": map[string]any{
			"total":        int64(0),
			"per_page":     pageSize,
			"current_page": page,
			"total_pages":  int64(0),
		},
	})
}

type batchFile struct {
	BaseDir string `json:"base_dir"`
	Name    string `json:"name"`
	Content string `json:"content"`
}

type batchRequest struct {
	Async     bool        `json:"async"`
	Files     []batchFile `json:"files"`
	Overwrite bool        `json:"overwrite"`
}

type batchTask struct {
	done   chan struct{}
	status int
	body   map[string]any
	err    *cosyError
}

var (
	batchTasksMu sync.Mutex
	batchTasks   = map[string]*batchTask{}
)

func (s *server) applyBatch(batch batchRequest) (int, map[string]any, *cosyError) {
	written := 0
	skipped := 0
	skippedPaths := []string{}
	failures := []map[string]any{}
	writes := []writeRequest{}

	for _, file := range batch.Files {
		relative := filepath.ToSlash(filepath.Join(file.BaseDir, file.Name))
		path, err := s.resolveConfPath(unescapeURL(file.BaseDir), unescapeURL(file.Name))
		if err != nil {
			failures = append(failures, map[string]any{"path": relative, "error": err.Error()})
			continue
		}
		if !batch.Overwrite {
			if _, statErr := os.Stat(path); statErr == nil {
				skipped++
				skippedPaths = append(skippedPaths, relative)
				continue
			}
		}
		if err := validateConfigContent(file.Content); err != nil {
			failures = append(failures, map[string]any{"path": relative, "error": err.Error()})
			continue
		}
		writes = append(writes, writeRequest{path: path, content: []byte(file.Content), mode: 0o644})
		written++
	}

	if len(writes) > 0 {
		if err := s.applyWrites(writes); err != nil {
			if cosyErr, ok := err.(*cosyError); ok {
				return http.StatusInternalServerError, nil, cosyErr
			}
			return http.StatusInternalServerError, nil,
				&cosyError{Scope: "config", Code: 50000, Message: err.Error()}
		}
	}

	status := http.StatusOK
	if written == 0 && skipped == 0 && len(failures) > 0 {
		status = http.StatusInternalServerError
	}
	return status, map[string]any{
		"message":       "ok",
		"written":       written,
		"skipped":       skipped,
		"skipped_paths": skippedPaths,
		"failures":      failures,
	}, nil
}

func (s *server) handleConfigSyncBatch(w http.ResponseWriter, r *http.Request) {
	var batch batchRequest
	if err := json.NewDecoder(r.Body).Decode(&batch); err != nil {
		writeJSON(w, http.StatusNotAcceptable, map[string]any{
			"scope": "validate", "code": 406, "message": "Requested with wrong parameters",
		})
		return
	}

	if !batch.Async {
		status, body, cosyErr := s.applyBatch(batch)
		if cosyErr != nil {
			writeJSON(w, http.StatusInternalServerError, cosyErr)
			return
		}
		writeJSON(w, status, body)
		return
	}

	id, err := newUUID()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError,
			&cosyError{Scope: "config", Code: 50000, Message: err.Error()})
		return
	}
	task := &batchTask{done: make(chan struct{})}
	batchTasksMu.Lock()
	batchTasks[id] = task
	batchTasksMu.Unlock()

	go func() {
		defer close(task.done)
		status, body, cosyErr := s.applyBatch(batch)
		task.status = status
		task.body = body
		task.err = cosyErr
	}()

	writeJSON(w, http.StatusAccepted, map[string]any{"id": id})
}

func (s *server) handleConfigSyncBatchTask(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	batchTasksMu.Lock()
	task, ok := batchTasks[id]
	batchTasksMu.Unlock()
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]any{"message": "unknown or expired configuration batch"})
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	select {
	case <-task.done:
		if task.err != nil {
			writeJSON(w, http.StatusInternalServerError, task.err)
			return
		}
		writeJSON(w, task.status, task.body)
	default:
		writeJSON(w, http.StatusAccepted, map[string]any{"id": id})
	}
}

var _ = fmt.Sprintf
