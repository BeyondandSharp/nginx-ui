package self_check

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func withTasks(t *testing.T, tasks []*Task) {
	t.Helper()
	original := selfCheckTasks
	selfCheckTasks = tasks
	t.Cleanup(func() { selfCheckTasks = original })
}

func withNginxInstalled(t *testing.T, installed bool) {
	t.Helper()
	original := nginxInstalled
	nginxInstalled = func() bool { return installed }
	t.Cleanup(func() { nginxInstalled = original })
}

func TestRunWarnsAndSkipsNginxTasksWithoutNginx(t *testing.T) {
	withNginxInstalled(t, false)
	withTasks(t, []*Task{
		{
			Key:           "Nginx-Required",
			RequiresNginx: true,
			CheckFunc:     func() error { return errors.New("check must not run") },
			FixFunc:       func() error { return errors.New("fix must not run") },
		},
		{
			Key:       "Independent",
			CheckFunc: func() error { return nil },
		},
	})

	reports := Run()
	require.Len(t, reports, 2)

	skipped := reports[0]
	assert.Equal(t, ReportStatusWarning, skipped.Status)
	assert.False(t, skipped.Fixable)
	require.NotNil(t, skipped.Err)
	assert.Equal(t, int32(40423), skipped.Err.Code)

	independent := reports[1]
	assert.Equal(t, ReportStatusSuccess, independent.Status)
	assert.Nil(t, independent.Err)
}

func TestRunKeepsErrorsWhenNginxIsInstalled(t *testing.T) {
	withNginxInstalled(t, true)
	withTasks(t, []*Task{{
		Key:           "Nginx-Required",
		RequiresNginx: true,
		CheckFunc:     func() error { return ErrConfigDirNotExist },
		FixFunc:       func() error { return nil },
	}})

	reports := Run()
	require.Len(t, reports, 1)
	assert.Equal(t, ReportStatusError, reports[0].Status)
	assert.True(t, reports[0].Fixable)
	require.NotNil(t, reports[0].Err)
	assert.Equal(t, int32(40413), reports[0].Err.Code)
}

func TestRunStillReportsIndependentTaskErrorsWithoutNginx(t *testing.T) {
	withNginxInstalled(t, false)
	withTasks(t, []*Task{{
		Key:       "Docker-Socket",
		CheckFunc: func() error { return ErrDockerSocketNotExist },
	}})

	reports := Run()
	require.Len(t, reports, 1)
	assert.Equal(t, ReportStatusError, reports[0].Status)
	assert.False(t, reports[0].Fixable)
}

func TestAttemptFixRejectsNginxTaskWithoutNginx(t *testing.T) {
	withNginxInstalled(t, false)

	err := attemptFixTask(&Task{
		Key:           "Nginx-Required",
		RequiresNginx: true,
		FixFunc:       func() error { t.Fatal("fix must not run"); return nil },
		CheckFunc:     func() error { return nil },
	})

	assert.ErrorIs(t, err, ErrNginxNotInstalled)
}
