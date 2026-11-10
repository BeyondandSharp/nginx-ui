//go:build !agent

package event

import "github.com/uozi-tech/cosy/logger"

func logInfo(msg string) { logger.Info(msg) }

func logDebug(msg string) { logger.Debug(msg) }

func logInfof(format string, args ...any) { logger.Infof(format, args...) }
