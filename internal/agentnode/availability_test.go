package agentnode

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"testing"

	"github.com/0xJacky/Nginx-UI/settings"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// availabilityAgentFiles defines the targets the availability tests expect:
// servers of a managed group, an external group and a direct proxy_pass.
func availabilityAgentFiles() map[string]string {
	return map[string]string{
		"sites-available/luci":     luciSiteFile,
		"sites-available/direct":   "server {\n    location / {\n        proxy_pass http://10.0.0.9:1234;\n    }\n}\n",
		"conf.d/upstream-app.conf": "upstream app {\n    server 127.0.0.1:8080;\n    server unix:/run/php.sock;\n    server backend;\n}\n",
	}
}

func availabilityProbeResults() map[string]ProbeResult {
	return map[string]ProbeResult{
		"127.0.0.1:8080":     {Online: true, Latency: 1.25},
		"unix:/run/php.sock": {Online: false},
		"backend:80":         {Online: true, Latency: 0.5},
		"10.0.0.9:1234":      {Online: true, Latency: 3},
		"10.0.0.1:9000":      {Online: true, Latency: 2},
		"10.0.0.2:9000":      {Online: false},
	}
}

func TestAvailabilityCollectsTargetsAndMapsProbeResults(t *testing.T) {
	ResetAvailabilityCache()
	agent, server := newUpstreamFakeAgent(t, availabilityAgentFiles())
	agent.probeResults = availabilityProbeResults()
	node := newUpstreamTestNode(t, server.URL)
	ctx := context.Background()

	require.NoError(t, SetSocketEnabled(ctx, node.ID, "10.0.0.2:9000", false))

	snapshot, err := AvailabilityFor(ctx, node)
	require.NoError(t, err)

	// A proxy_pass that names a group defined in another file is a reference,
	// not a target of its own.
	assert.NotContains(t, snapshot.Results, "app:80")
	assert.Contains(t, snapshot.Results, "127.0.0.1:8080")
	assert.True(t, snapshot.Results["127.0.0.1:8080"].Online)
	assert.InDelta(t, float32(1.25), snapshot.Results["127.0.0.1:8080"].Latency, 0.001)
	assert.Contains(t, snapshot.Results, "unix:/run/php.sock")
	assert.False(t, snapshot.Results["unix:/run/php.sock"].Online)
	assert.Contains(t, snapshot.Results, "backend:80")
	assert.Contains(t, snapshot.Results, "10.0.0.9:1234")
	assert.NotContains(t, snapshot.Results, "10.0.0.2:9000", "a disabled socket is not probed")

	// The target count includes the disabled socket: the page still lists it.
	assert.Equal(t, 6, snapshot.TargetCount)
	assert.Len(t, snapshot.Targets, 6)
	assert.False(t, snapshot.LastUpdateTime.IsZero())

	probes := agent.probeRequests()
	require.Len(t, probes, 1)
	assert.ElementsMatch(t, []string{
		"127.0.0.1:8080", "unix:/run/php.sock", "backend:80", "10.0.0.9:1234", "10.0.0.1:9000",
	}, probes[0])

	// A second read inside the cache lifetime costs no probe.
	_, err = AvailabilityFor(ctx, node)
	require.NoError(t, err)
	assert.Len(t, agent.probeRequests(), 1)
}

func TestSocketListShowsSwitchesAndLastResults(t *testing.T) {
	ResetAvailabilityCache()
	agent, server := newUpstreamFakeAgent(t, availabilityAgentFiles())
	agent.probeResults = availabilityProbeResults()
	node := newUpstreamTestNode(t, server.URL)
	ctx := context.Background()

	require.NoError(t, SetSocketEnabled(ctx, node.ID, "10.0.0.2:9000", false))
	_, err := AvailabilityFor(ctx, node)
	require.NoError(t, err)

	list, globalEnabled, err := SocketListFor(ctx, node)
	require.NoError(t, err)
	assert.True(t, globalEnabled)
	require.Len(t, list, 6)

	bySocket := make(map[string]SocketStatus, len(list))
	for _, item := range list {
		bySocket[item.Socket] = item
	}

	app := bySocket["127.0.0.1:8080"]
	assert.Equal(t, "app", app.UpstreamName)
	assert.True(t, app.Enabled)
	require.NotNil(t, app.Status)
	assert.True(t, app.Status.Online)
	assert.NotEmpty(t, app.LastCheck)

	assert.Equal(t, "app", bySocket["unix:/run/php.sock"].UpstreamName)
	assert.Equal(t, "10.0.0.9:1234", bySocket["10.0.0.9:1234"].Socket)
	assert.Empty(t, bySocket["10.0.0.9:1234"].UpstreamName)

	disabled := bySocket["10.0.0.2:9000"]
	assert.False(t, disabled.Enabled)
	assert.Nil(t, disabled.Status, "a disabled socket has no probe result")
}

