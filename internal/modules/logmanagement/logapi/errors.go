package nginx_log

import "github.com/uozi-tech/cosy"

var (
	e = cosy.NewErrorScope("nginx_log")

	ErrLogPathIsNotUnderTheLogDirWhiteList = e.New(50001, "the log path is not under the paths in settings.NginxSettings.LogDirWhiteList")
	ErrErrorLogPathIsEmpty                 = e.New(50006, "settings.NginxLogSettings.ErrorLogPath is empty, refer to https://nginxui.com/guide/config-nginx.html for more information")
	ErrAccessLogPathIsEmpty                = e.New(50007, "settings.NginxLogSettings.AccessLogPath is empty, refer to https://nginxui.com/guide/config-nginx.html for more information")
	ErrLogFileNotExists                    = e.New(50013, "log file does not exist")
	ErrLogFileNotRegular                   = e.New(50024, "log file is not a regular file")
	ErrInvalidWebSocketMessageType         = e.New(50025, "invalid websocket message type")
)
