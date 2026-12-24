package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	// maxApplyOps bounds one transaction. The controller merges a batch
	// operation into a single apply, so a batch of many sites can be large.
	maxApplyOps = 32
	// maxApplyBodyBytes bounds the JSON body of one transaction.
	maxApplyBodyBytes = 16 << 20
	// defaultApplyLockTimeout bounds how long an apply waits for another one.
	defaultApplyLockTimeout = 30 * time.Second
	// applyAbsentDigest is the if_match value meaning "the file must not exist".
	applyAbsentDigest = "absent"
)

const (
	applyOpWrite      = "write"
	applyOpRemove     = "remove"
	applyOpRename     = "rename"
	applyOpSymlink    = "symlink"
	applyOpRemoveLink = "remove_link"

	applyResultApplied = "applied"
	applyResultNoop    = "noop"

	applyModeReload = "reload"
	applyModeTest   = "test"
	applyModeNone   = "none"
)

// applyAllowedDirs is deliberately narrow: the controller only writes site,
// stream and managed-upstream files, never the entry file or other includes.
var applyAllowedDirs = map[string]bool{
	"conf.d":            true,
	"sites-available":   true,
	"sites-enabled":     true,
	"streams-available": true,
	"streams-enabled":   true,
}

// applyAvailableForEnabled maps an enabled directory to the available directory
// a symlink is allowed to point at.
var applyAvailableForEnabled = map[string]string{
	"sites-enabled":   "sites-available",
	"streams-enabled": "streams-available",
}

type applyOpRequest struct {
	Op      string  `json:"op"`
	Path    string  `json:"path"`
	From    string  `json:"from"`
	To      string  `json:"to"`
	Target  string  `json:"target"`
	Content string  `json:"content"`
	Mode    *int    `json:"mode"`
	IfMatch *string `json:"if_match"`
}

type applyRequest struct {
	Ops   []applyOpRequest `json:"ops"`
	Apply string           `json:"apply"`
	// AllowRestrictedDirectives is accepted for wire compatibility but has no
	// effect: the agent never writes restricted directives, even when the
	// controller already passed its own 2FA gate. The node is the last line of
	// defense (design/CONTRACT.md §1.3).
	AllowRestrictedDirectives bool `json:"allow_restricted_directives"`
}

type applyOpResult struct {
	Op     string `json:"op"`
	Path   string `json:"path"`
	Result string `json:"result"`
}

type applyControlResult struct {
	Message string `json:"message"`
	Level   int    `json:"level"`
}

type applyResponse struct {
	Changed bool                `json:"changed"`
	Ops     []applyOpResult     `json:"ops"`
	Test    *applyControlResult `json:"test,omitempty"`
	Reload  *applyControlResult `json:"reload,omitempty"`
}

// applyPath is a validated relative configuration path.
type applyPath struct {
	dir  string
	name string
	abs  string
}

// applyPreparedOp is a syntactically valid operation. All filesystem facts are
// collected later, under the write lock.
type applyPreparedOp struct {
	op         string
	path       applyPath
	from       applyPath
	to         applyPath
	content    []byte
	mode       os.FileMode
	link       string
	ifMatch    string
	hasIfMatch bool
}

// applyPlan is the pre-flight decision for one operation.
type applyPlan struct {
	noop  bool
	write string // resolved write target (symlinks preserved)
}

type applySnapshot struct {
	path    string
	kind    string
	content []byte
	mode    os.FileMode
	link    string
}

// applyHTTPError carries the HTTP status and the JSON error body.
type applyHTTPError struct {
	status int
	err    *cosyError
}

func (e *applyHTTPError) Error() string {
	if e == nil {
		return ""
	}
	return e.err.Error()
}

func apiError(scope string, code int32, message string, params ...string) *cosyError {
	return &cosyError{Scope: scope, Code: code, Message: message, Params: params}
}

func newApplyHTTPError(status int, scope string, code int32, message string, params ...string) *applyHTTPError {
	return &applyHTTPError{status: status, err: apiError(scope, code, message, params...)}
}

func applyBadRequest(message string, params ...string) *applyHTTPError {
	return newApplyHTTPError(http.StatusBadRequest, "files", 40000, message, params...)
}

