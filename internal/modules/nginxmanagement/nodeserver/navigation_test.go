package nodeserver

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// replaceNavigationProbe installs a deterministic probe for one test.
func replaceNavigationProbe(t *testing.T, probe NavigationProbe) {
	t.Helper()
	previous := navigationProbe
	navigationProbe = probe
	t.Cleanup(func() { navigationProbe = previous })
}

// addNavigationSite writes one site file and optionally enables it.
func addNavigationSite(t *testing.T, fixture *nodeFixture, name, content string, enabled bool) string {
	t.Helper()
	path := filepath.Join(fixture.nginxDir, "sites-available", name)
	require.NoError(t, os.WriteFile(path, []byte(content), 0o644))
	if enabled {
		require.NoError(t, os.Symlink(
			filepath.Join("..", "sites-available", name),
			filepath.Join(fixture.nginxDir, "sites-enabled", name),
		))
	}
	return path
}

// navigationEntryByURL indexes the result by URL.
func navigationEntryByURL(entries []NavigationEntry) map[string]NavigationEntry {
	byURL := make(map[string]NavigationEntry, len(entries))
	for _, entry := range entries {
		byURL[entry.URL] = entry
	}
	return byURL
}

func TestNavigationListProbesEnabledSites(t *testing.T) {
	fixture := newNodeFixture(t)
	secondPath := addNavigationSite(t, fixture, "second.example",
		"server {\n    listen 443 ssl;\n    server_name second.example.com;\n}\n", true)
	addNavigationSite(t, fixture, "disabled.example",
		"server {\n    listen 8080;\n    server_name disabled.example.com;\n}\n", false)

	var probeMu sync.Mutex
	var probed []string
	replaceNavigationProbe(t, func(_ context.Context, rawURL string) (int, time.Duration, error) {
		probeMu.Lock()
		probed = append(probed, rawURL)
		probeMu.Unlock()
		if rawURL == "http://example.com" {
			return http.StatusOK, 5 * time.Millisecond, nil
		}
		return http.StatusServiceUnavailable, 7 * time.Millisecond, nil
	})

	result, err := NavigationList(context.Background(), fixture.getenv)
	require.NoError(t, err)
	require.True(t, result.OK)
	require.Len(t, result.Entries, 2, "only enabled sites are probed: %v", result.Entries)
	require.ElementsMatch(t, []string{"http://example.com", "https://second.example.com"}, probed)

	entries := navigationEntryByURL(result.Entries)
	online := entries["http://example.com"]
	require.Equal(t, "example.com", online.SiteName)
	require.Equal(t, filepath.Join(fixture.nginxDir, "sites-available", "example.com"), online.Path)
	require.Equal(t, "http", online.Scheme)
	require.Equal(t, "example.com", online.Host)
	require.Equal(t, 80, online.Port)
	require.Equal(t, NavigationStatusOnline, online.Status)
	require.Equal(t, http.StatusOK, online.StatusCode)
	require.Equal(t, int64(5), online.ResponseTimeMS)
	require.Greater(t, online.LastChecked, int64(0))
	require.Empty(t, online.Error)

	offline := entries["https://second.example.com"]
	require.Equal(t, "second.example", offline.SiteName)
	require.Equal(t, secondPath, offline.Path)
	require.Equal(t, "https", offline.Scheme)
	require.Equal(t, "second.example.com", offline.Host)
	require.Equal(t, 443, offline.Port)
	require.Equal(t, NavigationStatusOffline, offline.Status)
	require.Equal(t, http.StatusServiceUnavailable, offline.StatusCode)
	require.Equal(t, int64(7), offline.ResponseTimeMS)

	// NavigationList is sorted by site name, then URL.
	require.Equal(t, "example.com", result.Entries[0].SiteName)
	require.Equal(t, "second.example", result.Entries[1].SiteName)
}

func TestNavigationListClassifiesProbeErrors(t *testing.T) {
	fixture := newNodeFixture(t)
	addNavigationSite(t, fixture, "error.example",
		"server {\n    listen 80;\n    server_name error.example.com;\n}\n", true)

	replaceNavigationProbe(t, func(_ context.Context, rawURL string) (int, time.Duration, error) {
		if rawURL == "http://error.example.com" {
			return 0, 3 * time.Millisecond, errors.New("dial tcp 127.0.0.1:80: connect: connection refused")
		}
		return http.StatusBadGateway, 2 * time.Millisecond, nil
	})

	result, err := NavigationList(context.Background(), fixture.getenv)
	require.NoError(t, err)

	entries := navigationEntryByURL(result.Entries)
	failed := entries["http://error.example.com"]
	require.Equal(t, NavigationStatusError, failed.Status)
	require.Zero(t, failed.StatusCode)
	require.Equal(t, int64(3), failed.ResponseTimeMS)
	require.Contains(t, failed.Error, "connection refused")

	offline := entries["http://example.com"]
	require.Equal(t, NavigationStatusOffline, offline.Status)
	require.Equal(t, http.StatusBadGateway, offline.StatusCode)
	require.Empty(t, offline.Error)
}

