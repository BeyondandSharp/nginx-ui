package main

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/0xJacky/Nginx-UI/internal/backup/filetree"
)

const (
	// maxRestoreBodyBytes bounds the JSON body of one restore request. Base64
	// inflates the archive by 4/3, so 128 MiB carries an archive of about
	// 96 MiB.
	maxRestoreBodyBytes = 128 << 20
	// maxRestoreUncompressedBytes bounds the total uncompressed size declared
	// by the archive entries. It is a zip-bomb guard checked before anything
	// is written to disk.
	maxRestoreUncompressedBytes = 1 << 30
	// maxRestoreEntries bounds the number of archive entries, also before
	// extraction.
	maxRestoreEntries = 100000
)

// restoreRequest is the wire body of POST /api/agent/restore. The archive is
// the plain nginx.zip of a backup: the whole nginx configuration directory,
// including certificates.
type restoreRequest struct {
	NginxZip string   `json:"nginx_zip"`
	Apply    string   `json:"apply"`
	Exclude  []string `json:"exclude"`
}

// restoreResponse mirrors the contract: test and reload reuse the apply
// result shape and are omitted when the mode does not run them.
type restoreResponse struct {
	Restored bool                `json:"restored"`
	ConfDir  string              `json:"conf_dir"`
	Excluded []string            `json:"excluded"`
	Test     *applyControlResult `json:"test,omitempty"`
	Reload   *applyControlResult `json:"reload,omitempty"`
}

// handleRestore replaces the whole nginx configuration directory with the
// contents of a base64-encoded zip archive. The old tree stays in a rollback
// snapshot until nginx accepts the new one, and /etc/nginx-ui is never
// touched.
//
// See design/CONTRACT.md §3.4.
func (s *server) handleRestore(w http.ResponseWriter, r *http.Request) {
	request, herr := decodeRestoreRequest(w, r)
	if herr != nil {
		writeApplyHTTPError(w, herr)
		return
	}

	// The restore shares the write lock with files/apply: both replace files
	// nginx is serving, so they must never interleave.
	if !s.acquireApplyLock(s.applyLockWait()) {
		w.Header().Set("Retry-After", "1")
		writeJSON(w, http.StatusServiceUnavailable, apiError("files", 50300, "another apply is running"))
		return
	}
	defer s.applyMu.Unlock()

	response, herr := s.restoreNginxTree(request)
	if herr != nil {
		writeApplyHTTPError(w, herr)
		return
	}
	writeJSON(w, http.StatusOK, response)
}

func decodeRestoreRequest(w http.ResponseWriter, r *http.Request) (*restoreRequest, *applyHTTPError) {
	body := http.MaxBytesReader(w, r.Body, maxRestoreBodyBytes)
	var request restoreRequest
	if err := json.NewDecoder(body).Decode(&request); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return nil, applyTooLarge("restore request body is too large: limit is {0} bytes",
				strconv.Itoa(maxRestoreBodyBytes))
		}
		return nil, applyBadRequest("invalid restore request body")
	}
	if strings.TrimSpace(request.NginxZip) == "" {
		return nil, applyBadRequest("nginx_zip is required")
	}
	switch request.Apply {
	case "":
		request.Apply = applyModeReload
	case applyModeReload, applyModeTest, applyModeNone:
	default:
		return nil, applyBadRequest("invalid apply mode: {0}", request.Apply)
	}
	excludes, herr := normalizeRestoreExcludes(request.Exclude)
	if herr != nil {
		return nil, herr
	}
	request.Exclude = excludes
	return &request, nil
}

// normalizeRestoreExcludes validates the exclude list and returns the
// normalised names. The names are archive-relative, '/'-separated paths that
// are compared exactly to the normalised archive entries.
func normalizeRestoreExcludes(raw []string) ([]string, *applyHTTPError) {
	if len(raw) == 0 {
		return nil, nil
	}
	excludes := make([]string, 0, len(raw))
	seen := make(map[string]struct{}, len(raw))
	for _, value := range raw {
		if value == "" || !utf8.ValidString(value) || strings.ContainsRune(value, 0) {
			return nil, applyBadRequest("invalid exclude path: {0}", value)
		}
		if strings.Contains(value, "\\") {
			return nil, applyBadRequest("exclude paths must use '/' as the separator: {0}", value)
		}
		if path.IsAbs(value) || hasDriveLetterPrefix(value) {
			return nil, applyBadRequest("exclude paths must be relative: {0}", value)
		}
		for _, segment := range strings.Split(value, "/") {
			if segment == "" || segment == "." || segment == ".." {
				return nil, applyBadRequest("exclude path contains an invalid segment: {0}", value)
			}
		}
		cleaned := path.Clean(value)
		if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") {
			return nil, applyBadRequest("exclude path escapes the archive root: {0}", value)
		}
		if _, ok := seen[cleaned]; ok {
			continue
		}
		seen[cleaned] = struct{}{}
		excludes = append(excludes, cleaned)
	}
	return excludes, nil
}

// hasDriveLetterPrefix rejects Windows volume prefixes such as "C:/nginx.conf";
// the archive itself only accepts '/'-separated relative paths.
func hasDriveLetterPrefix(value string) bool {
	return len(value) >= 2 &&
		((value[0] >= 'A' && value[0] <= 'Z') || (value[0] >= 'a' && value[0] <= 'z')) &&
		value[1] == ':'
}

