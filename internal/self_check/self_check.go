package self_check

import (
	"errors"

	"github.com/0xJacky/Nginx-UI/internal/nginx"
	"github.com/uozi-tech/cosy"
)

// nginxInstalled reports whether a local nginx binary can be resolved. It is a
// variable so tests can pin the answer without touching the host.
var nginxInstalled = func() bool {
	return nginx.GetSbinPath() != ""
}

func Run() (reports Reports) {
	reports = make(Reports, 0)
	skipNginxTasks := !nginxInstalled()
	for _, task := range selfCheckTasks {
		var cErr *cosy.Error
		status := ReportStatusSuccess
		fixable := task.FixFunc != nil

		switch {
		case task.RequiresNginx && skipNginxTasks:
			// Nothing to inspect without nginx, and fixing would create
			// directories for a service that is not installed. Report a
			// warning so an installation that manages nginx elsewhere, such
			// as a controller or a node, is not blocked by these checks.
			errors.As(ErrNginxNotInstalled, &cErr)
			status = ReportStatusWarning
			fixable = false
		default:
			if err := task.CheckFunc(); err != nil {
				errors.As(err, &cErr)
				status = ReportStatusError
			}
		}

		reports = append(reports, &Report{
			Key:         task.Key,
			Name:        task.Name,
			Description: task.Description,
			Fixable:     fixable,
			Err:         cErr,
			Status:      status,
		})
	}
	return
}

func AttemptFix(taskName string) (err error) {
	task, ok := selfCheckTaskMap.Get(taskName)
	if !ok {
		return ErrTaskNotFound
	}
	return attemptFixTask(task)
}

func attemptFixTask(task *Task) error {
	if task.FixFunc == nil {
		return ErrTaskNotFixable
	}
	if task.RequiresNginx && !nginxInstalled() {
		return ErrNginxNotInstalled
	}
	if err := task.FixFunc(); err != nil {
		return err
	}
	return task.CheckFunc()
}
