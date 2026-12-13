package backup

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/agentnode"
	"github.com/0xJacky/Nginx-UI/internal/agentproto"
	internalbackup "github.com/0xJacky/Nginx-UI/internal/backup"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/query"
	"github.com/gin-gonic/gin"
	"github.com/uozi-tech/cosy"
	"gorm.io/gorm"
)

const (
	// restoreNodeConcurrency bounds how many nodes receive a backup at once.
	restoreNodeConcurrency = 4
	// restoreNodeTimeout bounds one node: receiving the archive, replacing the
	// tree, nginx -t and the reload.
	restoreNodeTimeout = 5 * time.Minute
	// restoreNodeExclude drops the controller's own reverse proxy entry on the
	// node. A backup always contains it, but an agent must not start answering
	// on 80/443 with the controller configuration.
	restoreNodeExclude = "conf.d/nginx-ui.conf"
)

// RestoreNodeResult is the outcome of pushing a backup to one node.
type RestoreNodeResult struct {
	NodeID   uint64                   `json:"node_id"`
	Name     string                   `json:"name"`
	Success  bool                     `json:"success"`
	ConfDir  string                   `json:"conf_dir,omitempty"`
	Excluded []string                 `json:"excluded"`
	Test     *agentnode.CommandResult `json:"test,omitempty"`
	Reload   *agentnode.CommandResult `json:"reload,omitempty"`
	Error    string                   `json:"error"`
}

// RestoreNodeResponse is the answer of POST /api/backup/restore_node.
type RestoreNodeResponse struct {
	TrustLevel internalbackup.ManifestTrust `json:"trust_level"`
	// Import is null when the request did not import the backup database.
	Import *internalbackup.ImportResult `json:"import"`
	// Nodes is empty when the request did not push to any node.
	Nodes []RestoreNodeResult `json:"nodes"`
}

// RestoreToNode imports the nginx-ui data of an uploaded backup into this
// controller and pushes its nginx tree to standalone agent nodes. It applies
// nothing locally: unlike /restore, the controller's own nginx configuration
// and app.ini stay untouched.
//
// The import runs first. Its failure aborts the whole request before a node is
// contacted, because a backup that cannot be imported must not be spread over
// the cluster. Node pushes are independent: one failing node is reported in its
// own result and never aborts the others.
func RestoreToNode(c *gin.Context) {
	restoreNginx := c.PostForm("restore_nginx") == "true"
	importNginxUI := c.PostForm("import_nginx_ui") == "true"
	if !restoreNginx && !importNginxUI {
		c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{
			"message": "at least one of restore_nginx and import_nginx_ui must be true",
		})
		return
	}

	var nodeIDs []uint64
	if restoreNginx {
		// node_ids is only meaningful when the backup is pushed. A request
		// that only imports the controller keeps the /restore form shape.
		ids, err := parseRestoreNodeIDs(c.PostForm("node_ids"))
		if err != nil {
			c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"message": err.Error()})
			return
		}
		if len(ids) == 0 {
			c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{
				"message": "node_ids must name at least one node when restore_nginx is true",
			})
			return
		}
		nodeIDs = ids
	}

	key, iv, ok := restoreKeyAndIV(c)
	if !ok {
		return
	}

	backupFile, err := c.FormFile("backup_file")
	if err != nil {
		cosy.ErrHandler(c, cosy.WrapErrorWithParams(internalbackup.ErrBackupFileNotFound, err.Error()))
		return
	}

	tempDir, err := os.MkdirTemp("", "nginx-ui-restore-node-upload-*")
	if err != nil {
		cosy.ErrHandler(c, cosy.WrapErrorWithParams(internalbackup.ErrCreateTempDir, err.Error()))
		return
	}
	defer func() { _ = os.RemoveAll(tempDir) }()

	backupPath := uploadedBackupPath(tempDir)
	if err := c.SaveUploadedFile(backupFile, backupPath); err != nil {
		cosy.ErrHandler(c, cosy.WrapErrorWithParams(internalbackup.ErrCreateBackupFile, err.Error()))
		return
	}

	workDir, err := os.MkdirTemp("", "nginx-ui-restore-node-open-*")
	if err != nil {
		cosy.ErrHandler(c, cosy.WrapErrorWithParams(internalbackup.ErrCreateRestoreDir, err.Error()))
		return
	}
	opened, err := internalbackup.OpenBackup(backupPath, key, iv, workDir)
	if err != nil {
		cosy.ErrHandler(c, err)
		return
	}
	defer opened.Cleanup()

	response := RestoreNodeResponse{
		TrustLevel: opened.TrustLevel,
		Nodes:      make([]RestoreNodeResult, 0),
	}

	if importNginxUI {
		result, err := internalbackup.Import(internalbackup.ImportOptions{
			DatabasePath: opened.DatabasePath,
			NginxDir:     opened.NginxDir,
		})
		if err != nil {
			cosy.ErrHandler(c, err)
			return
		}
		normalized := normalizeImportResult(result)
		response.Import = &normalized
	}

	if restoreNginx {
		response.Nodes = restoreBackupToNodes(c, nodeIDs, opened.NginxZip)
	}

	c.JSON(http.StatusOK, response)
}