func applyForbidden(message string, params ...string) *applyHTTPError {
	return newApplyHTTPError(http.StatusForbidden, "files", 40300, message, params...)
}

func applyConflict(message string, params ...string) *applyHTTPError {
	return newApplyHTTPError(http.StatusConflict, "files", 40900, message, params...)
}

func applyTooLarge(message string, params ...string) *applyHTTPError {
	return newApplyHTTPError(http.StatusRequestEntityTooLarge, "files", 41300, message, params...)
}

func applyInternal(message string, params ...string) *applyHTTPError {
	return newApplyHTTPError(http.StatusInternalServerError, "files", 50000, message, params...)
}

func writeApplyHTTPError(w http.ResponseWriter, e *applyHTTPError) {
	writeJSON(w, e.status, e.err)
}

// handleFilesApply performs a transactional set of file operations, validates
// the configuration once, reloads nginx at most once and rolls everything back
// when nginx rejects the result.
//
// See design/sites-upstream.md §4.3.
func (s *server) handleFilesApply(w http.ResponseWriter, r *http.Request) {
	request, herr := decodeApplyRequest(w, r)
	if herr != nil {
		writeApplyHTTPError(w, herr)
		return
	}
	ops, herr := s.prepareApply(request)
	if herr != nil {
		writeApplyHTTPError(w, herr)
		return
	}

	if !s.acquireApplyLock(s.applyLockWait()) {
		w.Header().Set("Retry-After", "1")
		writeJSON(w, http.StatusServiceUnavailable, apiError("files", 50300, "another apply is running"))
		return
	}
	defer s.applyMu.Unlock()

	response, herr := s.executeApply(ops, request.Apply)
	if herr != nil {
		writeApplyHTTPError(w, herr)
		return
	}
	writeJSON(w, http.StatusOK, response)
}

func decodeApplyRequest(w http.ResponseWriter, r *http.Request) (*applyRequest, *applyHTTPError) {
	body := http.MaxBytesReader(w, r.Body, maxApplyBodyBytes)
	var request applyRequest
	if err := json.NewDecoder(body).Decode(&request); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return nil, applyTooLarge("apply request body is too large")
		}
		return nil, applyBadRequest("invalid apply request body")
	}
	if len(request.Ops) == 0 {
		return nil, applyBadRequest("apply request has no operations")
	}
	if len(request.Ops) > maxApplyOps {
		return nil, applyTooLarge("too many operations: limit is {0}", strconv.Itoa(maxApplyOps))
	}
	switch request.Apply {
	case "":
		request.Apply = applyModeReload
	case applyModeReload, applyModeTest, applyModeNone:
	default:
		return nil, applyBadRequest("invalid apply mode: {0}", request.Apply)
	}
	return &request, nil
}

func (s *server) applyLockWait() time.Duration {
	if s.applyLockTimeout > 0 {
		return s.applyLockTimeout
	}
	return defaultApplyLockTimeout
}

