package agentnode

import (
	"archive/zip"
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
)

// restorePath is the agent endpoint that replaces the complete nginx
// configuration directory with the archive of a backup.
const restorePath = "/api/agent/restore"

// restoreApplyModeReload makes the agent validate and reload nginx after the
// replacement. The restore-to-node flow always wants a working node, so it
// never asks for a test-only or no-op apply.
const restoreApplyModeReload = "reload"

// maxRestoreRequestBodyBytes mirrors the signed body limit of
// internal/nodeauth and the agent's own request limit. A larger body is
// rejected before anything reaches the node, so the operator gets a clear
// message instead of an unknown outcome.
const maxRestoreRequestBodyBytes int64 = 128 << 20

// RestoreResult is the answer of POST /api/agent/restore. Excluded lists the
// archive entries the agent dropped, such as the controller's reverse proxy
// configuration. Test and Reload are omitted when the agent did not run them.
type RestoreResult struct {
	Restored bool           `json:"restored"`
	ConfDir  string         `json:"conf_dir"`
	Excluded []string       `json:"excluded"`
	Test     *CommandResult `json:"test,omitempty"`
	Reload   *CommandResult `json:"reload,omitempty"`
}

// RestoreNginx replaces the whole nginx configuration directory of the node
// with the plain nginx.zip of a backup. The archive is applied as a whole and
// validated with nginx -t before the agent reloads; a failure is rolled back on
// the node. exclude lists archive-relative entries to drop before extraction.
//
// The node must report agentproto.CapRestore; the caller checks that before
// calling. Nothing about the node credential reaches the returned error.
func (c *Client) RestoreNginx(ctx context.Context, zipPath string, exclude []string) (*RestoreResult, error) {
	if c == nil || c.node == nil {
		return nil, &Error{Status: http.StatusBadGateway, Message: "the agent node is not available"}
	}

	// nginx for Windows includes sites-enabled/*.conf and streams-enabled/*.conf,
	// so an archive whose enabled links are extensionless must be rewritten
	// before the node receives it. Every other OS, and an unknown one, gets the
	// archive byte-for-byte as before.
	if nodeOperatingSystem(ctx, c.node) == nodeOSWindows {
		rewrittenPath, err := rewriteRestoreArchiveForWindows(zipPath)
		if err != nil {
			return nil, err
		}
		defer func() { _ = os.Remove(rewrittenPath) }()
		zipPath = rewrittenPath
	}

	bodyPath, bodySize, err := writeRestoreRequestBody(zipPath, exclude)
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.Remove(bodyPath) }()
	if bodySize > maxRestoreRequestBodyBytes {
		return nil, &Error{
			Status:  http.StatusRequestEntityTooLarge,
			Message: fmt.Sprintf("agent node %s cannot accept an nginx archive this large", nodeLabel(c.node)),
		}
	}

	body, err := os.Open(bodyPath)
	if err != nil {
		return nil, fmt.Errorf("open the agent restore request: %w", err)
	}
	defer func() { _ = body.Close() }()

	var response RestoreResult
	if err := c.do(ctx, http.MethodPost, restorePath, nil, body, bodySize, &response); err != nil {
		return nil, err
	}
	if response.Excluded == nil {
		response.Excluded = []string{}
	}
	return &response, nil
}

// restoreEnabledDirs are the archive directories whose direct children are
// enabled links nginx includes. Windows needs a .conf suffix on them.
var restoreEnabledDirs = [...]string{agentSitesEnabledDir + "/", "streams-enabled/"}

// rewriteRestoreArchiveForWindows writes a copy of the nginx archive in which
// every non-directory entry directly under sites-enabled/ or streams-enabled/
// ends in .conf, the names nginx for Windows includes. Entry contents, modes
// and timestamps are preserved, so a symlink keeps pointing at
// ../sites-available/<name>. When both <name> and <name>.conf exist in the
// archive, the .conf entry is kept and the extensionless one is dropped.
// Everything else is copied unchanged. The caller must remove the returned
// temporary file.
func rewriteRestoreArchiveForWindows(zipPath string) (string, error) {
	reader, err := zip.OpenReader(zipPath)
	if err != nil {
		return "", fmt.Errorf("open the nginx archive: %w", err)
	}
	defer func() { _ = reader.Close() }()

	present := make(map[string]struct{}, len(reader.File))
	for _, file := range reader.File {
		present[file.Name] = struct{}{}
	}

	temporary, err := os.CreateTemp("", "nginx-ui-agent-restore-windows-*.zip")
	if err != nil {
		return "", fmt.Errorf("create the rewritten nginx archive: %w", err)
	}
	path := temporary.Name()
	discard := func(cause error) (string, error) {
		_ = temporary.Close()
		_ = os.Remove(path)
		return "", cause
	}

	writer := zip.NewWriter(temporary)
	for _, file := range reader.File {
		name, keep := windowsRestoreEntryName(file, present)
		if !keep {
			continue
		}
		if name == file.Name {
			if err := writer.Copy(file); err != nil {
				_ = writer.Close()
				return discard(fmt.Errorf("copy archive entry %s: %w", file.Name, err))
			}
			continue
		}
		if err := copyRenamedZipEntry(writer, file, name); err != nil {
			_ = writer.Close()
			return discard(err)
		}
	}
	if err := writer.Close(); err != nil {
		return discard(fmt.Errorf("finish the rewritten nginx archive: %w", err))
	}
	if err := temporary.Sync(); err != nil {
		return discard(fmt.Errorf("sync the rewritten nginx archive: %w", err))
	}
	if err := temporary.Close(); err != nil {
		_ = os.Remove(path)
		return "", fmt.Errorf("close the rewritten nginx archive: %w", err)
	}
	return path, nil
}

