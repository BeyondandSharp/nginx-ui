package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// The read-only nginx log API mirrors the controller's api/nginx_log package:
// the original frontend must keep working against an agent without any client
// change (design/certs-logs-upgrade.md §3.2). Only Raw views exist here: no
// index, no search, no analytics. Every file is opened read-only and pages are
// seek-read one chunk at a time, so a multi-gigabyte access log never lands in
// memory.
const (
	// nginxLogPageSize is api/nginx_log.PageSize.
	nginxLogPageSize = 128 * 1024
	// nginxLogMaxFiles bounds one list response (agent design §3.4).
	nginxLogMaxFiles = 2000
	// nginxLogScanDepth limits directory recursion to the whitelist directory
	// and its immediate subdirectories.
	nginxLogScanDepth = 2
	// nginxLogMaxPathLength bounds request supplied paths.
	nginxLogMaxPathLength = 4096
	// nginxLogTailPingInterval matches the controller's 30s keepalive.
	nginxLogTailPingInterval = 30 * time.Second
	// nginxLogTailReadLimit caps bytes read per poll tick.
	nginxLogTailReadLimit = 256 * 1024
	// nginxLogTailLineLimit caps one websocket text frame / one pending line.
	nginxLogTailLineLimit = 64 * 1024
	// encodedLogPathPrefix is internal/helper's marker for base64url paths in
	// query strings; the frontend encodes the list filter's path the same way.
	encodedLogPathPrefix = "b64_"

	nginxLogIndexStatusNotIndexed = "not_indexed"
)

// nginxLogTailPollInterval is the tail polling cadence (no third-party tail
// library: the agent stays dependency free). A variable so tests can shorten
// it.
var nginxLogTailPollInterval = 500 * time.Millisecond

// Controller error texts worth keeping byte for byte: the frontend may match
// them and users know them.
const (
	nginxLogWhitelistMessage  = "the log path is not under the paths in settings.NginxSettings.LogDirWhiteList"
	nginxLogNotRegularMessage = "Log file %{log_path} is not a regular file. " +
		"If you are using nginx-ui in docker container, please refer to " +
		"https://nginxui.com/zh_CN/guide/config-nginx-log.html for more information."
	nginxLogCompressedMessage = "compressed log files are not supported; only plain text logs can be read"
)

// nginxLogControl is api/nginx_log's controlStruct.
type nginxLogControl struct {
	Type string `json:"type"`
	Path string `json:"path"`
}

// nginxLogEntry mirrors internal/nginx_log.NginxLogWithIndex, the element type
// of api/nginx_log.LogListResponse. Agent-side index fields are always zero and
// index_status is always not_indexed.
type nginxLogEntry struct {
	Path           string `json:"path"`
	Type           string `json:"type"`
	Name           string `json:"name"`
	ConfigFile     string `json:"config_file"`
	IndexStatus    string `json:"index_status"`
	LastModified   int64  `json:"last_modified,omitempty"`
	LastSize       int64  `json:"last_size,omitempty"`
	LastIndexed    int64  `json:"last_indexed,omitempty"`
	IndexStartTime int64  `json:"index_start_time,omitempty"`
	IndexDuration  int64  `json:"index_duration,omitempty"`
	IsCompressed   bool   `json:"is_compressed"`
	HasTimeRange   bool   `json:"has_timerange"`
	DocumentCount  uint64 `json:"document_count,omitempty"`
}

type nginxLogListSummary struct {
	TotalFiles    int `json:"total_files"`
	IndexedFiles  int `json:"indexed_files"`
	IndexingFiles int `json:"indexing_files"`
	DocumentCount int `json:"document_count"`
}

// nginxLogListResponse is api/nginx_log.LogListResponse plus the agent-only
// truncation marker, which the frontend ignores.
type nginxLogListResponse struct {
	Data      []*nginxLogEntry    `json:"data"`
	Summary   nginxLogListSummary `json:"summary"`
	Truncated bool                `json:"truncated,omitempty"`
}

// logErrorContainer is internal/translation.Container, which is how the
// controller serializes log errors: {"message": "...", "args": {...}}.
type logErrorContainer struct {
	Message string         `json:"message"`
	Args    map[string]any `json:"args,omitempty"`
}