func TestSocketListWithoutSnapshotHasNoStatus(t *testing.T) {
	ResetAvailabilityCache()
	_, server := newUpstreamFakeAgent(t, availabilityAgentFiles())
	node := newUpstreamTestNode(t, server.URL)

	list, _, err := SocketListFor(context.Background(), node)
	require.NoError(t, err)
	require.NotEmpty(t, list)
	for _, item := range list {
		assert.Nil(t, item.Status)
		assert.Empty(t, item.LastCheck)
	}
}

func TestAvailabilityMapsProbeFailure(t *testing.T) {
	ResetAvailabilityCache()
	agent, server := newUpstreamFakeAgent(t, availabilityAgentFiles())
	agent.probeStatus = http.StatusServiceUnavailable
	agent.probeBody = `{"message":"another apply is running"}`
	node := newUpstreamTestNode(t, server.URL)

	_, err := AvailabilityFor(context.Background(), node)
	requireAgentError(t, err, http.StatusServiceUnavailable, "another apply is running")
}

func TestAvailabilityMapsUnreachableAgent(t *testing.T) {
	ResetAvailabilityCache()
	_, server := newUpstreamFakeAgent(t, availabilityAgentFiles())
	node := newUpstreamTestNode(t, server.URL)
	server.Close()

	_, err := AvailabilityFor(context.Background(), node)
	requireAgentError(t, err, http.StatusBadGateway, "is unreachable")
}

func TestUpstreamHealthCheckUsesControllerSetting(t *testing.T) {
	previous := *settings.UpstreamCheckSettings
	t.Cleanup(func() { *settings.UpstreamCheckSettings = previous })

	settings.UpstreamCheckSettings.Enabled = false
	settings.UpstreamCheckSettings.IntervalSeconds = 42
	enabled, interval := UpstreamHealthCheck()
	assert.False(t, enabled)
	assert.Equal(t, 42, interval)

	settings.UpstreamCheckSettings.Enabled = true
	enabled, _ = UpstreamHealthCheck()
	assert.True(t, enabled)
}

func TestAvailabilityCacheReset(t *testing.T) {
	ResetAvailabilityCache()
	agent, server := newUpstreamFakeAgent(t, availabilityAgentFiles())
	agent.probeResults = availabilityProbeResults()
	node := newUpstreamTestNode(t, server.URL)
	ctx := context.Background()

	_, err := AvailabilityFor(ctx, node)
	require.NoError(t, err)
	require.Len(t, agent.probeRequests(), 1)

	ResetAvailabilityCache()
	_, ok := CachedAvailability(node.ID)
	assert.False(t, ok)

	_, err = AvailabilityFor(ctx, node)
	require.NoError(t, err)
	assert.Len(t, agent.probeRequests(), 2)
}

// TestAvailabilityConcurrentReaders exercises the shared snapshot and cache
// under concurrent HTTP and WebSocket style callers. It is the regression
// guard for the push loop: a snapshot must be published immutable and every
// cache read must go through the mutex.
func TestAvailabilityConcurrentReaders(t *testing.T) {
	ResetAvailabilityCache()
	agent, server := newUpstreamFakeAgent(t, availabilityAgentFiles())
	agent.probeResults = availabilityProbeResults()
	node := newUpstreamTestNode(t, server.URL)
	ctx := context.Background()

	var wg sync.WaitGroup
	failures := make(chan error, 16)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 4; j++ {
				snapshot, err := AvailabilityFor(ctx, node)
				if err != nil {
					failures <- err
					return
				}
				if status, ok := snapshot.Results["127.0.0.1:8080"]; !ok || !status.Online {
					failures <- errors.New("the published snapshot lost the probed result")
					return
				}
				if _, ok := CachedAvailability(node.ID); !ok {
					failures <- errors.New("the snapshot was not cached")
					return
				}
			}
		}()
	}
	wg.Wait()
	close(failures)
	for err := range failures {
		t.Error(err)
	}

	// The socket list runs once, outside the concurrent phase: it queries the
	// per-socket switch row for every target, and the shared-cache in-memory
	// test database locks a table under concurrent readers. That is a test
	// database limitation, not a controller one, and the concurrency this test
	// guards is the snapshot and cache path above.
	list, _, err := SocketListFor(ctx, node)
	require.NoError(t, err)
	assert.NotEmpty(t, list)

	probes := agent.probeRequests()
	assert.NotEmpty(t, probes)
	assert.LessOrEqual(t, len(probes), 8, "the cache and singleflight must bound the probes")
}