// writeRestoreZip decodes the base64 payload into a temporary file. The
// decoded archive is streamed to disk, so it never exists in memory in full.
func writeRestoreZip(payload string) (string, *applyHTTPError) {
	file, err := os.CreateTemp("", "nginx-ui-agent-restore-*.zip")
	if err != nil {
		return "", applyInternal("create restore zip: {0}", err.Error())
	}
	zipPath := file.Name()

	decoder := base64.NewDecoder(base64.StdEncoding, strings.NewReader(payload))
	_, copyErr := io.Copy(file, decoder)
	closeErr := file.Close()
	if copyErr != nil {
		_ = os.Remove(zipPath)
		return "", applyBadRequest("nginx_zip is not valid base64: {0}", copyErr.Error())
	}
	if closeErr != nil {
		_ = os.Remove(zipPath)
		return "", applyInternal("write restore zip: {0}", closeErr.Error())
	}
	return zipPath, nil
}

// restoreNginxTree stages, extracts, replaces, validates and (optionally)
// reloads nginx. The caller holds applyMu.
func (s *server) restoreNginxTree(request *restoreRequest) (*restoreResponse, *applyHTTPError) {
	confDir := filepath.Clean(s.nginx.confDir())
	if isRestoreRootPath(confDir) {
		return nil, applyInternal("invalid nginx conf dir: {0}", confDir)
	}
	// On Windows `nginx -V` reports a relative conf-path, which nginx resolves
	// from its prefix (the directory that holds nginx.exe when --prefix is
	// empty). Resolving it before the second check also catches a relative path
	// such as ".." that lands on a root.
	confDir = filepath.Clean(resolveNginxPath(s.nginx.prefix(), confDir))
	if isRestoreRootPath(confDir) {
		return nil, applyInternal("invalid nginx conf dir: {0}", confDir)
	}

	zipPath, herr := writeRestoreZip(request.NginxZip)
	if herr != nil {
		return nil, herr
	}
	defer func() { _ = os.Remove(zipPath) }()

	// Stage next to the destination so the final replacement is a rename on
	// the same filesystem, and never inside confDir or /etc/nginx-ui.
	stageRoot, err := os.MkdirTemp(filepath.Dir(confDir), ".nginx-ui-nginx-restore-*")
	if err != nil {
		return nil, applyInternal("create restore staging directory: {0}", err.Error())
	}
	defer func() { _ = os.RemoveAll(stageRoot) }()
	candidate := filepath.Join(stageRoot, "candidate")

	policy := filetree.Policy{
		AbsoluteSymlinkRewriteRoot: confDir,
		MaxTotalUncompressedBytes:  maxRestoreUncompressedBytes,
		MaxEntries:                 maxRestoreEntries,
		Exclude:                    request.Exclude,
	}
	if modulesRoot := s.nginx.modulesPath(); modulesRoot != "" {
		policy.AllowedAbsoluteLinkRoots = []string{modulesRoot}
	}
	report, err := filetree.ExtractZipWithReport(zipPath, candidate, policy)
	if err != nil {
		return nil, restoreArchiveError(err)
	}

	change, err := filetree.ApplyDirectoryWithRollback(candidate, confDir)
	if err != nil {
		return nil, applyInternal("replace nginx configuration: {0}", err.Error())
	}

	response := &restoreResponse{
		Restored: true,
		ConfDir:  confDir,
		Excluded: append([]string{}, report.Excluded...),
	}

	if request.Apply == applyModeNone {
		return response, commitRestoreChange(change)
	}

	testOutput, testErr := s.nginx.test()
	testMessage := controlMessage(testOutput, testErr)
	if controlFailed(testOutput, testErr) {
		if rollbackErr := change.Rollback(); rollbackErr != nil {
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

	if request.Apply != applyModeReload {
		return response, commitRestoreChange(change)
	}

	reloadOutput, reloadErr := s.nginx.reload()
	reloadMessage := controlMessage(reloadOutput, reloadErr)
	if !controlFailed(reloadOutput, reloadErr) {
		reloadLevel := logLevelOf(reloadMessage)
		if reloadLevel == levelUnknown {
			reloadLevel = levelInfo
		}
		response.Reload = &applyControlResult{Message: reloadMessage, Level: reloadLevel}
		return response, commitRestoreChange(change)
	}

	rollbackErr := change.Rollback()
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

// commitRestoreChange discards the rollback snapshot. A failure is reported
// because the old tree is then still on disk.
func commitRestoreChange(change filetree.AppliedChange) *applyHTTPError {
	if err := change.Commit(); err != nil {
		return applyInternal("restore applied but the rollback snapshot could not be removed: {0}", err.Error())
	}
	return nil
}

// restoreArchiveError maps archive failures to the contract statuses: 413 for
// the bomb guards, 400 for an invalid archive and 500 for anything else.
func restoreArchiveError(err error) *applyHTTPError {
	switch {
	case errors.Is(err, filetree.ErrArchiveTooLarge):
		return applyTooLarge("archive expands to more than {0} bytes",
			strconv.FormatUint(maxRestoreUncompressedBytes, 10))
	case errors.Is(err, filetree.ErrArchiveTooManyEntries):
		return applyTooLarge("archive has more than {0} entries", strconv.Itoa(maxRestoreEntries))
	}
	var invalid *filetree.InvalidArchiveError
	if errors.As(err, &invalid) {
		return applyBadRequest("invalid nginx archive: {0}", err.Error())
	}
	return applyInternal("extract nginx archive: {0}", err.Error())
}
