package main

import (
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type selfCheckTask struct {
	Key           string
	Name          string
	Description   string
	RequiresNginx bool
	Check         func() error
	Fix           func() error
}

type cosyError struct {
	Scope   string   `json:"scope"`
	Code    int32    `json:"code"`
	Message string   `json:"message"`
	Params  []string `json:"params,omitempty"`
}

func newSelfCheckError(code int32, message string, params ...string) *cosyError {
	return &cosyError{Scope: "self_check", Code: code, Message: message, Params: params}
}

// Error renders the cosy message with its positional parameters replaced.
func (e *cosyError) Error() string {
	if e == nil {
		return ""
	}
	message := e.Message
	for index, param := range e.Params {
		message = strings.ReplaceAll(message, "{"+strconv.Itoa(index)+"}", param)
	}
	return message
}

const (
	errCodeTaskNotFound      = 40400
	errCodeTaskNotFixable    = 40401
	errCodeSitesAvailable    = 40407
	errCodeSitesEnabled      = 40408
	errCodeConfD             = 40411
	errCodeConfigDir         = 40413
	errCodeConfigEntry       = 40414
	errCodePIDPath           = 40415
	errCodeSbinPath          = 40416
	errCodeAccessLog         = 40417
	errCodeErrorLog          = 40418
	errCodeNginxNotInstalled = 40423
)

type selfCheckReport struct {
	Key         string         `json:"key"`
	Name        map[string]any `json:"name"`
	Description map[string]any `json:"description,omitempty"`
	Fixable     bool           `json:"fixable"`
	Err         *cosyError     `json:"err,omitempty"`
	Status      string         `json:"status"`
}

func (s *server) selfCheckTasks() []selfCheckTask {
	exeDir := s.nginx.exeDir()
	confDir := resolveNginxPath(exeDir, s.nginx.confDir())
	entry := resolveNginxPath(exeDir, s.nginx.confEntryFile())

	return []selfCheckTask{
		{
			Key:           "Directory-Sites",
			Name:          "Sites directory exists",
			Description:   "Check if the sites-available and sites-enabled directories are under the nginx configuration directory",
			RequiresNginx: true,
			Check: func() error {
				if _, err := os.Stat(filepath.Join(confDir, "sites-available")); err != nil {
					return newSelfCheckError(errCodeSitesAvailable, "Sites-available directory not exist")
				}
				if _, err := os.Stat(filepath.Join(confDir, "sites-enabled")); err != nil {
					return newSelfCheckError(errCodeSitesEnabled, "Sites-enabled directory not exist")
				}
				return nil
			},
			Fix: func() error {
				if err := os.MkdirAll(filepath.Join(confDir, "sites-available"), 0o755); err != nil {
					return err
				}
				return os.MkdirAll(filepath.Join(confDir, "sites-enabled"), 0o755)
			},
		},
		{
			Key:           "NginxConf-Sites-Enabled",
			Name:          "Nginx.conf includes sites-enabled directory",
			Description:   "Check if the nginx.conf includes the sites-enabled directory",
			RequiresNginx: true,
			Check: func() error {
				if !nginxConfIncludes(entry, "sites-enabled") {
					return newSelfCheckError(40404, "Nginx conf not include sites-enabled")
				}
				return nil
			},
		},
		{
			Key:           "Directory-ConfD",
			Name:          "Conf.d directory exists",
			Description:   "Check if the conf.d directory is under the nginx configuration directory",
			RequiresNginx: true,
			Check: func() error {
				if _, err := os.Stat(filepath.Join(confDir, "conf.d")); err != nil {
					return newSelfCheckError(errCodeConfD, "Nginx conf not include conf.d directory")
				}
				return nil
			},
			Fix: func() error {
				return os.MkdirAll(filepath.Join(confDir, "conf.d"), 0o755)
			},
		},
		{
			Key:           "NginxConf-ConfD-Include",
			Name:          "Nginx.conf includes conf.d directory",
			Description:   "Check if the nginx.conf includes the conf.d directory",
			RequiresNginx: true,
			Check: func() error {
				if !nginxConfIncludes(entry, "conf.d") {
					return newSelfCheckError(40402, "Failed to read nginx.conf")
				}
				return nil
			},
		},
		{
			Key:           "NginxConf-Directory",
			Name:          "Nginx configuration directory exists",
			Description:   "Check if the nginx configuration directory exists",
			RequiresNginx: true,
			Check: func() error {
				if confDir == "" {
					return newSelfCheckError(errCodeConfigDir, "Config directory not exist")
				}
				if _, err := os.Stat(confDir); err != nil {
					return newSelfCheckError(errCodeConfigDir, "Config directory not exist")
				}
				return nil
			},
		},
		{
			Key:           "NginxConf-Entry-File",
			Name:          "Nginx configuration entry file exists",
			Description:   "Check if the nginx configuration entry file exists",
			RequiresNginx: true,
			Check: func() error {
				if _, err := os.Stat(entry); err != nil {
					return newSelfCheckError(errCodeConfigEntry, "Config entry file not exist")
				}
				return nil
			},
		},
		{
			Key:           "NginxPID-Path",
			Name:          "Nginx PID path exists",
			Description:   "Check if the nginx PID path exists. By default, this path is obtained from 'nginx -V'. If it cannot be obtained, an error will be reported. In this case, you need to modify the configuration file to specify the Nginx PID path.Refer to the docs for more details: https://nginxui.com/zh_CN/guide/config-nginx.html#pidpath",
			RequiresNginx: true,
			Check: func() error {
				if resolveNginxPath(exeDir, s.nginx.pidPath()) == "" {
					return newSelfCheckError(errCodePIDPath, "PID path not exist")
				}
				return nil
			},
		},
		{
			Key:           "NginxSbin-Path",
			Name:          "Nginx sbin path exists",
			Description:   "Check if the nginx sbin path exists",
			RequiresNginx: true,
			Check: func() error {
				if s.nginx.sbin() == "" {
					return newSelfCheckError(errCodeSbinPath, "Sbin path not exist")
				}
				return nil
			},
		},
		{
			Key:           "NginxAccessLog-Path",
			Name:          "Nginx access log path exists",
			Description:   "Check if the nginx access log path exists. By default, this path is obtained from 'nginx -V'. If it cannot be obtained or the obtained path does not point to a valid, existing file, an error will be reported. In this case, you need to modify the configuration file to specify the access log path.Refer to the docs for more details: https://nginxui.com/zh_CN/guide/config-nginx.html#accesslogpath",
			RequiresNginx: true,
			Check: func() error {
				path := resolveNginxPath(exeDir, s.nginx.accessLogPath())
				if path == "" {
					return newSelfCheckError(errCodeAccessLog, "Access log path not exist")
				}
				if info, err := os.Stat(path); err != nil || info.IsDir() {
					return newSelfCheckError(errCodeAccessLog, "Access log path not exist")
				}
				return nil
			},
		},
		{
			Key:           "NginxErrorLog-Path",
			Name:          "Nginx error log path exists",
			Description:   "Check if the nginx error log path exists. By default, this path is obtained from 'nginx -V'. If it cannot be obtained or the obtained path does not point to a valid, existing file, an error will be reported. In this case, you need to modify the configuration file to specify the error log path. Refer to the docs for more details: https://nginxui.com/zh_CN/guide/config-nginx.html#errorlogpath",
			RequiresNginx: true,
			Check: func() error {
				path := resolveNginxPath(exeDir, s.nginx.errorLogPath())
				if path == "" {
					return newSelfCheckError(errCodeErrorLog, "Error log path not exist")
				}
				if info, err := os.Stat(path); err != nil || info.IsDir() {
					return newSelfCheckError(errCodeErrorLog, "Error log path not exist")
				}
				return nil
			},
		},
	}
}

func nginxConfIncludes(entry, directory string) bool {
	raw, err := os.ReadFile(entry)
	if err != nil {
		return false
	}
	return pathTextContains(string(raw), directory)
}

func (s *server) selfCheckReports() []selfCheckReport {
	nginxMissing := s.nginx.sbin() == ""
	reports := make([]selfCheckReport, 0, 10)
	for _, task := range s.selfCheckTasks() {
		report := selfCheckReport{
			Key:         task.Key,
			Name:        map[string]any{"message": task.Name},
			Description: map[string]any{"message": task.Description},
			Fixable:     task.Fix != nil,
			Status:      "success",
		}
		if task.RequiresNginx && nginxMissing {
			report.Status = "warning"
			report.Fixable = false
			report.Err = newSelfCheckError(errCodeNginxNotInstalled,
				"Nginx is not installed on this host, the check is skipped")
			reports = append(reports, report)
			continue
		}
		if err := task.Check(); err != nil {
			report.Status = "error"
			if checkErr, ok := err.(*cosyError); ok {
				report.Err = checkErr
			} else {
				report.Err = &cosyError{Scope: "self_check", Code: 50000, Message: err.Error()}
			}
		}
		reports = append(reports, report)
	}
	return reports
}

func (s *server) handleSelfCheck(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.selfCheckReports())
}

