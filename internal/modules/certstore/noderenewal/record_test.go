package noderenewal

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/agentclient"
	"github.com/0xJacky/Nginx-UI/internal/modules/certstore/nodeapi"
	"github.com/0xJacky/Nginx-UI/internal/modules/certstore/nodeseed"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/settings"
	"github.com/stretchr/testify/require"
)

// recordRunner answers the plan and renewal actions of a node-owned record and
// records every call. It never performs a live module or ACME call.
type recordRunner struct {
	planResult  string
	renewResult string
	actions     []string
	params      []map[string]any
	nodes       []*model.Node
	clients     []*agentclient.Client
}

// Run implements nodeseed.Runner.
func (r *recordRunner) Run(_ context.Context, node *model.Node, client *agentclient.Client, _ string, action string, params map[string]any) ([]byte, error) {
	r.actions = append(r.actions, action)
	r.params = append(r.params, params)
	r.nodes = append(r.nodes, node)
	r.clients = append(r.clients, client)
	switch action {
	case ActionRenewalPlan:
		if r.planResult == "" {
			return []byte(`{"ok":true,"entries":[]}`), nil
		}
		return []byte(r.planResult), nil
	case ActionRenewalRun:
		if r.renewResult == "" {
			return []byte(`{"ok":true,"renewed":true}`), nil
		}
		return []byte(r.renewResult), nil
	default:
		return nil, errors.New("unexpected action " + action)
	}
}

// recordingEnsure records the module activation targets of one test.
type recordingEnsure struct {
	modules []string
	nodes   []*model.Node
	err     error
}

func (e *recordingEnsure) ensure(_ context.Context, node *model.Node, _ *agentclient.Client, name string) error {
	e.modules = append(e.modules, name)
	e.nodes = append(e.nodes, node)
	return e.err
}

// testRecordDependencies wires a fake runner and a recording module activation.
func testRecordDependencies(runner nodeseed.Runner, ensure *recordingEnsure) Dependencies {
	return Dependencies{
		Runner:       runner,
		EnsureModule: ensure.ensure,
	}
}

const planWithDueAndIdleRecords = `{
  "ok": true,
  "node_key": "0",
  "now": "2026-03-04T05:06:07Z",
  "renew_before_days": 30,
  "checked": 2,
  "due_count": 1,
  "entries": [
    {
      "uid": "uid-due",
      "filename": "due.conf",
      "domains": ["due.example.com"],
      "auto_cert": 1,
      "not_after": "2026-03-20T00:00:00Z",
      "days_left": 15,
      "due": true,
      "reason": "certificate expires within the renewal threshold"
    },
    {
      "uid": "uid-idle",
      "filename": "idle.conf",
      "domains": ["idle.example.com"],
      "auto_cert": 1,
      "not_after": "2027-01-01T00:00:00Z",
      "days_left": 302,
      "due": false
    }
  ]
}`

func TestPlanMapsNodeRenewalPlan(t *testing.T) {
	runner := &recordRunner{planResult: planWithDueAndIdleRecords}
	ensure := &recordingEnsure{}
	dispatcher := NewDispatcher(testRecordDependencies(runner, ensure))
	now := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)

	entries, err := dispatcher.Plan(context.Background(), nil, nil, 30, now)
	require.NoError(t, err)
	require.Equal(t, []string{nodeseed.ModuleName}, ensure.modules)
	require.Nil(t, ensure.nodes[0], "the local full core dispatches without a node row")
	require.Equal(t, []string{ActionRenewalPlan}, runner.actions)
	require.Equal(t, "0", runner.params[0]["node_key"])
	require.Equal(t, 30, runner.params[0]["renew_before_days"])
	require.Equal(t, "2026-03-04T05:06:07Z", runner.params[0]["now"])

	require.Len(t, entries, 2)
	due := entries[0]
	require.Equal(t, "uid-due", due.UID)
	require.Equal(t, "due.conf", due.Filename)
	require.Equal(t, []string{"due.example.com"}, due.Domains)
	require.True(t, due.Due)
	require.Nil(t, due.LegacyID, "renewal.plan does not report the transitional legacy id")
	require.NotNil(t, due.NotAfter)
	require.Equal(t, time.Date(2026, 3, 20, 0, 0, 0, 0, time.UTC), *due.NotAfter)
	require.Equal(t, "certificate expires within the renewal threshold", due.Reason)

	idle := entries[1]
	require.False(t, idle.Due)
	require.NotNil(t, idle.NotAfter)
	require.Equal(t, time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC), *idle.NotAfter)
	require.Equal(t, []string{"idle.example.com"}, idle.Domains)
	require.Empty(t, idle.Reason)
}