// windowsRestoreEntryName returns the archive name under which file is written
// in the rewritten archive and whether it is kept at all.
func windowsRestoreEntryName(file *zip.File, present map[string]struct{}) (string, bool) {
	if !isEnabledLinkZipEntry(file) || strings.HasSuffix(file.Name, agentEnabledLinkSuffix) {
		return file.Name, true
	}
	renamed := file.Name + agentEnabledLinkSuffix
	if _, exists := present[renamed]; exists {
		return "", false
	}
	return renamed, true
}

// isEnabledLinkZipEntry reports whether file is a non-directory archive entry
// directly under sites-enabled/ or streams-enabled/.
func isEnabledLinkZipEntry(file *zip.File) bool {
	if strings.HasSuffix(file.Name, "/") || file.FileInfo().IsDir() {
		return false
	}
	for _, dir := range restoreEnabledDirs {
		rest, ok := strings.CutPrefix(file.Name, dir)
		if !ok || rest == "" || strings.Contains(rest, "/") {
			continue
		}
		return true
	}
	return false
}

// copyRenamedZipEntry copies one archive entry under a new name, preserving
// its raw compressed data and header metadata such as mode and timestamps.
func copyRenamedZipEntry(writer *zip.Writer, file *zip.File, name string) error {
	source, err := file.OpenRaw()
	if err != nil {
		return fmt.Errorf("read archive entry %s: %w", file.Name, err)
	}
	header := file.FileHeader
	header.Name = name
	target, err := writer.CreateRaw(&header)
	if err != nil {
		return fmt.Errorf("write archive entry %s: %w", file.Name, err)
	}
	if _, err := io.Copy(target, source); err != nil {
		return fmt.Errorf("copy archive entry %s: %w", file.Name, err)
	}
	return nil
}

// writeRestoreRequestBody streams the JSON body of a restore request into a
// temporary file. The archive is base64 encoded straight from disk, so a body
// that approaches the agent's request limit never exists in memory as a whole.
// The returned path belongs to the caller, which must remove it.
func writeRestoreRequestBody(zipPath string, exclude []string) (string, int64, error) {
	source, err := os.Open(zipPath)
	if err != nil {
		return "", 0, fmt.Errorf("open the nginx archive: %w", err)
	}
	defer func() { _ = source.Close() }()

	if exclude == nil {
		exclude = []string{}
	}
	encodedExclude, err := json.Marshal(exclude)
	if err != nil {
		return "", 0, fmt.Errorf("encode the restore exclusions: %w", err)
	}

	temporary, err := os.CreateTemp("", "nginx-ui-agent-restore-body-*.json")
	if err != nil {
		return "", 0, fmt.Errorf("create the agent restore request: %w", err)
	}
	path := temporary.Name()
	discard := func(cause error) (string, int64, error) {
		_ = temporary.Close()
		_ = os.Remove(path)
		return "", 0, cause
	}

	writer := bufio.NewWriterSize(temporary, 1<<20)
	if _, err := writer.WriteString(`{"nginx_zip":"`); err != nil {
		return discard(fmt.Errorf("write the agent restore request: %w", err))
	}
	encoder := base64.NewEncoder(base64.StdEncoding, writer)
	if _, err := io.Copy(encoder, source); err != nil {
		_ = encoder.Close()
		return discard(fmt.Errorf("encode the nginx archive: %w", err))
	}
	if err := encoder.Close(); err != nil {
		return discard(fmt.Errorf("encode the nginx archive: %w", err))
	}
	if _, err := writer.WriteString(`","apply":"` + restoreApplyModeReload + `","exclude":`); err != nil {
		return discard(fmt.Errorf("write the agent restore request: %w", err))
	}
	if _, err := writer.Write(encodedExclude); err != nil {
		return discard(fmt.Errorf("write the agent restore request: %w", err))
	}
	if _, err := writer.WriteString(`}`); err != nil {
		return discard(fmt.Errorf("write the agent restore request: %w", err))
	}
	if err := writer.Flush(); err != nil {
		return discard(fmt.Errorf("write the agent restore request: %w", err))
	}
	if err := temporary.Sync(); err != nil {
		return discard(fmt.Errorf("sync the agent restore request: %w", err))
	}
	info, err := temporary.Stat()
	if err != nil {
		return discard(fmt.Errorf("stat the agent restore request: %w", err))
	}
	if err := temporary.Close(); err != nil {
		_ = os.Remove(path)
		return "", 0, fmt.Errorf("close the agent restore request: %w", err)
	}
	return path, info.Size(), nil
}