// restoreKeyAndIV parses the base64 key:iv security token of the uploaded
// backup. The token is never logged and never echoed in an answer.
func restoreKeyAndIV(c *gin.Context) (key, iv []byte, ok bool) {
	securityToken := c.PostForm("security_token")
	if securityToken == "" {
		cosy.ErrHandler(c, internalbackup.ErrInvalidSecurityToken)
		return nil, nil, false
	}
	parts := strings.Split(securityToken, ":")
	if len(parts) != 2 {
		cosy.ErrHandler(c, internalbackup.ErrInvalidSecurityToken)
		return nil, nil, false
	}
	key, err := base64.StdEncoding.DecodeString(parts[0])
	if err != nil {
		cosy.ErrHandler(c, cosy.WrapErrorWithParams(internalbackup.ErrInvalidAESKey, err.Error()))
		return nil, nil, false
	}
	iv, err = base64.StdEncoding.DecodeString(parts[1])
	if err != nil {
		cosy.ErrHandler(c, cosy.WrapErrorWithParams(internalbackup.ErrInvalidAESIV, err.Error()))
		return nil, nil, false
	}
	return key, iv, true
}

// parseRestoreNodeIDs reads the JSON array form field. Duplicate ids are
// dropped while the requested order is kept.
func parseRestoreNodeIDs(raw string) ([]uint64, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	var ids []uint64
	if err := json.Unmarshal([]byte(raw), &ids); err != nil {
		return nil, errors.New("node_ids must be a JSON array of node ids")
	}
	seen := make(map[uint64]struct{}, len(ids))
	unique := make([]uint64, 0, len(ids))
	for _, id := range ids {
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		unique = append(unique, id)
	}
	return unique, nil
}

// restoreNodeTarget is one node that passed the precheck and now receives the
// backup. The result index preserves the order of the requested ids.
type restoreNodeTarget struct {
	index int
	node  *model.Node
}

// restoreBackupToNodes resolves, prechecks and pushes the backup to the
// requested nodes. Every node is classified before any push starts, and a node
// that cannot accept the backup is reported without stopping the others.
func restoreBackupToNodes(c *gin.Context, ids []uint64, nginxZipPath string) []RestoreNodeResult {
	results := make([]RestoreNodeResult, len(ids))
	targets := make([]restoreNodeTarget, 0, len(ids))

	for index, id := range ids {
		result := RestoreNodeResult{NodeID: id, Excluded: []string{}}
		node, err := query.Node.FirstByID(id)
		if err != nil {
			result.Name = fmt.Sprintf("#%d", id)
			if errors.Is(err, gorm.ErrRecordNotFound) {
				result.Error = fmt.Sprintf("node %d was not found", id)
			} else {
				result.Error = fmt.Sprintf("failed to load node %d", id)
			}
			results[index] = result
			continue
		}
		result.Name = node.Name

		info, err := agentnode.InfoFor(c, node)
		if err != nil {
			result.Error = err.Error()
			results[index] = result
			continue
		}
		if !agentnode.IsStandaloneAgent(info) {
			result.Error = "not a standalone agent"
			results[index] = result
			continue
		}
		if !agentproto.Supports(info.Capabilities, agentproto.CapRestore) {
			result.Error = "agent does not support restore"
			results[index] = result
			continue
		}

		results[index] = result
		targets = append(targets, restoreNodeTarget{index: index, node: node})
	}

	semaphore := make(chan struct{}, restoreNodeConcurrency)
	var wait sync.WaitGroup
	for _, target := range targets {
		wait.Add(1)
		semaphore <- struct{}{}
		go func() {
			defer wait.Done()
			defer func() { <-semaphore }()
			results[target.index] = pushRestoreToNode(c.Request.Context(), target.node, nginxZipPath, results[target.index])
		}()
	}
	wait.Wait()
	return results
}

// pushRestoreToNode applies the prepared backup on one node.
func pushRestoreToNode(ctx context.Context, node *model.Node, nginxZipPath string, result RestoreNodeResult) RestoreNodeResult {
	nodeCtx, cancel := context.WithTimeout(ctx, restoreNodeTimeout)
	defer cancel()

	restored, err := agentnode.ClientFor(node).RestoreNginx(nodeCtx, nginxZipPath, []string{restoreNodeExclude})
	if err != nil {
		result.Error = restoreNodeErrorMessage(err)
		return result
	}
	result.Success = true
	result.ConfDir = restored.ConfDir
	result.Excluded = restored.Excluded
	if result.Excluded == nil {
		result.Excluded = []string{}
	}
	result.Test = restored.Test
	result.Reload = restored.Reload
	return result
}

// restoreNodeErrorMessage turns a failed agent call into the sentence shown
// next to the node. A nginx test failure already carries the nginx output in
// the agent message, and a busy agent gets a short reason instead of its
// internal apply message. The agent client never puts a credential in these
// messages.
func restoreNodeErrorMessage(err error) string {
	var agentErr *agentnode.Error
	if errors.As(err, &agentErr) {
		if agentErr.Status == http.StatusServiceUnavailable {
			return "node is busy"
		}
		if agentErr.Message != "" {
			return agentErr.Message
		}
	}
	if err == nil {
		return ""
	}
	return err.Error()
}

// normalizeImportResult makes every array of an import result non-nil: the
// frontend types declare them as arrays, and a nil Go slice would serialize as
// null.
func normalizeImportResult(result internalbackup.ImportResult) internalbackup.ImportResult {
	if result.Tables == nil {
		result.Tables = []internalbackup.ImportTableResult{}
	}
	for index := range result.Tables {
		if result.Tables[index].Notes == nil {
			result.Tables[index].Notes = []string{}
		}
	}
	if result.ClearedColumns == nil {
		result.ClearedColumns = []string{}
	}
	if result.CertFiles.Copied == nil {
		result.CertFiles.Copied = []string{}
	}
	if result.CertFiles.Skipped == nil {
		result.CertFiles.Skipped = []string{}
	}
	if result.CertFiles.Failed == nil {
		result.CertFiles.Failed = []string{}
	}
	return result
}