// nginxLogPageResponse is api/nginx_log.nginxLogPageResp.
type nginxLogPageResponse struct {
	Content string             `json:"content"`
	Page    int64              `json:"page"`
	Error   *logErrorContainer `json:"error,omitempty"`
}

// nginxLogError builds a controller-compatible cosy error (design appendix A.2).
func nginxLogError(code int32, message string, params ...string) *cosyError {
	return &cosyError{Scope: "nginx_log", Code: code, Message: message, Params: params}
}

// decodeLogPathParam mirrors internal/helper.DecodePathParam: only values with
// the b64_ prefix are decoded, and undecodable values are returned untouched.
func decodeLogPathParam(value string) string {
	if !strings.HasPrefix(value, encodedLogPathPrefix) {
		return value
	}
	remainder := strings.TrimPrefix(value, encodedLogPathPrefix)
	if remainder == "" {
		return value
	}
	decoded, err := base64.RawURLEncoding.DecodeString(remainder)
	if err != nil {
		decoded, err = base64.URLEncoding.DecodeString(remainder)
		if err != nil {
			return value
		}
	}
	if !utf8.Valid(decoded) || bytes.IndexByte(decoded, 0) >= 0 {
		return value
	}
	return string(decoded)
}

// regularLogFile validates a whitelisted log path and resolves it to the real
// file. It returns false for missing paths, directories and special files.
func (s *server) regularLogFile(path string) (string, os.FileInfo, bool) {
	if !s.logPathAllowed(path) {
		return "", nil, false
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", nil, false
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.Mode().IsRegular() {
		return "", nil, false
	}
	return resolved, info, true
}

// handleNginxLogList answers GET /api/nginx_logs: the whitelisted log files
// plus the controller's summary shape.
func (s *server) handleNginxLogList(w http.ResponseWriter, r *http.Request) {
	entries, truncated := s.collectNginxLogs()

	logType := r.URL.Query().Get("type")
	name := r.URL.Query().Get("name")
	path := decodeLogPathParam(r.URL.Query().Get("path"))
	indexed := r.URL.Query().Get("indexed")

	filtered := make([]*nginxLogEntry, 0, len(entries))
	for _, entry := range entries {
		if logType != "" && entry.Type != logType {
			continue
		}
		if name != "" && !strings.Contains(entry.Name, name) {
			continue
		}
		if path != "" && !strings.Contains(entry.Path, path) {
			continue
		}
		// Nothing is ever indexed on an agent, so "indexed" filters can only
		// exclude or keep everything (api/nginx_log/log_list.go:35-49).
		switch indexed {
		case "true", "indexing":
			continue
		}
		filtered = append(filtered, entry)
	}

	sortNginxLogEntries(filtered, queryDefault(r, "sort_by", "name"), queryDefault(r, "order", "desc"))

	writeJSON(w, http.StatusOK, nginxLogListResponse{
		Data: filtered,
		Summary: nginxLogListSummary{
			TotalFiles: len(filtered),
		},
		Truncated: truncated,
	})
}

// collectNginxLogs returns the default access/error logs plus the regular files
// found in the whitelist directories.
func (s *server) collectNginxLogs() ([]*nginxLogEntry, bool) {
	defaults := s.logDefaults()
	pidPath := s.nginx.pidPath()
	seen := make(map[string]bool)
	entries := make([]*nginxLogEntry, 0, 8)
	truncated := false

	add := func(path string) bool {
		cleaned := filepath.Clean(path)
		if isNginxPIDFile(cleaned, pidPath) {
			return true
		}
		if seen[cleaned] {
			return true
		}
		if len(entries) >= nginxLogMaxFiles {
			truncated = true
			return false
		}
		_, info, ok := s.regularLogFile(cleaned)
		if !ok {
			return true
		}
		seen[cleaned] = true
		entries = append(entries, &nginxLogEntry{
			Path:         cleaned,
			Type:         nginxLogTypeOf(cleaned, defaults),
			Name:         filepath.Base(cleaned),
			IndexStatus:  nginxLogIndexStatusNotIndexed,
			LastModified: info.ModTime().Unix(),
			LastSize:     info.Size(),
		})
		return true
	}

	// The two configured default logs are the start of the list even when a
	// whitelist directory scan would not reach them.
	for _, candidate := range []string{defaults.Access, defaults.Error} {
		if candidate != "" {
			add(candidate)
		}
	}
	for _, dir := range s.logScanDirs() {
		if !s.scanNginxLogDir(dir, 1, add) {
			break
		}
	}
	return entries, truncated
}

// isNginxPIDFile reports whether path is the nginx PID file, which must not be
// listed as a log. When the nginx controller reports a PID path, only that
// path is excluded; when it cannot be determined, a file named nginx.pid is
// skipped instead.
func isNginxPIDFile(path, pidPath string) bool {
	cleaned := logPathClean(path)
	if strings.TrimSpace(pidPath) == "" {
		base := filepath.Base(cleaned)
		if isWindowsAbsPath(cleaned) {
			if i := strings.LastIndexAny(cleaned, `\/`); i >= 0 {
				base = cleaned[i+1:]
			}
		}
		return strings.EqualFold(base, "nginx.pid")
	}
	return logPathKey(cleaned) == logPathKey(logPathClean(pidPath))
}

// nginxLogTypeOf classifies a file the way the log pages expect: the configured
// defaults keep their type, other files whose name mentions error are error
// logs and everything else is an access log (design §3.2.1).
func nginxLogTypeOf(path string, defaults logDefaults) string {
	cleaned := filepath.Clean(path)
	if defaults.Access != "" && cleaned == filepath.Clean(defaults.Access) {
		return "access"
	}
	if defaults.Error != "" && cleaned == filepath.Clean(defaults.Error) {
		return "error"
	}
	if strings.Contains(strings.ToLower(filepath.Base(cleaned)), "error") {
		return "error"
	}
	return "access"
}

// scanNginxLogDir walks one whitelist directory. depth starts at 1 for the
// directory itself and 2 for its immediate subdirectories. It reports false as
// soon as the caller's entry limit is reached.
func (s *server) scanNginxLogDir(dir string, depth int, add func(string) bool) bool {
	items, err := os.ReadDir(dir)
	if err != nil {
		return true
	}
	for _, item := range items {
		path := filepath.Join(dir, item.Name())
		if item.IsDir() {
			if depth < nginxLogScanDepth && !s.scanNginxLogDir(path, depth+1, add) {
				return false
			}
			continue
		}
		// Compressed rotated logs are skipped: the raw viewer cannot read them.
		if strings.HasSuffix(strings.ToLower(item.Name()), ".gz") {
			continue
		}
		if !add(path) {
			return false
		}
	}
	return true
}

// nginxLogTypeOrder mirrors internal/nginx_log.typeToInt.
func nginxLogTypeOrder(logType string) int {
	if logType == "access" {
		return 0
	}
	return 1
}

// nginxLogSortCompare mirrors internal/nginx_log.sortCompareWithIndex for the
// fields an agent can produce: name (default) and type.
func nginxLogSortCompare(a, b *nginxLogEntry, key, order string) bool {
	var flag bool
	switch key {
	case "type":
		flag = nginxLogTypeOrder(a.Type) > nginxLogTypeOrder(b.Type)
	default:
		flag = a.Name > b.Name
	}
	if order == "asc" {
		flag = !flag
	}
	return flag
}

// sortNginxLogEntries uses the controller's exact comparator so the list order
// seen on an agent matches the order a full instance produces.
func sortNginxLogEntries(entries []*nginxLogEntry, key, order string) {
	slices.SortStableFunc(entries, func(a, b *nginxLogEntry) int {
		if nginxLogSortCompare(a, b, key, order) {
			return 1
		}
		return -1
	})
}

// handleNginxLogPage answers POST /api/nginx_log/page?page=N with one 128 KiB
// page of a whitelisted log file (api/nginx_log/log_page.go).
func (s *server) handleNginxLogPage(w http.ResponseWriter, r *http.Request) {
	// cast.ToInt64 semantics: an unparsable page means "the last page".
	page, _ := strconv.ParseInt(r.URL.Query().Get("page"), 10, 64)
	if page < 0 {
		page = 0
	}

	var control nginxLogControl
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&control); err != nil {
		writeJSON(w, http.StatusNotAcceptable, map[string]any{
			"scope": "validate", "code": 406, "message": "Requested with wrong parameters",
		})
		return
	}

	logPath, info, logErr := s.resolveNginxLogFile(control.Path, control.Type)
	if logErr != nil {
		writeNginxLogPageError(w, logErr)
		return
	}
	// to fix: seek invalid argument #674 (empty files have no page).
	if info.Size() == 0 {
		writeJSON(w, http.StatusOK, nginxLogPageResponse{Page: 1, Content: ""})
		return
	}

	totalPage := info.Size() / nginxLogPageSize
	if info.Size()%nginxLogPageSize > 0 {
		totalPage++
	}
	if page == 0 {
		page = totalPage
	}

	file, err := openLogFile(logPath)
	if err != nil {
		writeNginxLogPageError(w, nginxLogError(50000, err.Error()))
		return
	}
	defer file.Close()

	offset := (page - 1) * nginxLogPageSize
	if _, err := file.Seek(offset, io.SeekStart); err != nil && !errors.Is(err, io.EOF) {
		writeNginxLogPageError(w, nginxLogError(50000, err.Error()))
		return
	}
	buf := make([]byte, nginxLogPageSize)
	n, err := file.Read(buf)
	if err != nil && !errors.Is(err, io.EOF) {
		writeNginxLogPageError(w, nginxLogError(50000, err.Error()))
		return
	}
	writeJSON(w, http.StatusOK, nginxLogPageResponse{Page: page, Content: string(buf[:n])})
}