// acquireApplyLock waits for the write lock without claiming it forever when
// the caller gives up. Mutex.TryLock keeps every waiter in the mutex's own
// queue, so a timed-out request cannot leave a goroutine holding the lock.
func (s *server) acquireApplyLock(timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for {
		if s.applyMu.TryLock() {
			return true
		}
		if !time.Now().Before(deadline) {
			return false
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// prepareApply validates every operation without touching the filesystem.
func (s *server) prepareApply(request *applyRequest) ([]applyPreparedOp, *applyHTTPError) {
	ops := make([]applyPreparedOp, 0, len(request.Ops))
	for index, raw := range request.Ops {
		op, herr := s.prepareApplyOp(raw)
		if herr != nil {
			herr.err.Message = fmt.Sprintf("op %d: %s", index, herr.err.Message)
			return nil, herr
		}
		ops = append(ops, op)
	}
	return ops, nil
}

func (s *server) prepareApplyOp(raw applyOpRequest) (applyPreparedOp, *applyHTTPError) {
	op := applyPreparedOp{op: strings.TrimSpace(raw.Op)}

	switch op.op {
	case applyOpWrite:
		path, herr := s.resolveApplyPath(raw.Path)
		if herr != nil {
			return op, herr
		}
		mode := os.FileMode(0o644)
		if raw.Mode != nil {
			if *raw.Mode < 0 || *raw.Mode > 0o777 {
				return op, applyBadRequest("invalid file mode: {0}", strconv.Itoa(*raw.Mode))
			}
			mode = os.FileMode(*raw.Mode)
		}
		if herr := validateApplyContent(raw.Content); herr != nil {
			return op, herr
		}
		if raw.IfMatch != nil {
			digest := strings.TrimSpace(*raw.IfMatch)
			if digest != applyAbsentDigest && !isSHA256Hex(digest) {
				return op, applyBadRequest("invalid if_match digest")
			}
			op.ifMatch = digest
			op.hasIfMatch = true
		}
		op.path = path
		op.content = []byte(raw.Content)
		op.mode = mode
		return op, nil

	case applyOpRemove:
		path, herr := s.resolveApplyPath(raw.Path)
		if herr != nil {
			return op, herr
		}
		op.path = path
		return op, nil

	case applyOpRename:
		from, herr := s.resolveApplyPath(raw.From)
		if herr != nil {
			return op, herr
		}
		to, herr := s.resolveApplyPath(raw.To)
		if herr != nil {
			return op, herr
		}
		if from.dir != to.dir {
			return op, applyForbidden("rename must stay inside one directory")
		}
		if raw.IfMatch != nil {
			digest := strings.TrimSpace(*raw.IfMatch)
			if digest != applyAbsentDigest && !isSHA256Hex(digest) {
				return op, applyBadRequest("invalid if_match digest")
			}
			op.ifMatch = digest
			op.hasIfMatch = true
		}
		op.from = from
		op.to = to
		return op, nil

	case applyOpSymlink:
		path, herr := s.resolveApplyPath(raw.Path)
		if herr != nil {
			return op, herr
		}
		if _, ok := applyAvailableForEnabled[path.dir]; !ok {
			return op, applyForbidden("symlinks are only allowed in sites-enabled or streams-enabled")
		}
		linkTarget, herr := s.validateApplySymlinkTarget(path, raw.Target)
		if herr != nil {
			return op, herr
		}
		op.path = path
		op.link = linkTarget
		return op, nil

	case applyOpRemoveLink:
		path, herr := s.resolveApplyPath(raw.Path)
		if herr != nil {
			return op, herr
		}
		if _, ok := applyAvailableForEnabled[path.dir]; !ok {
			return op, applyForbidden("remove_link is only allowed in sites-enabled or streams-enabled")
		}
		op.path = path
		return op, nil

	default:
		return op, applyBadRequest("unknown operation: {0}", raw.Op)
	}
}

// resolveApplyPath validates a relative path under confDir against the write
// whitelist.
func (s *server) resolveApplyPath(raw string) (applyPath, *applyHTTPError) {
	var path applyPath
	if raw == "" || !utf8.ValidString(raw) || strings.ContainsRune(raw, 0) {
		return path, applyBadRequest("invalid configuration path")
	}
	if strings.Contains(raw, "\\") || filepath.IsAbs(raw) {
		return path, applyBadRequest("configuration paths must be relative and use '/'")
	}
	parts := strings.Split(raw, "/")
	if len(parts) != 2 {
		return path, applyForbidden("path must be a direct child of a whitelisted directory")
	}
	for _, part := range parts {
		if part == "" || part == "." || part == ".." {
			return path, applyForbidden("path contains an invalid segment")
		}
	}
	if !applyAllowedDirs[parts[0]] {
		return path, applyForbidden("directory is not writable: {0}", parts[0])
	}

	confDir := filepath.Clean(s.nginx.confDir())
	abs := filepath.Join(confDir, parts[0], parts[1])
	if fsHostSamePath(filepath.Clean(abs), filepath.Clean(s.nginx.confEntryFile())) {
		return path, applyForbidden("the nginx entry configuration is not writable")
	}
	if !isUnderDirectory(abs, confDir) {
		return path, applyForbidden("path escapes the nginx conf dir: {0}", raw)
	}
	return applyPath{dir: parts[0], name: parts[1], abs: abs}, nil
}

// validateApplySymlinkTarget checks that target is a relative link that
// resolves to the matching *-available/<name> path inside confDir.
func (s *server) validateApplySymlinkTarget(link applyPath, raw string) (string, *applyHTTPError) {
	if raw == "" || !utf8.ValidString(raw) || strings.ContainsRune(raw, 0) || strings.Contains(raw, "\\") {
		return "", applyBadRequest("invalid symlink target")
	}
	if filepath.IsAbs(raw) {
		return "", applyBadRequest("symlink target must be relative")
	}

	confDir := filepath.Clean(s.nginx.confDir())
	resolved := filepath.Clean(filepath.Join(confDir, link.dir, raw))
	if !isUnderDirectory(resolved, confDir) {
		return "", applyForbidden("symlink target escapes the nginx conf dir")
	}
	expectedDir := applyAvailableForEnabled[link.dir]

	resolvedReal, err := resolveExistingSymlinks(resolved)
	if err != nil {
		return "", applyForbidden("symlink target cannot be resolved")
	}
	expectedNames := fsHostEnabledLinkBaseNames(link.name)
	resolvedExpected := 0
	for _, expectedName := range expectedNames {
		expected := filepath.Join(confDir, expectedDir, expectedName)
		expectedReal, resolveErr := resolveExistingSymlinks(expected)
		if resolveErr != nil {
			continue
		}
		resolvedExpected++
		if fsHostSamePath(filepath.Clean(resolvedReal), filepath.Clean(expectedReal)) {
			return filepath.Clean(filepath.FromSlash(raw)), nil
		}
	}
	if resolvedExpected == 0 {
		return "", applyForbidden("symlink target cannot be resolved")
	}
	return "", applyForbidden("symlink target must point at {0}", filepath.Join(expectedDir, link.name))
}

// validateApplyContent validates the bytes that will be written. The
// restricted-directive denylist is always enforced: allow_restricted_directives
// is accepted on the wire but never honored on the node, which is the last line
// of defense even when the controller passed its own 2FA gate.
func validateApplyContent(content string) *applyHTTPError {
	err := validateConfigContent(content)
	if err == nil {
		return nil
	}
	cosyErr, ok := err.(*cosyError)
	if !ok {
		return applyBadRequest("invalid configuration content")
	}
	return &applyHTTPError{status: http.StatusBadRequest, err: cosyErr}
}

// executeApply plans, snapshots, executes and validates one transaction. The
// caller holds applyMu.
func (s *server) executeApply(ops []applyPreparedOp, apply string) (*applyResponse, *applyHTTPError) {
	plans := make([]applyPlan, len(ops))
	for index := range ops {
		plan, herr := s.planApplyOp(ops[index])
		if herr != nil {
			return nil, herr
		}
		plans[index] = plan
	}

	paths := make([]string, 0, len(ops)*2)
	for index := range ops {
		switch ops[index].op {
		case applyOpWrite:
			paths = append(paths, plans[index].write)
		case applyOpRename:
			paths = append(paths, ops[index].from.abs, ops[index].to.abs)
		default:
			paths = append(paths, ops[index].path.abs)
		}
	}
	snapshots := snapshotApplyPaths(paths)
	restore := func() error { return restoreApplySnapshots(snapshots) }

	results := make([]applyOpResult, len(ops))
	changed := false
	for index, op := range ops {
		result := applyOpResult{Op: op.op, Path: applyResultPath(op), Result: applyResultNoop}
		if !plans[index].noop {
			if err := s.runApplyOp(op, plans[index]); err != nil {
				rollbackErr := restore()
				message := err.Error()
				if rollbackErr != nil {
					message += "; rollback: " + rollbackErr.Error()
				}
				return nil, applyInternal("apply failed: {0}", message)
			}
			result.Result = applyResultApplied
			changed = true
		}
		results[index] = result
	}

	response := &applyResponse{Changed: changed, Ops: results}
	if !changed || apply == applyModeNone {
		return response, nil
	}

	testOutput, testErr := s.nginx.test()
	testMessage := controlMessage(testOutput, testErr)
	if controlFailed(testOutput, testErr) {
		if rollbackErr := restore(); rollbackErr != nil {
			return nil, applyInternal("nginx test failed: {0}; rollback: {1}",
				testMessage, rollbackErr.Error())
		}
		return nil, &applyHTTPError{
			status: http.StatusUnprocessableEntity,
			err: &cosyError{
				Scope:   "nginx",
				Code:    50000,
				Message: "nginx error: {0}",
				Params:  []string{testMessage},
			},
		}
	}
	testLevel := logLevelOf(testMessage)
	if testLevel == levelUnknown {
		testLevel = levelInfo
	}
	response.Test = &applyControlResult{Message: testMessage, Level: testLevel}

	if apply != applyModeReload {
		return response, nil
	}

	reloadOutput, reloadErr := s.nginx.reload()
	reloadMessage := controlMessage(reloadOutput, reloadErr)
	if !controlFailed(reloadOutput, reloadErr) {
		reloadLevel := logLevelOf(reloadMessage)
		if reloadLevel == levelUnknown {
			reloadLevel = levelInfo
		}
		response.Reload = &applyControlResult{Message: reloadMessage, Level: reloadLevel}
		return response, nil
	}

	rollbackErr := restore()
	// Try once more to converge the running nginx with the restored files.
	_, _ = s.nginx.test()
	retryOutput, retryErr := s.nginx.reload()
	message := reloadMessage
	if retryMessage := controlMessage(retryOutput, retryErr); retryMessage != "" {
		message += "; retry: " + retryMessage
	}
	if rollbackErr != nil {
		message += "; rollback: " + rollbackErr.Error()
	}
	return nil, &applyHTTPError{
		status: http.StatusInternalServerError,
		err: &cosyError{
			Scope:   "nginx",
			Code:    50000,
			Message: "nginx error: {0}",
			Params:  []string{message},
		},
	}
}

func applyResultPath(op applyPreparedOp) string {
	switch op.op {
	case applyOpRename:
		return op.to.dir + "/" + op.to.name
	default:
		return op.path.dir + "/" + op.path.name
	}
}

// planApplyOp decides whether an operation is a no-op and detects conflicts.
// It writes nothing.
func (s *server) planApplyOp(op applyPreparedOp) (applyPlan, *applyHTTPError) {
	switch op.op {
	case applyOpWrite:
		return s.planApplyWrite(op)
	case applyOpRemove, applyOpRemoveLink:
		info, err := os.Lstat(op.path.abs)
		if fsIsNotExist(err) {
			return applyPlan{noop: true}, nil
		}
		if err != nil {
			return applyPlan{}, applyInternal("cannot inspect {0}: {1}", op.path.abs, err.Error())
		}
		if info.IsDir() {
			return applyPlan{}, applyForbidden("refusing to remove a directory: {0}", op.path.dir+"/"+op.path.name)
		}
		return applyPlan{}, nil
	case applyOpSymlink:
		info, err := os.Lstat(op.path.abs)
		if fsIsNotExist(err) {
			return applyPlan{}, nil
		}
		if err != nil {
			return applyPlan{}, applyInternal("cannot inspect {0}: {1}", op.path.abs, err.Error())
		}
		if info.Mode()&os.ModeSymlink == 0 {
			// Windows falls back to a regular file with the target's content
			// when creating a symlink needs a privilege the agent lacks.
			if info.Mode().IsRegular() && fsLinkFallbackMatches(op.path.abs, op.link) {
				return applyPlan{noop: true}, nil
			}
			return applyPlan{}, applyConflict("path already exists and is not a symlink: {0}",
				op.path.dir+"/"+op.path.name)
		}
		existing, readErr := os.Readlink(op.path.abs)
		if readErr != nil {
			return applyPlan{}, applyConflict("cannot read existing symlink: {0}", op.path.abs)
		}
		if sameSymlinkTarget(op.path.abs, existing, op.link) {
			return applyPlan{noop: true}, nil
		}
		return applyPlan{}, applyConflict("symlink already points elsewhere: {0}", existing)
	case applyOpRename:
		return s.planApplyRename(op)
	default:
		return applyPlan{}, applyBadRequest("unknown operation: {0}", op.op)
	}
}

func (s *server) planApplyWrite(op applyPreparedOp) (applyPlan, *applyHTTPError) {
	target, herr := s.applyWriteTarget(op.path)
	if herr != nil {
		return applyPlan{}, herr
	}
	info, err := os.Lstat(target)
	exists := err == nil
	if err != nil && !fsIsNotExist(err) {
		return applyPlan{}, applyInternal("cannot inspect {0}: {1}", target, err.Error())
	}
	if exists && info.IsDir() {
		return applyPlan{}, applyForbidden("refusing to overwrite a directory: {0}", applyResultPath(op))
	}

	var existing []byte
	var existingMode os.FileMode
	if exists {
		existing, err = os.ReadFile(target)
		if err != nil {
			return applyPlan{}, applyInternal("cannot read {0}: {1}", target, err.Error())
		}
		existingMode = info.Mode().Perm()
	}

	if op.hasIfMatch {
		switch {
		case op.ifMatch == applyAbsentDigest:
			if exists {
				return applyPlan{}, applyConflict("file already exists: {0}", applyResultPath(op))
			}
		case !exists:
			return applyPlan{}, applyConflict("file does not exist: {0}", applyResultPath(op))
		case sha256Hex(existing) != op.ifMatch:
			return applyPlan{}, applyConflict("file changed since it was read: {0}", applyResultPath(op))
		}
	}

	if exists && bytes.Equal(existing, op.content) && fsHostModeMatches(existingMode, op.mode) {
		return applyPlan{noop: true, write: target}, nil
	}
	return applyPlan{write: target}, nil
}

func (s *server) planApplyRename(op applyPreparedOp) (applyPlan, *applyHTTPError) {
	fromInfo, fromErr := os.Lstat(op.from.abs)
	toInfo, toErr := os.Lstat(op.to.abs)
	fromExists := fromErr == nil
	toExists := toErr == nil
	if fromErr != nil && !fsIsNotExist(fromErr) {
		return applyPlan{}, applyInternal("cannot inspect {0}: {1}", op.from.abs, fromErr.Error())
	}
	if toErr != nil && !fsIsNotExist(toErr) {
		return applyPlan{}, applyInternal("cannot inspect {0}: {1}", op.to.abs, toErr.Error())
	}
	if fromExists && fromInfo.IsDir() {
		return applyPlan{}, applyForbidden("refusing to rename a directory: {0}", applyResultPath(op))
	}
	if toExists && toInfo.IsDir() {
		return applyPlan{}, applyForbidden("refusing to rename over a directory: {0}", applyResultPath(op))
	}

	if !fromExists {
		// Idempotent retry: a previous request renamed it and the caller is
		// asking again. Only a matching if_match makes that a no-op.
		if toExists && renameDigestMatches(op) {
			return applyPlan{noop: true}, nil
		}
		return applyPlan{}, applyConflict("rename source does not exist: {0}", op.from.dir+"/"+op.from.name)
	}

	if op.hasIfMatch {
		content, err := os.ReadFile(op.from.abs)
		if err != nil {
			return applyPlan{}, applyInternal("cannot read {0}: {1}", op.from.abs, err.Error())
		}
		switch {
		case op.ifMatch == applyAbsentDigest:
			return applyPlan{}, applyConflict("rename source exists: {0}", op.from.dir+"/"+op.from.name)
		case sha256Hex(content) != op.ifMatch:
			return applyPlan{}, applyConflict("file changed since it was read: {0}", op.from.dir+"/"+op.from.name)
		}
	}
	if toExists {
		return applyPlan{}, applyConflict("rename target already exists: {0}", applyResultPath(op))
	}
	return applyPlan{}, nil
}

func renameDigestMatches(op applyPreparedOp) bool {
	if op.ifMatch == "" || op.ifMatch == applyAbsentDigest {
		return false
	}
	content, err := os.ReadFile(op.to.abs)
	if err != nil {
		return false
	}
	return sha256Hex(content) == op.ifMatch
}

// runApplyOp performs one planned operation.
func (s *server) runApplyOp(op applyPreparedOp, plan applyPlan) error {
	switch op.op {
	case applyOpWrite:
		if err := os.MkdirAll(filepath.Dir(plan.write), 0o755); err != nil {
			return err
		}
		return writeFileAtomic(plan.write, op.content, op.mode.Perm())
	case applyOpRemove, applyOpRemoveLink:
		return os.Remove(op.path.abs)
	case applyOpRename:
		return fsRenameWithRetry(op.from.abs, op.to.abs)
	case applyOpSymlink:
		if err := os.MkdirAll(filepath.Dir(op.path.abs), 0o755); err != nil {
			return err
		}
		return fsCreateSymlink(op.link, op.path.abs)
	default:
		return fmt.Errorf("unknown operation %q", op.op)
	}
}

// applyWriteTarget resolves a symlink target so writing through an enabled-link
// updates the available file instead of replacing the link with a regular file.
func (s *server) applyWriteTarget(path applyPath) (string, *applyHTTPError) {
	confDir := filepath.Clean(s.nginx.confDir())
	target := path.abs
	for depth := 0; depth < 16; depth++ {
		info, err := os.Lstat(target)
		if fsIsNotExist(err) {
			return target, nil
		}
		if err != nil {
			return "", applyInternal("cannot inspect {0}: {1}", target, err.Error())
		}
		if info.Mode()&os.ModeSymlink == 0 {
			return target, nil
		}
		link, err := os.Readlink(target)
		if err != nil {
			return "", applyInternal("cannot read symlink {0}: {1}", target, err.Error())
		}
		next := link
		if !filepath.IsAbs(next) {
			next = filepath.Join(filepath.Dir(target), next)
		}
		next = filepath.Clean(next)
		if !isUnderDirectory(next, confDir) {
			return "", applyForbidden("symlink target escapes the nginx conf dir: {0}", path.dir+"/"+path.name)
		}
		target = next
	}
	return "", applyInternal("too many levels of symbolic links: {0}", path.dir+"/"+path.name)
}

// sameSymlinkTarget reports whether two link targets point at the same path
// once resolved relative to the link.
func sameSymlinkTarget(linkPath, first, second string) bool {
	return fsHostSameSymlinkTarget(linkPath, first, second)
}

func snapshotApplyPaths(paths []string) []applySnapshot {
	seen := make(map[string]struct{}, len(paths))
	snapshots := make([]applySnapshot, 0, len(paths))
	for _, path := range paths {
		cleaned := filepath.Clean(path)
		key := fsHostPathKey(cleaned)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		snapshots = append(snapshots, snapshotApplyPath(cleaned))
	}
	return snapshots
}

func snapshotApplyPath(path string) applySnapshot {
	snapshot := applySnapshot{path: path, kind: "missing"}
	info, err := os.Lstat(path)
	if err != nil {
		return snapshot
	}
	switch {
	case info.Mode()&os.ModeSymlink != 0:
		link, readErr := os.Readlink(path)
		if readErr == nil {
			snapshot.kind = "symlink"
			snapshot.link = link
		}
	case info.Mode().IsRegular():
		content, readErr := os.ReadFile(path)
		if readErr == nil {
			snapshot.kind = "file"
			snapshot.content = content
			snapshot.mode = info.Mode().Perm()
		}
	default:
		snapshot.kind = "other"
	}
	return snapshot
}

// restoreApplySnapshots puts every affected path back. It restores in reverse
// order so a rename (from then to) is undone target-first.
func restoreApplySnapshots(snapshots []applySnapshot) error {
	var errs []string
	for index := len(snapshots) - 1; index >= 0; index-- {
		snapshot := snapshots[index]
		switch snapshot.kind {
		case "missing":
			if err := os.Remove(snapshot.path); err != nil && !fsIsNotExist(err) {
				errs = append(errs, err.Error())
			}
		case "file":
			if err := writeFileAtomic(snapshot.path, snapshot.content, snapshot.mode); err != nil {
				errs = append(errs, err.Error())
			}
		case "symlink":
			_ = os.Remove(snapshot.path)
			if err := os.MkdirAll(filepath.Dir(snapshot.path), 0o755); err == nil {
				if err := fsCreateSymlink(snapshot.link, snapshot.path); err != nil {
					errs = append(errs, err.Error())
				}
			} else {
				errs = append(errs, err.Error())
			}
		}
	}
	if len(errs) > 0 {
		return errors.New(strings.Join(errs, "; "))
	}
	return nil
}

func sha256Hex(content []byte) string {
	sum := sha256.Sum256(content)
	return hex.EncodeToString(sum[:])
}

func isSHA256Hex(value string) bool {
	if len(value) != sha256.Size*2 {
		return false
	}
	for _, char := range value {
		if (char < '0' || char > '9') && (char < 'a' || char > 'f') {
			return false
		}
	}
	return true
}
