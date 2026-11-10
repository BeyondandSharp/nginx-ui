package self_check

import (
	"github.com/0xJacky/Nginx-UI/internal/helper"
	"github.com/0xJacky/Nginx-UI/internal/nginx"
)

// checkExistingPath reports notExistErr unless path names an existing entry.
func checkExistingPath(path string, notExistErr error) error {
	if path == "" || !helper.FileExists(path) {
		return notExistErr
	}
	return nil
}

// CheckConfigDir checks if the config directory exists
func CheckConfigDir() error {
	return checkExistingPath(nginx.GetConfPath(), ErrConfigDirNotExist)
}

// CheckConfigEntryFile checks if the config entry file exists
func CheckConfigEntryFile() error {
	return checkExistingPath(nginx.GetConfEntryPath(), ErrConfigEntryFileNotExist)
}

// CheckPIDPath checks if the PID path exists
func CheckPIDPath() error {
	path := nginx.GetPIDPath()
	if path == "" {
		return ErrPIDPathNotExist
	}
	return nil
}

// CheckSbinPath checks if the Sbin path exists
func CheckSbinPath() error {
	path := nginx.GetSbinPath()
	if path == "" {
		return ErrSbinPathNotExist
	}
	return nil
}

// CheckAccessLogPath checks if the access log path exists
func CheckAccessLogPath() error {
	return checkExistingPath(nginx.GetAccessLogPath(), ErrAccessLogPathNotExist)
}

// CheckErrorLogPath checks if the error log path exists
func CheckErrorLogPath() error {
	return checkExistingPath(nginx.GetErrorLogPath(), ErrErrorLogPathNotExist)
}