// resolveNginxLogFile applies the whitelist to a page/tail request and returns
// the real file. An explicit path wins over the type default, exactly like
// api/nginx_log.getLogPath.
func (s *server) resolveNginxLogFile(path, logType string) (string, os.FileInfo, *cosyError) {
	raw := strings.TrimSpace(path)
	if raw == "" {
		defaults := s.logDefaults()
		if logType == "error" {
			raw = defaults.Error
			if raw == "" {
				return "", nil, nginxLogError(50006, "the error log path is not configured on this node")
			}
		} else {
			raw = defaults.Access
			if raw == "" {
				return "", nil, nginxLogError(50007, "the access log path is not configured on this node")
			}
		}
	}

	cleaned, ok := cleanLogPath(raw)
	if !ok {
		return "", nil, nginxLogError(50001, nginxLogWhitelistMessage)
	}
	// The raw views cannot decode compressed rotated logs; the controller's
	// list skips them too (design §3.3).
	if strings.HasSuffix(strings.ToLower(cleaned), ".gz") {
		return "", nil, nginxLogError(50024, cleaned+" is compressed: "+nginxLogCompressedMessage)
	}

	lstat, err := os.Lstat(cleaned)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			if !s.logPathUnderWhiteList(cleaned) {
				return "", nil, nginxLogError(50001, nginxLogWhitelistMessage)
			}
			return "", nil, nginxLogError(50013, "log file {0} does not exist", cleaned)
		}
		return "", nil, nginxLogError(50000, err.Error())
	}

	resolved := cleaned
	if lstat.Mode()&os.ModeSymlink != 0 {
		// Stat before open: a symlink must resolve to a regular file inside the
		// whitelist, never to a FIFO/device that would block the agent.
		resolved, err = filepath.EvalSymlinks(cleaned)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return "", nil, nginxLogError(50013, "log file {0} does not exist", cleaned)
			}
			return "", nil, nginxLogError(50000, err.Error())
		}
	}
	if !s.logPathUnderWhiteList(resolved) {
		return "", nil, nginxLogError(50001, nginxLogWhitelistMessage)
	}
	info, err := os.Stat(resolved)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", nil, nginxLogError(50013, "log file {0} does not exist", cleaned)
		}
		return "", nil, nginxLogError(50000, err.Error())
	}
	if !info.Mode().IsRegular() {
		return "", nil, nginxLogError(50024, nginxLogNotRegularMessage, cleaned)
	}
	return resolved, info, nil
}