func TestPlanUsesRuntimeNodeKey(t *testing.T) {
	node := &model.Node{Model: model.Model{ID: 7}, Name: "node", Kind: model.NodeKindRuntime, Enabled: true}
	runner := &recordRunner{planResult: `{"ok":true,"entries":[]}`}
	ensure := &recordingEnsure{}
	dispatcher := NewDispatcher(testRecordDependencies(runner, ensure))

	entries, err := dispatcher.Plan(context.Background(), node, nil, 14, time.Time{})
	require.NoError(t, err)
	require.Empty(t, entries)
	require.NotNil(t, entries)
	require.Equal(t, "7", runner.params[0]["node_key"])
	require.Equal(t, 14, runner.params[0]["renew_before_days"])
	require.NotContains(t, runner.params[0], "now", "a zero evaluation time uses the node clock")
	require.Same(t, node, ensure.nodes[0])
	require.Same(t, node, runner.nodes[0])
}

func TestPlanMapsReportedLegacyID(t *testing.T) {
	runner := &recordRunner{planResult: `{"ok":true,"entries":[{"uid":"uid-a","legacy_id":42,"due":true}]}`}
	dispatcher := NewDispatcher(testRecordDependencies(runner, &recordingEnsure{}))

	entries, err := dispatcher.Plan(context.Background(), nil, nil, 30, time.Time{})
	require.NoError(t, err)
	require.Len(t, entries, 1)
	require.NotNil(t, entries[0].LegacyID)
	require.EqualValues(t, 42, *entries[0].LegacyID)
}

func TestPlanRejectsNegativeLegacyID(t *testing.T) {
	runner := &recordRunner{planResult: `{"ok":true,"entries":[{"uid":"uid-a","legacy_id":-1}]}`}
	dispatcher := NewDispatcher(testRecordDependencies(runner, &recordingEnsure{}))

	_, err := dispatcher.Plan(context.Background(), nil, nil, 30, time.Time{})
	require.ErrorContains(t, err, "negative legacy id")
}

func TestPlanFailsWhenModuleCannotBeActivated(t *testing.T) {
	runner := &recordRunner{planResult: planWithDueAndIdleRecords}
	ensure := &recordingEnsure{err: errors.New(`module "cert-store-node" is not enabled`)}
	dispatcher := NewDispatcher(testRecordDependencies(runner, ensure))

	_, err := dispatcher.Plan(context.Background(), nil, nil, 30, time.Time{})
	require.ErrorContains(t, err, "cert-store-node")
	require.Empty(t, runner.actions, "no plan action may run without the module")
}

func TestPlanReportsActionFailure(t *testing.T) {
	runner := &recordRunner{planResult: `{"ok":false,"error":"certificate database is locked"}`}
	dispatcher := NewDispatcher(testRecordDependencies(runner, &recordingEnsure{}))

	_, err := dispatcher.Plan(context.Background(), nil, nil, 30, time.Time{})
	require.ErrorContains(t, err, "certificate database is locked")
}

// nodeOnlyRecord returns a node-owned certificate record with an ACME account.
func nodeOnlyRecord(userID uint64) nodeapi.Certificate {
	return nodeapi.Certificate{
		UID:                   "uid-native",
		LegacyID:              42,
		Name:                  "native",
		Domains:               []string{"native.example.com"},
		Filename:              "native.conf",
		SSLCertificatePath:    "/etc/nginx/ssl/native/fullchain.cer",
		SSLCertificateKeyPath: "/etc/nginx/ssl/native/key.pem",
		AutoCert:              model.AutoCertEnabled,
		ChallengeMethod:       model.CertChallengeMethodHTTP01,
		Profile:               "shortlived",
		KeyType:               "EC256",
		ACMEUserID:            userID,
		MustStaple:            true,
		EnableCommonName:      true,
	}
}

