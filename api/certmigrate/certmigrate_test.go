package certmigrate

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/moduleaudit"
	internalcertmigrate "github.com/0xJacky/Nginx-UI/internal/modules/certstore/certmigrate"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// stubMigration replaces the package seam for the duration of one test.
func stubMigration(t *testing.T, fn func(context.Context, internalcertmigrate.Options) (internalcertmigrate.Result, error)) {
	t.Helper()
	original := runMigration
	runMigration = fn
	t.Cleanup(func() { runMigration = original })
}

// performMigrate runs the handler with the given JSON body.
func performMigrate(t *testing.T, body string) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(recorder)
	var request *http.Request
	if body == "" {
		request = httptest.NewRequest(http.MethodPost, "/api/cert_material/migrate", nil)
	} else {
		request = httptest.NewRequest(http.MethodPost, "/api/cert_material/migrate", strings.NewReader(body))
	}
	request.Header.Set("Content-Type", "application/json")
	context.Request = request
	Migrate(context)
	return recorder
}

func TestMigrateReturnsResultAndAuditsOneRun(t *testing.T) {
	auditPath := filepath.Join(t.TempDir(), "module-audit.jsonl")
	t.Setenv("NGINX_UI_MODULE_AUDIT_PATH", auditPath)

	var gotOptions internalcertmigrate.Options
	stubMigration(t, func(_ context.Context, options internalcertmigrate.Options) (internalcertmigrate.Result, error) {
		gotOptions = options
		return internalcertmigrate.Result{
			DryRun:         options.DryRun,
			Checked:        2,
			Migrated:       1,
			AlreadyPresent: 1,
			Removed:        1,
			WouldRemove:    1,
			Items: []internalcertmigrate.Item{
				{CertID: 1, Filename: "one.conf", OwningNode: 0, Status: internalcertmigrate.StatusMigrated, Removed: true},
				{CertID: 2, Filename: "two.conf", OwningNode: 7, Status: internalcertmigrate.StatusAlreadyPresent, WouldRemove: true},
			},
		}, nil
	})

	recorder := performMigrate(t, `{"dry_run":true,"remove_controller_material":true}`)
	require.Equal(t, http.StatusOK, recorder.Code)
	require.True(t, gotOptions.DryRun)
	require.True(t, gotOptions.RemoveControllerMaterial)

	var result internalcertmigrate.Result
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &result))
	require.True(t, result.DryRun)
	require.Equal(t, 2, result.Checked)
	require.Equal(t, 1, result.Migrated)
	require.Equal(t, 1, result.AlreadyPresent)
	require.Equal(t, 1, result.Removed)
	require.Equal(t, 1, result.WouldRemove)
	require.Len(t, result.Items, 2)
	require.Equal(t, internalcertmigrate.StatusMigrated, result.Items[0].Status)
	require.True(t, result.Items[0].Removed)
	require.False(t, result.Items[0].WouldRemove)
	require.True(t, result.Items[1].WouldRemove)
	require.False(t, result.Items[1].Removed)

	// The response shape keeps the existing keys and adds the removal
	// counters and per-item flags.
	var raw map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &raw))
	for _, key := range []string{
		"dry_run", "checked", "migrated", "already_present", "failed", "skipped",
		"removed", "would_remove", "items",
	} {
		require.Contains(t, raw, key)
	}

	// Exactly one audit record covers the whole run.
	entries := moduleaudit.List(10)
	require.Len(t, entries, 1)
	require.Equal(t, internalcertmigrate.ModuleName, entries[0].Module)
	require.Equal(t, internalcertmigrate.ActionMaterialMigrate, entries[0].Action)
}

func TestMigrateAcceptsMissingBodyAsRealRun(t *testing.T) {
	t.Setenv("NGINX_UI_MODULE_AUDIT_PATH", filepath.Join(t.TempDir(), "module-audit.jsonl"))

	var gotOptions internalcertmigrate.Options
	stubMigration(t, func(_ context.Context, options internalcertmigrate.Options) (internalcertmigrate.Result, error) {
		gotOptions = options
		return internalcertmigrate.Result{Items: []internalcertmigrate.Item{}}, nil
	})

	recorder := performMigrate(t, "")
	require.Equal(t, http.StatusOK, recorder.Code)
	require.False(t, gotOptions.DryRun)
	require.False(t, gotOptions.RemoveControllerMaterial, "removal is off unless the body asks for it")
}

func TestMigrateForwardsRemoveControllerMaterial(t *testing.T) {
	t.Setenv("NGINX_UI_MODULE_AUDIT_PATH", filepath.Join(t.TempDir(), "module-audit.jsonl"))

	var gotOptions internalcertmigrate.Options
	stubMigration(t, func(_ context.Context, options internalcertmigrate.Options) (internalcertmigrate.Result, error) {
		gotOptions = options
		return internalcertmigrate.Result{
			Checked:        1,
			AlreadyPresent: 1,
			Removed:        1,
			Items: []internalcertmigrate.Item{
				{CertID: 1, Filename: "one.conf", OwningNode: 0, Status: internalcertmigrate.StatusAlreadyPresent, Removed: true},
			},
		}, nil
	})

	recorder := performMigrate(t, `{"remove_controller_material":true}`)
	require.Equal(t, http.StatusOK, recorder.Code)
	require.False(t, gotOptions.DryRun)
	require.True(t, gotOptions.RemoveControllerMaterial)

	var result internalcertmigrate.Result
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &result))
	require.Equal(t, 1, result.Removed)
	require.Zero(t, result.WouldRemove)
	require.True(t, result.Items[0].Removed)
}

func TestMigrateRejectsInvalidJSON(t *testing.T) {
	called := false
	stubMigration(t, func(context.Context, internalcertmigrate.Options) (internalcertmigrate.Result, error) {
		called = true
		return internalcertmigrate.Result{}, nil
	})

	recorder := performMigrate(t, `{"dry_run":`)
	require.Equal(t, http.StatusBadRequest, recorder.Code)
	require.False(t, called, "an invalid request must not start a migration")
}

func TestMigrateReportsRunFailure(t *testing.T) {
	t.Setenv("NGINX_UI_MODULE_AUDIT_PATH", filepath.Join(t.TempDir(), "module-audit.jsonl"))
	stubMigration(t, func(context.Context, internalcertmigrate.Options) (internalcertmigrate.Result, error) {
		return internalcertmigrate.Result{}, errors.New("controller database is unavailable")
	})

	recorder := performMigrate(t, `{"dry_run":false}`)
	require.Equal(t, http.StatusInternalServerError, recorder.Code)
	require.Empty(t, moduleaudit.List(10), "a failed run records no audit entry")
}