// writeNginxLogPageError renders the controller's page error shape: a 500 with
// {"content":"","page":0,"error":{...}} so RawLogViewer's e.error branch works.
func writeNginxLogPageError(w http.ResponseWriter, logErr *cosyError) {
	container := &logErrorContainer{Message: logErr.Error()}
	if logErr.Code == 50024 && len(logErr.Params) == 1 {
		// The controller hands the untranslated template plus args to the UI.
		container = &logErrorContainer{
			Message: logErr.Message,
			Args:    map[string]any{"log_path": logErr.Params[0]},
		}
	}
	writeJSON(w, http.StatusInternalServerError, nginxLogPageResponse{Error: container})
}

// handleDefaultLogDir answers GET /api/nginx_log/default_log_dir
// (api/nginx_log/settings.go:25-49) from the same logDefaults() the agent info
// endpoint exposes, so the two can never drift apart.
func (s *server) handleDefaultLogDir(w http.ResponseWriter, r *http.Request) {
	defaults := s.logDefaults()

	dir := ""
	if defaults.Access != "" {
		dir = logPathDir(defaults.Access)
	} else if defaults.Prefix != "" {
		dir = logPathJoin(defaults.Prefix, "logs")
	}

	access := ""
	if defaults.Access != "" && s.logPathAllowed(defaults.Access) {
		access = defaults.Access
	}
	errorPath := ""
	if defaults.Error != "" && s.logPathAllowed(defaults.Error) {
		errorPath = defaults.Error
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"access_log_dir":  dir,
		"access_log_path": access,
		"error_log_path":  errorPath,
	})
}

