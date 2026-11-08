package config

import (
	stdjson "encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/0xJacky/Nginx-UI/internal/config"
	"github.com/0xJacky/Nginx-UI/internal/middleware"
	"github.com/0xJacky/Nginx-UI/internal/moduleio"
	"github.com/0xJacky/Nginx-UI/internal/nginx"
	"github.com/0xJacky/Nginx-UI/internal/nodecontext"
	"github.com/0xJacky/Nginx-UI/internal/nodeexec"
	"github.com/0xJacky/Nginx-UI/internal/nodescope"
	"github.com/0xJacky/Nginx-UI/internal/site"
	"github.com/0xJacky/Nginx-UI/internal/stream"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/query"
	"github.com/gin-gonic/gin"
	"github.com/uozi-tech/cosy"
	"gorm.io/gen/field"
)

type EditConfigJson struct {
	Content string `json:"content" binding:"required"`
}

func EditConfig(c *gin.Context) {
	var json struct {
		Content       string   `json:"content"`
		Path          string   `json:"path"`
		SyncOverwrite bool     `json:"sync_overwrite"`
		SyncNodeIds   []uint64 `json:"sync_node_ids"`
	}
	if !cosy.BindAndValid(c, &json) {
		return
	}

	absPath, err := config.ResolveAbsoluteOrRelativeConfPath(json.Path)
	if err != nil {
		cosy.ErrHandler(c, err)
		return
	}

	exists, err := nginx.Exists(absPath)
	if err != nil {
		cosy.ErrHandler(c, err)
		return
	}
	if !exists {
		c.JSON(http.StatusNotFound, gin.H{
			"message": "file not found",
		})
		return
	}

	if rejectManagedSiteFile(c, absPath) {
		return
	}

	content := json.Content
	err = config.ValidateConfigFile(absPath, content)
	if err != nil {
		cosy.ErrHandler(c, err)
		return
	}

	// The generic Configs page also edits site and stream files. On a runtime
	// node page those files must go through the deployment path, otherwise the
	// controller would try to test them against its own (absent) Nginx.
	if _, runtime := nodescope.RuntimeNodeID(c); runtime {
		var siteModel model.Site
		if findErr := model.UseDB().Where("path = ?", absPath).First(&siteModel).Error; findErr == nil {
			if err = site.Save(c.Request.Context(), filepath.Base(absPath), content, true, siteModel.NamespaceID, siteModel.SyncNodeIDs, model.PostSyncActionReloadNginx); err != nil {
				cosy.ErrHandler(c, err)
				return
			}
			c.JSON(http.StatusOK, config.Config{
				Name:        filepath.Base(absPath),
				Content:     content,
				FilePath:    absPath,
				ModifiedAt:  time.Now(),
				Dir:         filepath.Dir(absPath),
				SyncNodeIds: siteModel.SyncNodeIDs,
			})
			return
		}

		var streamModel model.Stream
		if findErr := model.UseDB().Where("path = ?", absPath).First(&streamModel).Error; findErr == nil {
			if err = stream.Save(c.Request.Context(), filepath.Base(absPath), content, true, streamModel.SyncNodeIDs, model.PostSyncActionReloadNginx); err != nil {
				cosy.ErrHandler(c, err)
				return
			}
			c.JSON(http.StatusOK, config.Config{
				Name:        filepath.Base(absPath),
				Content:     content,
				FilePath:    absPath,
				Dir:         filepath.Dir(absPath),
				ModifiedAt:  time.Now(),
				SyncNodeIds: streamModel.SyncNodeIDs,
			})
			return
		}

		// Shared configuration files (conf.d, snippets, ...) have no site or
		// stream record. Write the controller's source of truth, then push the
		// same file through the agent's allowlisted apply endpoint.
		target, targetErr := nodecontext.Target(c)
		if targetErr != nil {
			cosy.ErrHandler(c, targetErr)
			return
		}
		confDir := nginx.GetConfPath()
		rel, relErr := filepath.Rel(confDir, absPath)
		if relErr != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			cosy.ErrHandler(c, cosy.WrapErrorWithParams(config.ErrPathIsNotUnderTheNginxConfDir, absPath, confDir))
			return
		}
		baseDir := filepath.ToSlash(filepath.Dir(rel))
		if baseDir == "." {
			baseDir = ""
		}
		oldContent, readErr := os.ReadFile(absPath)
		if err = config.CheckAndCreateHistory(absPath, content); err != nil {
			cosy.ErrHandler(c, err)
			return
		}
		wrote := false
		if raw, applyErr := moduleio.Apply(c.Request.Context(), agentapi.ApplyRequest{Ops: []agentapi.FileOp{{Type: agentapi.OpWrite, Path: absPath, Content: content, Mode: "0644"}}}); applyErr == nil {
			var moduleResult struct {
				OK bool `json:"ok"`
			}
			if stdjson.Unmarshal(raw, &moduleResult) == nil && moduleResult.OK {
				wrote = true
			}
		}
		if !wrote {
			if err = os.WriteFile(absPath, []byte(content), 0644); err != nil {
				cosy.ErrHandler(c, err)
				return
			}
		}
		if _, pushErr := target.PushConfigFiles(c.Request.Context(), []nodeexec.ConfigFile{{
			BaseDir: baseDir,
			Name:    filepath.Base(absPath),
			Content: content,
		}}, true); pushErr != nil {
			if readErr == nil {
				_ = os.WriteFile(absPath, oldContent, 0644)
			}
			cosy.ErrHandler(c, pushErr)
			return
		}
		c.JSON(http.StatusOK, config.Config{
			Name:       filepath.Base(absPath),
			Content:    content,
			FilePath:   absPath,
			ModifiedAt: time.Now(),
			Dir:        filepath.Dir(absPath),
		})
		return
	}

	q := query.Config
	cfg, err := q.Assign(field.Attrs(&model.Config{
		Filepath: absPath,
		Name:     filepath.Base(absPath),
	})).Where(q.Filepath.Eq(absPath)).FirstOrCreate()
	if err != nil {
		return
	}

	// Update database record
	_, err = q.Where(q.Filepath.Eq(absPath)).
		Select(q.SyncNodeIds, q.SyncOverwrite).
		Updates(&model.Config{
			SyncNodeIds:   json.SyncNodeIds,
			SyncOverwrite: json.SyncOverwrite,
		})
	if err != nil {
		return
	}

	cfg.SyncNodeIds = json.SyncNodeIds
	cfg.SyncOverwrite = json.SyncOverwrite

	err = config.Save(c.Request.Context(), absPath, content, cfg, middleware.CurrentUser(c).Name)
	if err != nil {
		cosy.ErrHandler(c, err)
		return
	}

	c.JSON(http.StatusOK, config.Config{
		Name:          filepath.Base(absPath),
		Content:       content,
		FilePath:      absPath,
		ModifiedAt:    time.Now(),
		Dir:           filepath.Dir(absPath),
		SyncNodeIds:   cfg.SyncNodeIds,
		SyncOverwrite: cfg.SyncOverwrite,
	})
}
