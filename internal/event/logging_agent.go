//go:build agent

package event

import (
	"fmt"
	"log/slog"
)

func logInfo(msg string) { slog.Info(msg) }

func logDebug(msg string) { slog.Debug(msg) }

func logInfof(format string, args ...any) { slog.Info(fmt.Sprintf(format, args...)) }
