package sitecheckstate

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/agentclient"
	"github.com/0xJacky/Nginx-UI/internal/modules/nginxmanagement/nodeseed"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/stretchr/testify/require"
)

// moduleCall is one runner invocation.
type moduleCall struct {
	name   string
	action string
	params map[string]any
}

// fakeRunner answers module actions from fixed payloads and records the calls.
// The local seeder asks for db.status first; a non-zero record count keeps the
// test away from the real controller database.
type fakeRunner struct {
	mu        sync.Mutex
	calls     []moduleCall
	actions   map[string][]byte
	statusErr error
	actionErr error
}

func newFakeRunner() *fakeRunner {
	return &fakeRunner{actions: make(map[string][]byte)}
}

func (f *fakeRunner) Run(_ context.Context, _ *model.Node, _ *agentclient.Client, name, action string, params map[string]any) ([]byte, error) {
	f.mu.Lock()
	f.calls = append(f.calls, moduleCall{name: name, action: action, params: params})
	f.mu.Unlock()
	if action == nodeseed.ActionStatus {
		if f.statusErr != nil {
			return nil, f.statusErr
		}
		return []byte(`{"ok":true,"counts":{"sites":1}}`), nil
	}
	if f.actionErr != nil {
		return nil, f.actionErr
	}
	raw, ok := f.actions[action]
	if !ok {
		return nil, fmt.Errorf("unexpected action %s", action)
	}
	return raw, nil
}

func (f *fakeRunner) recorded() []moduleCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]moduleCall(nil), f.calls...)
}

// newTestClient builds a client whose module activation is a counter.
func newTestClient(runner Runner, ensureErr error) (*Client, *int) {
	ensured := 0
	client := New(Dependencies{
		Runner: runner,
		EnsureModule: func(context.Context, *model.Node, *agentclient.Client, string) error {
			ensured++
			return ensureErr
		},
	})
	return client, &ensured
}

func TestGetReturnsStoredState(t *testing.T) {
	runner := newFakeRunner()
	runner.actions[ActionGet] = []byte(`{"ok":true,"found":true,"state":{"id":3,"site_key":"example.conf|https://example.com:443","last_status":"down","consecutive_failures":2,"failure_notified":true,"last_notified_at":"2026-07-30T12:00:00Z"}}`)
	client, ensured := newTestClient(runner, nil)

	state, found, err := client.Get(context.Background(), "example.conf|https://example.com:443")
	require.NoError(t, err)
	require.True(t, found)
	require.NotNil(t, state)
	require.Equal(t, uint64(3), state.ID)
	require.Equal(t, "example.conf|https://example.com:443", state.SiteKey)
	require.Equal(t, "down", state.LastStatus)
	require.Equal(t, 2, state.ConsecutiveFailures)
	require.True(t, state.FailureNotified)
	require.NotNil(t, state.LastNotifiedAt)
	require.True(t, time.Date(2026, time.July, 30, 12, 0, 0, 0, time.UTC).Equal(*state.LastNotifiedAt))
	require.Equal(t, 1, *ensured)

	calls := runner.recorded()
	require.Len(t, calls, 2, "the seeder checks db.status before the action")
	require.Equal(t, nodeseed.ActionStatus, calls[0].action)
	require.Equal(t, ActionGet, calls[1].action)
	require.Equal(t, ModuleName, calls[1].name)
	require.Equal(t, nodeseed.LocalNodeKey, calls[1].params["node_key"])
	require.Equal(t, "example.conf|https://example.com:443", calls[1].params["site_key"])
}

func TestGetReportsAbsentStateWithoutError(t *testing.T) {
	runner := newFakeRunner()
	runner.actions[ActionGet] = []byte(`{"ok":true,"found":false,"state":{}}`)
	client, _ := newTestClient(runner, nil)

	state, found, err := client.Get(context.Background(), "missing")
	require.NoError(t, err)
	require.False(t, found)
	require.Nil(t, state)
}