// handleAdvancedIndexingStatus is the compatibility stub the original log page
// calls on mount: an agent has no indexer, so advanced indexing is always off.
func (s *server) handleAdvancedIndexingStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"enabled": false})
}

// handleNginxLogWebSocket answers WS GET /api/nginx_log: the client sends a
// control frame, the agent streams one text frame per new log line.
func (s *server) handleNginxLogWebSocket(w http.ResponseWriter, r *http.Request) {
	conn, err := upgradeWebSocket(w, r)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"message": err.Error()})
		return
	}
	defer conn.Close()

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()

	controls := make(chan nginxLogControl, 1)
	errs := make(chan error, 2)

	go func() {
		errs <- s.readNginxLogControls(ctx, conn, controls)
	}()
	tailDone := make(chan struct{})
	go func() {
		defer close(tailDone)
		errs <- s.tailNginxLog(ctx, conn, controls)
	}()

	err = <-errs
	cancel()
	<-tailDone
	if err != nil {
		_ = conn.WriteText([]byte(nginxLogErrorMessage(err)))
	}
}

// nginxLogErrorMessage renders an error for a websocket text frame. The
// not-regular template keeps its %{log_path} placeholder for the controller
// UI's translation layer, so fill it in here for the plain text frame.
func nginxLogErrorMessage(err error) string {
	var cosyErr *cosyError
	if errors.As(err, &cosyErr) && cosyErr.Code == 50024 && len(cosyErr.Params) == 1 {
		message := strings.ReplaceAll(cosyErr.Message, "%{log_path}", cosyErr.Params[0])
		return strings.ReplaceAll(message, "{0}", cosyErr.Params[0])
	}
	return err.Error()
}

// readNginxLogControls reads the client's control frames (the log the session
// should follow). A nil error means the peer closed cleanly.
func (s *server) readNginxLogControls(ctx context.Context, conn *wsConn, controls chan<- nginxLogControl) error {
	for {
		opcode, payload, err := conn.ReadFrame()
		if err != nil {
			return nil
		}
		switch opcode {
		case opText:
		case opPing, opPong:
			// ReadFrame already answered a ping with a pong.
			continue
		default:
			return nginxLogError(50025, "invalid websocket message type")
		}
		var control nginxLogControl
		if err := json.Unmarshal(payload, &control); err != nil {
			return nginxLogError(50000, "invalid log control message")
		}
		select {
		case controls <- control:
		case <-ctx.Done():
			return nil
		}
	}
}