func TestRenewRecordRenewsExistingNodeRecord(t *testing.T) {
	db := newControllerDB(t)
	user := createACMECredential(t, db)
	runner := &recordRunner{renewResult: `{"ok":true,"uid":"uid-native","legacy_id":42,"renewed":true,"not_after":"2026-12-01T00:00:00Z"}`}
	ensure := &recordingEnsure{}
	dispatcher := NewDispatcher(testRecordDependencies(runner, ensure))
	now := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)

	result, err := dispatcher.RenewRecord(context.Background(), nil, nil, nodeOnlyRecord(user.ID), Options{
		Force:           true,
		RenewBeforeDays: 30,
		Now:             now,
	})
	require.NoError(t, err)
	require.True(t, result.Renewed)
	require.Equal(t, "2026-12-01T00:00:00Z", result.NotAfter)

	// The node record already exists: no controller-row seeding or material
	// migration runs before the renewal.
	require.Equal(t, []string{ActionRenewalRun}, runner.actions)
	require.Equal(t, []string{nodeseed.ModuleName}, ensure.modules)
	params := runner.params[0]
	require.Equal(t, "0", params["node_key"])
	require.Equal(t, "uid-native", params["uid"])
	require.EqualValues(t, 42, params["legacy_id"])
	require.Equal(t, "native.conf", params["filename"])
	require.Equal(t, "2026-03-04T05:06:07Z", params["now"])
	require.NotEmpty(t, params["sealer_key"], "the dispatch carries the sealing key derived for the node")
	options := params["options"].(map[string]any)
	require.Equal(t, true, options["force"])
	require.Equal(t, 30, options["renew_before_days"])

	capability := params["capability"].(Capability)
	require.Equal(t, "acme@example.com", capability.Email)
	require.Equal(t, "https://acme.example/directory", capability.CADir)
	require.Equal(t, "http01", capability.ChallengeMethod)
	require.Equal(t, "shortlived", capability.Profile)
	require.True(t, capability.MustStaple)
	require.True(t, capability.EnableCommonName)
	require.True(t, capability.Bundle)
	require.Equal(t, "EC256", capability.KeyType)
	require.NotEmpty(t, capability.AccountKeyPEM)
	require.NotEmpty(t, capability.Registration)
}

func TestRenewRecordUsesRuntimeNodeKey(t *testing.T) {
	db := newControllerDB(t)
	user := createACMECredential(t, db)
	node := &model.Node{Model: model.Model{ID: 7}, Name: "node", Kind: model.NodeKindRuntime, Enabled: true}
	record := nodeOnlyRecord(user.ID)
	record.UID = "uid-remote"
	runner := &recordRunner{renewResult: `{"ok":true,"uid":"uid-remote","legacy_id":42,"renewed":true}`}
	ensure := &recordingEnsure{}
	dispatcher := NewDispatcher(testRecordDependencies(runner, ensure))

	_, err := dispatcher.RenewRecord(context.Background(), node, nil, record, Options{Force: true})
	require.NoError(t, err)
	require.Equal(t, "7", runner.params[0]["node_key"])
	require.NotEmpty(t, runner.params[0]["sealer_key"])
	require.Same(t, node, ensure.nodes[0])
	require.Same(t, node, runner.nodes[0])
}

func TestRenewRecordFallsBackToDefaultACMEUser(t *testing.T) {
	db := newControllerDB(t)
	originalEmail, originalCADir := settings.CertSettings.Email, settings.CertSettings.CADir
	settings.CertSettings.Email = "default@example.com"
	settings.CertSettings.CADir = "https://acme.example/directory"
	t.Cleanup(func() {
		settings.CertSettings.Email = originalEmail
		settings.CertSettings.CADir = originalCADir
	})
	user := createACMECredential(t, db)
	require.NoError(t, db.Model(user).Updates(map[string]any{
		"email":  "default@example.com",
		"ca_dir": "https://acme.example/directory",
	}).Error)

	record := nodeOnlyRecord(0)
	runner := &recordRunner{renewResult: `{"ok":true,"uid":"uid-native","legacy_id":42,"renewed":true}`}
	dispatcher := NewDispatcher(testRecordDependencies(runner, &recordingEnsure{}))

	_, err := dispatcher.RenewRecord(context.Background(), nil, nil, record, Options{Force: true})
	require.NoError(t, err)
	capability := runner.params[0]["capability"].(Capability)
	require.Equal(t, "default@example.com", capability.Email)
}

func TestRenewRecordReportsMissingDNSMaterial(t *testing.T) {
	db := newControllerDB(t)
	user := createACMECredential(t, db)
	record := nodeOnlyRecord(user.ID)
	record.ChallengeMethod = model.CertChallengeMethodDNS01
	runner := &recordRunner{}
	dispatcher := NewDispatcher(testRecordDependencies(runner, &recordingEnsure{}))

	_, err := dispatcher.RenewRecord(context.Background(), nil, nil, record, Options{Force: true})
	require.ErrorContains(t, err, "no DNS credential")
	require.Empty(t, runner.actions, "an unusable capability fails before the renewal action")
}