func (s *server) handleSelfCheckFix(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	for _, task := range s.selfCheckTasks() {
		if task.Key != name {
			continue
		}
		if task.Fix == nil {
			writeJSON(w, http.StatusInternalServerError,
				newSelfCheckError(errCodeTaskNotFixable, "Task is not fixable"))
			return
		}
		if task.RequiresNginx && s.nginx.sbin() == "" {
			writeJSON(w, http.StatusInternalServerError,
				newSelfCheckError(errCodeNginxNotInstalled, "Nginx is not installed on this host, the check is skipped"))
			return
		}
		if err := task.Fix(); err != nil {
			writeJSON(w, http.StatusInternalServerError,
				&cosyError{Scope: "self_check", Code: 50000, Message: err.Error()})
			return
		}
		if err := task.Check(); err != nil {
			if checkErr, ok := err.(*cosyError); ok {
				writeJSON(w, http.StatusInternalServerError, checkErr)
				return
			}
			writeJSON(w, http.StatusInternalServerError,
				&cosyError{Scope: "self_check", Code: 50000, Message: err.Error()})
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	writeJSON(w, http.StatusInternalServerError, newSelfCheckError(errCodeTaskNotFound, "Task not found"))
}

func (s *server) handleSelfCheckTimeout(w http.ResponseWriter, r *http.Request) {
	select {
	case <-time.After(time.Minute):
		writeJSON(w, http.StatusOK, map[string]any{"message": "ok"})
	case <-r.Context().Done():
	}
}

func (s *server) handleSelfCheckWebSocket(w http.ResponseWriter, r *http.Request) {
	conn, err := upgradeWebSocket(w, r)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"message": err.Error()})
		return
	}
	defer conn.Close()

	if err := conn.WriteJSON(map[string]any{"message": "ok"}); err != nil {
		return
	}
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	for {
		if _, _, err := conn.ReadFrame(); err != nil {
			return
		}
	}
}