// tailNginxLog starts at the end of the file like the controller's tail
// (tail.SeekInfo{Whence: io.SeekEnd}) and follows new lines until the session
// ends. A new control frame switches to another log.
func (s *server) tailNginxLog(ctx context.Context, conn *wsConn, controls <-chan nginxLogControl) error {
	var control nginxLogControl
	select {
	case control = <-controls:
	case <-ctx.Done():
		return nil
	}

	for {
		path, _, logErr := s.resolveNginxLogFile(control.Path, control.Type)
		if logErr != nil {
			return logErr
		}
		file, err := openLogFile(path)
		if err != nil {
			return err
		}
		next, err := s.followNginxLog(ctx, conn, controls, path, file)
		if err != nil {
			return err
		}
		if next == nil {
			return nil
		}
		control = *next
	}
}

// followNginxLog streams appended lines from one file. It returns the next
// control frame when the client switches logs, or nil when the session ends.
// It owns file and closes it on every return, including after a rotation.
func (s *server) followNginxLog(ctx context.Context, conn *wsConn, controls <-chan nginxLogControl, path string, file *os.File) (*nginxLogControl, error) {
	defer func() { _ = file.Close() }()

	// Capture the file identity from the open handle. On Windows os.Stat only
	// records the path and resolves the file id lazily inside os.SameFile, so
	// an os.Stat result would be compared against the path it already points
	// at and a rename rotation would look like the same file.
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	offset := info.Size()
	pending := make([]byte, 0, nginxLogTailLineLimit)
	poll := time.NewTicker(nginxLogTailPollInterval)
	defer poll.Stop()
	pinger := time.NewTicker(nginxLogTailPingInterval)
	defer pinger.Stop()

	for {
		select {
		case <-ctx.Done():
			return nil, nil
		case control := <-controls:
			return &control, nil
		case <-pinger.C:
			if err := conn.WritePing(); err != nil {
				return nil, err
			}
		case <-poll.C:
			current, err := os.Stat(path)
			if err != nil {
				// The path may be missing for a moment during rotation; retry
				// on the next tick instead of ending the stream.
				continue
			}
			rotated := !os.SameFile(info, current)
			if rotated || current.Size() < offset {
				// Rotation (new inode) or truncation (same inode, shorter):
				// reopen and stream from the start of the current content.
				if err := file.Close(); err != nil {
					return nil, err
				}
				file, err = openLogFile(path)
				if err != nil {
					return nil, err
				}
				info, err = file.Stat()
				if err != nil {
					return nil, err
				}
				current = info
				offset = 0
				pending = pending[:0]
				if current.Size() == 0 {
					continue
				}
			}
			if current.Size() == offset {
				continue
			}

			if _, err := file.Seek(offset, io.SeekStart); err != nil {
				return nil, err
			}
			remaining := current.Size() - offset
			if remaining > nginxLogTailReadLimit {
				remaining = nginxLogTailReadLimit
			}
			chunk := make([]byte, remaining)
			n, readErr := file.Read(chunk)
			if readErr != nil && !errors.Is(readErr, io.EOF) {
				return nil, readErr
			}
			if n == 0 {
				continue
			}
			offset += int64(n)
			pending = append(pending, chunk[:n]...)

			lines := bytes.Split(pending, []byte{'\n'})
			pending = append(pending[:0], lines[len(lines)-1]...)
			for _, line := range lines[:len(lines)-1] {
				if err := writeNginxLogLine(conn, line); err != nil {
					return nil, err
				}
			}
			// Keep the pending partial line bounded (design §3.4: 64 KiB).
			if len(pending) > nginxLogTailLineLimit {
				pending = append(pending[:0], pending[len(pending)-nginxLogTailLineLimit:]...)
			}
		}
	}
}

// writeNginxLogLine sends one line as a text frame. Overlong lines are
// truncated so a single frame never grows past the agent's 1 MiB frame limit.
func writeNginxLogLine(conn *wsConn, line []byte) error {
	if len(line) > nginxLogTailLineLimit {
		line = line[:nginxLogTailLineLimit]
	}
	return conn.WriteText(line)
}

// WritePing sends a websocket ping control frame.
func (c *wsConn) WritePing() error {
	return c.writeFrame(opPing, nil)
}