func TestRenewRecordReportsMissingMaterial(t *testing.T) {
	db := newControllerDB(t)
	user := createACMECredential(t, db)
	runner := &recordRunner{renewResult: `{"ok":false,"error":"seed the material before renewal"}`}
	dispatcher := NewDispatcher(testRecordDependencies(runner, &recordingEnsure{}))

	result, err := dispatcher.RenewRecord(context.Background(), nil, nil, nodeOnlyRecord(user.ID), Options{Force: true})
	require.ErrorContains(t, err, "seed the material before renewal")
	require.False(t, result.Renewed)
	require.Equal(t, []string{ActionRenewalRun}, runner.actions)
}

func TestRenewRecordFailsWhenModuleCannotBeActivated(t *testing.T) {
	db := newControllerDB(t)
	user := createACMECredential(t, db)
	runner := &recordRunner{}
	ensure := &recordingEnsure{err: errors.New(`module "cert-store-node" is not enabled`)}
	dispatcher := NewDispatcher(testRecordDependencies(runner, ensure))

	_, err := dispatcher.RenewRecord(context.Background(), nil, nil, nodeOnlyRecord(user.ID), Options{Force: true})
	require.ErrorContains(t, err, "not enabled")
	require.Empty(t, runner.actions, "no fallback action may run")
}

func TestRenewRecordReportsNotRenewed(t *testing.T) {
	db := newControllerDB(t)
	user := createACMECredential(t, db)
	runner := &recordRunner{renewResult: `{"ok":true,"uid":"uid-native","legacy_id":42,"renewed":false,"reason":"certificate is not due for renewal"}`}
	dispatcher := NewDispatcher(testRecordDependencies(runner, &recordingEnsure{}))

	_, err := dispatcher.RenewRecord(context.Background(), nil, nil, nodeOnlyRecord(user.ID), Options{Force: true})
	require.ErrorIs(t, err, ErrNotRenewed)
	require.ErrorContains(t, err, "certificate is not due for renewal")
}

func TestRenewRecordRejectsMismatchedResult(t *testing.T) {
	db := newControllerDB(t)
	user := createACMECredential(t, db)
	runner := &recordRunner{renewResult: `{"ok":true,"uid":"uid-other","legacy_id":43,"renewed":true}`}
	dispatcher := NewDispatcher(testRecordDependencies(runner, &recordingEnsure{}))

	_, err := dispatcher.RenewRecord(context.Background(), nil, nil, nodeOnlyRecord(user.ID), Options{Force: true})
	require.ErrorContains(t, err, "instead of")
}

func TestRenewRecordRequiresIdentity(t *testing.T) {
	runner := &recordRunner{}
	dispatcher := NewDispatcher(testRecordDependencies(runner, &recordingEnsure{}))

	_, err := dispatcher.RenewRecord(context.Background(), nil, nil, nodeapi.Certificate{}, Options{Force: true})
	require.ErrorContains(t, err, "no uid, legacy id or filename")
	require.Empty(t, runner.actions)
}

func TestRenewRecordDoesNotWriteControllerRows(t *testing.T) {
	db := newControllerDB(t)
	user := createACMECredential(t, db)
	var before int64
	require.NoError(t, db.Model(&model.Cert{}).Count(&before).Error)

	runner := &recordRunner{renewResult: `{"ok":true,"uid":"uid-native","legacy_id":42,"renewed":true}`}
	dispatcher := NewDispatcher(testRecordDependencies(runner, &recordingEnsure{}))
	_, err := dispatcher.RenewRecord(context.Background(), nil, nil, nodeOnlyRecord(user.ID), Options{Force: true})
	require.NoError(t, err)

	var after int64
	require.NoError(t, db.Model(&model.Cert{}).Count(&after).Error)
	require.Equal(t, before, after, "a node-owned renewal never creates a controller certificate row")
	require.NotContains(t, runner.actions, nodeseed.ActionGet)
	require.NotContains(t, runner.actions, nodeseed.ActionSeed)
	require.NotContains(t, runner.actions, nodeseed.ActionMaterialStatus)
}

func TestRenewRecordDefaultsTheDispatchTime(t *testing.T) {
	db := newControllerDB(t)
	user := createACMECredential(t, db)
	runner := &recordRunner{renewResult: `{"ok":true,"uid":"uid-native","legacy_id":42,"renewed":true}`}
	dispatcher := NewDispatcher(Dependencies{
		Runner:       runner,
		EnsureModule: (&recordingEnsure{}).ensure,
		Now:          func() time.Time { return time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC) },
	})

	_, err := dispatcher.RenewRecord(context.Background(), nil, nil, nodeOnlyRecord(user.ID), Options{Force: true})
	require.NoError(t, err)
	require.Equal(t, "2027-01-02T03:04:05Z", runner.params[0]["now"])
}