func TestNavigationListMissingTreeIsEmpty(t *testing.T) {
	fixture := newNodeFixture(t)
	// An unresolvable nginx layout keeps the read empty rather than falling
	// back to another source; the empty tree is a valid empty navigation.
	env := map[string]string{"NGINX_CONFIG_DIR": filepath.Join(fixture.base, "missing")}
	replaceNavigationProbe(t, func(context.Context, string) (int, time.Duration, error) {
		t.Fatal("no URL must be probed for a missing nginx tree")
		return 0, 0, nil
	})

	result, err := NavigationList(context.Background(), func(key string) string { return env[key] })
	require.NoError(t, err)
	require.True(t, result.OK)
	require.Empty(t, result.Entries)
}

func TestNavigationListBoundsProbeConcurrency(t *testing.T) {
	fixture := newNodeFixture(t)
	for index := 0; index < 8; index++ {
		name := "concurrency-" + string(rune('a'+index)) + ".example"
		addNavigationSite(t, fixture, name,
			"server {\n    listen 80;\n    server_name "+name+".com;\n}\n", true)
	}

	var inFlight, maxInFlight int32
	started := make(chan struct{}, 8)
	release := make(chan struct{})
	replaceNavigationProbe(t, func(context.Context, string) (int, time.Duration, error) {
		current := atomic.AddInt32(&inFlight, 1)
		for {
			maximum := atomic.LoadInt32(&maxInFlight)
			if current <= maximum || atomic.CompareAndSwapInt32(&maxInFlight, maximum, current) {
				break
			}
		}
		started <- struct{}{}
		<-release
		atomic.AddInt32(&inFlight, -1)
		return http.StatusOK, 0, nil
	})

	done := make(chan struct{})
	var result NavigationListResult
	var err error
	go func() {
		result, err = NavigationList(context.Background(), fixture.getenv)
		close(done)
	}()

	for index := 0; index < navigationConcurrency; index++ {
		<-started
	}
	select {
	case <-started:
		t.Fatalf("more than %d probes ran concurrently", navigationConcurrency)
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	<-done

	require.NoError(t, err)
	require.Len(t, result.Entries, 9, "one URL per server block plus the fixture site")
	require.Equal(t, int32(navigationConcurrency), atomic.LoadInt32(&maxInFlight))
	for _, entry := range result.Entries {
		require.Equal(t, NavigationStatusOnline, entry.Status)
	}
}

func TestNewNavigationTargetSkipsInvalidURLs(t *testing.T) {
	for _, rawURL := range []string{
		"",
		"   ",
		"not-a-url",
		"http://",
		"ftp://example.com",
		"http://example.com:99999",
	} {
		_, ok := newNavigationTarget("site", "/path", rawURL)
		require.False(t, ok, "URL %q must be skipped", rawURL)
	}

	target, ok := newNavigationTarget("site", "/path", "https://example.com:8443")
	require.True(t, ok)
	require.Equal(t, "site", target.siteName)
	require.Equal(t, "/path", target.path)
	require.Equal(t, "https", target.scheme)
	require.Equal(t, "example.com", target.host)
	require.Equal(t, 8443, target.port)

	target, ok = newNavigationTarget("site", "/path", "http://example.com")
	require.True(t, ok)
	require.Equal(t, 80, target.port)
}

func TestHTTPNavigationProbeReportsStatus(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTeapot)
	}))
	defer server.Close()

	code, elapsed, err := newHTTPNavigationProbe()(context.Background(), server.URL)
	require.NoError(t, err)
	require.Equal(t, http.StatusTeapot, code)
	require.GreaterOrEqual(t, elapsed, time.Duration(0))
}

func TestHTTPNavigationProbeLimitsRedirects(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/redirect", http.StatusFound)
	}))
	defer server.Close()

	_, _, err := newHTTPNavigationProbe()(context.Background(), server.URL+"/redirect")
	require.Error(t, err)
	require.Contains(t, err.Error(), "stopped after 3 redirects")
}

func TestHTTPNavigationProbeRespectsCancelledContext(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, _, err := newHTTPNavigationProbe()(ctx, server.URL)
	require.Error(t, err)
	require.ErrorIs(t, err, context.Canceled)
}