func TestSaveUpsertsStateAndAdoptsID(t *testing.T) {
	runner := newFakeRunner()
	runner.actions[ActionUpsert] = []byte(`{"ok":true,"state":{"id":7,"site_key":"example.conf|https://example.com:443","last_status":"up","consecutive_failures":0,"failure_notified":false}}`)
	client, _ := newTestClient(runner, nil)
	notifiedAt := time.Date(2026, time.July, 30, 12, 0, 0, 0, time.UTC)
	alertState := &model.SiteHealthAlertState{
		SiteKey:             "example.conf|https://example.com:443",
		LastStatus:          "up",
		ConsecutiveFailures: 0,
		FailureNotified:     false,
		LastNotifiedAt:      &notifiedAt,
	}

	require.NoError(t, client.Save(context.Background(), alertState))
	require.Equal(t, uint64(7), alertState.ID, "the saved state adopts the stored row id")

	calls := runner.recorded()
	require.Equal(t, ActionUpsert, calls[len(calls)-1].action)
	require.Equal(t, nodeseed.LocalNodeKey, calls[len(calls)-1].params["node_key"])
	sent := calls[len(calls)-1].params["state"].(state)
	require.Equal(t, alertState.SiteKey, sent.SiteKey)
	require.Equal(t, "up", sent.LastStatus)
	require.Equal(t, 0, sent.ConsecutiveFailures)
	require.False(t, sent.FailureNotified)
	require.NotNil(t, sent.LastNotifiedAt)
	require.True(t, notifiedAt.Equal(*sent.LastNotifiedAt))
}

func TestSaveClearsNotificationTimestamp(t *testing.T) {
	runner := newFakeRunner()
	runner.actions[ActionUpsert] = []byte(`{"ok":true,"state":{"id":7,"site_key":"k"}}`)
	client, _ := newTestClient(runner, nil)

	require.NoError(t, client.Save(context.Background(), &model.SiteHealthAlertState{SiteKey: "k", LastStatus: "up"}))
	sent := runner.recorded()[1].params["state"].(state)
	require.Nil(t, sent.LastNotifiedAt)
}

func TestSaveRequiresState(t *testing.T) {
	client, _ := newTestClient(newFakeRunner(), nil)

	err := client.Save(context.Background(), nil)
	require.ErrorContains(t, err, "site health alert state is required")
}

func TestClientFailsWhenModuleCannotActivate(t *testing.T) {
	runner := newFakeRunner()
	client, ensured := newTestClient(runner, errors.New("module host is unavailable"))

	_, _, err := client.Get(context.Background(), "k")
	require.ErrorContains(t, err, "activate "+ModuleName+" module")
	require.Equal(t, 1, *ensured)
	require.Empty(t, runner.recorded(), "no action runs without an active module")
}

func TestClientFailsWhenSeedFails(t *testing.T) {
	runner := newFakeRunner()
	runner.statusErr = errors.New("node database is unavailable")
	client, _ := newTestClient(runner, nil)

	_, _, err := client.Get(context.Background(), "k")
	require.ErrorContains(t, err, "seed local node database")
	require.ErrorContains(t, err, "node database is unavailable")
}

func TestClientFailsWhenActionReportsFailure(t *testing.T) {
	runner := newFakeRunner()
	runner.actions[ActionUpsert] = []byte(`{"ok":false,"error":"disk is full"}`)
	client, _ := newTestClient(runner, nil)

	err := client.Save(context.Background(), &model.SiteHealthAlertState{SiteKey: "k"})
	require.ErrorContains(t, err, "disk is full")
}

func TestClientFailsWhenActionRunnerErrors(t *testing.T) {
	runner := newFakeRunner()
	runner.actionErr = errors.New("module worker exited")
	client, _ := newTestClient(runner, nil)

	_, _, err := client.Get(context.Background(), "k")
	require.ErrorContains(t, err, "run "+ActionGet+" on node 0")
	require.ErrorContains(t, err, "module worker exited")
}

func TestClientFailsOnInvalidJSON(t *testing.T) {
	runner := newFakeRunner()
	runner.actions[ActionGet] = []byte("not json")
	client, _ := newTestClient(runner, nil)

	_, _, err := client.Get(context.Background(), "k")
	require.ErrorContains(t, err, "decode "+ActionGet+" result")
}

func TestClientFailsWhenActionDoesNotReportOK(t *testing.T) {
	runner := newFakeRunner()
	runner.actions[ActionGet] = []byte(`{"found":false}`)
	client, _ := newTestClient(runner, nil)

	_, _, err := client.Get(context.Background(), "k")
	require.ErrorContains(t, err, "without ok")
}
