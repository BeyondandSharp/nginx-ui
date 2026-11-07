package nginx_log

import (
	"errors"
	"io"
	"net/http"

	"github.com/0xJacky/Nginx-UI/internal/agentclient"
	"github.com/0xJacky/Nginx-UI/internal/nginx"
	"github.com/0xJacky/Nginx-UI/internal/nodemodule"
	"github.com/0xJacky/Nginx-UI/internal/translation"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/gin-gonic/gin"
	"github.com/spf13/cast"
	"github.com/uozi-tech/cosy"
	"github.com/uozi-tech/cosy/logger"
)

type logPageResult struct {
	OK         bool   `json:"ok"`
	Error      string `json:"error"`
	Page       int64  `json:"page"`
	TotalPages int64  `json:"total_pages"`
	Size       int64  `json:"size"`
	Content    string `json:"content"`
}

// GetNginxLogPage handles retrieving a page of log content from a log file.
func GetNginxLogPage(c *gin.Context) {
	page := cast.ToInt64(c.Query("page"))
	if page < 0 {
		page = 0
	}

	var control controlStruct
	if !cosy.BindAndValid(c, &control) {
		return
	}

	node, client, err := nodemodule.Target(c)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
		return
	}
	if response, status, handled := moduleLogPage(c, node, client, control, page); handled {
		c.JSON(status, response)
		return
	}
	serveLocalLogPage(c, control, page)
}

// moduleLogPage serves one page through the nginx-log module. It reports false
// only when a local core can fall back to the in-process reader.
func moduleLogPage(c *gin.Context, node *model.Node, client *agentclient.Client, control controlStruct, page int64) (nginxLogPageResp, int, bool) {
	ctx := c.Request.Context()
	if err := nodemodule.Ensure(ctx, node, client, "log-display"); err != nil {
		if nodemodule.IsRemote(node) {
			return nginxLogPageResp{Error: translation.C(err.Error())}, http.StatusBadGateway, true
		}
		return nginxLogPageResp{}, 0, false
	}

	path := control.Path
	if path == "" {
		var info struct {
			AccessLogPath string `json:"access_log_path"`
			ErrorLogPath  string `json:"error_log_path"`
		}
		if err := nodemodule.RunInto(ctx, node, client, "log-display", "logs.info", nil, &info); err != nil {
			if nodemodule.IsRemote(node) {
				return nginxLogPageResp{Error: translation.C(err.Error())}, http.StatusBadGateway, true
			}
			return nginxLogPageResp{}, 0, false
		}
		if control.Type == "error" {
			path = info.ErrorLogPath
		} else {
			path = info.AccessLogPath
		}
	}

	var result logPageResult
	err := nodemodule.RunInto(ctx, node, client, "log-display", "logs.page",
		map[string]any{"path": path, "page": page, "page_size": PageSize}, &result)
	if err != nil {
		if nodemodule.IsRemote(node) {
			return nginxLogPageResp{Error: translation.C(err.Error())}, http.StatusBadGateway, true
		}
		return nginxLogPageResp{}, 0, false
	}
	if !result.OK {
		switch result.Error {
		case "not_regular_file":
			return nginxLogPageResp{Error: translation.C("Log file %{log_path} is not a regular file. "+
				"If you are using nginx-ui in docker container, please refer to "+
				"https://nginxui.com/zh_CN/guide/config-nginx-log.html for more information.",
				map[string]any{"log_path": path})}, http.StatusInternalServerError, true
		case "path_not_allowed":
			return nginxLogPageResp{Error: translation.C("Log file %{log_path} is not under an allowed log directory.",
				map[string]any{"log_path": path})}, http.StatusInternalServerError, true
		default:
			return nginxLogPageResp{Error: translation.C(result.Error)}, http.StatusInternalServerError, true
		}
	}
	return nginxLogPageResp{Page: result.Page, Content: result.Content}, http.StatusOK, true
}

// serveLocalLogPage is the in-process reader used when the module artifact is
// not available.
func serveLocalLogPage(c *gin.Context, control controlStruct, page int64) {
	logPath, err := getLogPath(&control)
	if err != nil {
		c.JSON(http.StatusInternalServerError, nginxLogPageResp{
			Error: translation.C(err.Error()),
		})
		logger.Error(err)
		return
	}

	logFileStat, err := nginx.Stat(logPath)
	if err != nil {
		c.JSON(http.StatusInternalServerError, nginxLogPageResp{
			Error: translation.C(err.Error()),
		})
		logger.Error(err)
		return
	}

	if !logFileStat.Mode().IsRegular() {
		c.JSON(http.StatusInternalServerError, nginxLogPageResp{
			Error: translation.C("Log file %{log_path} is not a regular file. "+
				"If you are using nginx-ui in docker container, please refer to "+
				"https://nginxui.com/zh_CN/guide/config-nginx-log.html for more information.",
				map[string]any{
					"log_path": logPath,
				}),
		})
		logger.Errorf("log file is not a regular file: %s", logPath)
		return
	}

	// to fix: seek invalid argument #674
	if logFileStat.Size() == 0 {
		c.JSON(http.StatusOK, nginxLogPageResp{
			Page:    1,
			Content: "",
		})
		return
	}

	f, err := nginx.Open(logPath)
	if err != nil {
		c.JSON(http.StatusInternalServerError, nginxLogPageResp{
			Error: translation.C(err.Error()),
		})
		logger.Error(err)
		return
	}
	defer f.Close()

	totalPage := logFileStat.Size() / PageSize

	if logFileStat.Size()%PageSize > 0 {
		totalPage++
	}

	var buf []byte
	var offset int64
	if page == 0 {
		page = totalPage
	}

	buf = make([]byte, PageSize)
	offset = (page - 1) * PageSize

	// seek to the correct position in the file
	_, err = f.Seek(offset, io.SeekStart)
	if err != nil && err != io.EOF {
		c.JSON(http.StatusInternalServerError, nginxLogPageResp{
			Error: translation.C(err.Error()),
		})
		logger.Error(err)
		return
	}

	n, err := f.Read(buf)
	if err != nil && !errors.Is(err, io.EOF) {
		c.JSON(http.StatusInternalServerError, nginxLogPageResp{
			Error: translation.C(err.Error()),
		})
		logger.Error(err)
		return
	}

	c.JSON(http.StatusOK, nginxLogPageResp{
		Page:    page,
		Content: string(buf[:n]),
	})
}
