package nodeserver

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/nginx"
	"github.com/0xJacky/Nginx-UI/internal/siteurl"
	"github.com/uozi-tech/cosy/logger"
)

// ActionNavigationList lists the enabled site URLs of the node and probes each
// of them. It is the node-side source of the dashboard site navigation for a
// runtime node: the node owns the nginx tree, so it reads and probes locally
// instead of the controller filtering its own site-check feed by site ids.
const ActionNavigationList = "navigation.list"

// Probe status values of one navigation entry. They match the site-check
// status strings the dashboard already renders.
const (
	// NavigationStatusOnline reports a final status below 400.
	NavigationStatusOnline = "online"
	// NavigationStatusOffline reports a final status of 400 or above.
	NavigationStatusOffline = "offline"
	// NavigationStatusError reports a transport error, including a redirect
	// loop or a timeout.
	NavigationStatusError = "error"
)

const (
	// navigationProbeTimeout bounds one URL probe, so a slow site cannot hold
	// the module action.
	navigationProbeTimeout = 5 * time.Second
	// navigationMaxRedirects bounds the redirect chain one probe follows.
	navigationMaxRedirects = 3
	// navigationConcurrency bounds how many URLs are probed at once.
	navigationConcurrency = 4
	// navigationMaxBodyBytes bounds how much of a probe response is drained
	// before the connection is closed.
	navigationMaxBodyBytes = 1 << 20
)

// NavigationEntry is one probed site URL of the node navigation view.
type NavigationEntry struct {
	SiteName       string `json:"site_name"`
	Path           string `json:"path"`
	URL            string `json:"url"`
	Scheme         string `json:"scheme"`
	Host           string `json:"host"`
	Port           int    `json:"port"`
	StatusCode     int    `json:"status_code"`
	ResponseTimeMS int64  `json:"response_time_ms"`
	Status         string `json:"status"`
	LastChecked    int64  `json:"last_checked"`
	Error          string `json:"error,omitempty"`
}

// NavigationListResult is the navigation.list response.
type NavigationListResult struct {
	OK      bool              `json:"ok"`
	Entries []NavigationEntry `json:"entries"`
}

// NavigationProbe probes one URL and reports the final status code and the
// elapsed time. A transport error is returned as err. Tests inject a
// deterministic probe through navigationProbe.
type NavigationProbe func(ctx context.Context, rawURL string) (statusCode int, elapsed time.Duration, err error)

// navigationProbe is a variable so tests inject a fake probe without an HTTP
// server. Production uses newHTTPNavigationProbe.
var navigationProbe NavigationProbe = newHTTPNavigationProbe()

// navigationTarget is one site URL selected for probing, with the URL parts the
// controller mapping needs.
type navigationTarget struct {
	siteName string
	path     string
	rawURL   string
	scheme   string
	host     string
	port     int
}

// NavigationList reads the enabled site files of the node, parses their URLs
// with the shared siteurl rules and probes every URL. It reads the filesystem
// and the network only and never opens the node database.
//
// The probe is bounded: at most navigationConcurrency URLs are in flight, each
// probe has a navigationProbeTimeout deadline and follows at most
// navigationMaxRedirects redirects. A site file that cannot be read or parsed
// is skipped, matching the site-check collection, while an unprobeable URL is
// reported as an error entry.
func NavigationList(ctx context.Context, getenv func(string) string) (NavigationListResult, error) {
	if err := ctx.Err(); err != nil {
		return NavigationListResult{}, err
	}
	if err := loadSettings(getenv); err != nil {
		return NavigationListResult{}, fmt.Errorf("load node nginx layout: %w", err)
	}
	entries := probeNavigationTargets(ctx, navigationTargets(), navigationProbe)
	return NavigationListResult{OK: true, Entries: entries}, nil
}

// navigationTargets collects the enabled site URLs of the node in a stable
// order. A disabled site is not navigable, so it is skipped before its file is
// read.
func navigationTargets() []navigationTarget {
	confRoot := nginx.GetConfPath()
	inventory := appendPairedInventory(nil,
		nginx.GetConfPath("sites-available"), nginx.GetConfPath("sites-enabled"), "site")

	targets := make([]navigationTarget, 0, len(inventory))
	for _, entry := range inventory {
		if !entry.Enabled {
			continue
		}
		content, err := os.ReadFile(entry.Path)
		if err != nil {
			logger.Errorf("Failed to read site config %s for navigation: %v", entry.Path, err)
			continue
		}
		rawURLs, err := siteurl.ParseSiteURLs(content, siteurl.Options{
			ConfigPath: entry.Path,
			ConfRoot:   confRoot,
			// The node module runs on the node itself, so its include reader is
			// the local filesystem.
			Stat:     os.Stat,
			ReadFile: os.ReadFile,
		})
		if err != nil {
			logger.Errorf("Failed to parse site config %s for navigation: %v", entry.Path, err)
			continue
		}
		for _, rawURL := range rawURLs {
			target, ok := newNavigationTarget(entry.Name, entry.Path, rawURL)
			if !ok {
				continue
			}
			targets = append(targets, target)
		}
	}
	// ParseSiteURLs builds its result from a map, so the order is not defined.
	// Sort by site and URL to keep the node response deterministic.
	sort.SliceStable(targets, func(left, right int) bool {
		if targets[left].siteName != targets[right].siteName {
			return targets[left].siteName < targets[right].siteName
		}
		return targets[left].rawURL < targets[right].rawURL
	})
	return targets
}

// newNavigationTarget validates one parsed URL and extracts the parts the
// controller needs. An invalid or unsupported URL is skipped.
func newNavigationTarget(siteName, path, rawURL string) (navigationTarget, bool) {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return navigationTarget{}, false
	}
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return navigationTarget{}, false
	}
	scheme := strings.ToLower(parsed.Scheme)
	if scheme != "http" && scheme != "https" {
		return navigationTarget{}, false
	}
	host := parsed.Hostname()
	if host == "" {
		return navigationTarget{}, false
	}
	port := 80
	if scheme == "https" {
		port = 443
	}
	if rawPort := parsed.Port(); rawPort != "" {
		parsedPort, err := strconv.Atoi(rawPort)
		if err != nil || parsedPort < 1 || parsedPort > 65535 {
			return navigationTarget{}, false
		}
		port = parsedPort
	}
	return navigationTarget{
		siteName: siteName,
		path:     path,
		rawURL:   rawURL,
		scheme:   scheme,
		host:     host,
		port:     port,
	}, true
}

// probeNavigationTargets probes the targets with at most navigationConcurrency
// probes in flight. The result order matches the target order.
func probeNavigationTargets(ctx context.Context, targets []navigationTarget, probe NavigationProbe) []NavigationEntry {
	entries := make([]NavigationEntry, len(targets))
	if len(targets) == 0 || probe == nil {
		return entries
	}
	workers := navigationConcurrency
	if len(targets) < workers {
		workers = len(targets)
	}
	jobs := make(chan int)
	var wg sync.WaitGroup
	for worker := 0; worker < workers; worker++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for index := range jobs {
				entries[index] = probeNavigationTarget(ctx, targets[index], probe)
			}
		}()
	}
	for index := range targets {
		jobs <- index
	}
	close(jobs)
	wg.Wait()
	return entries
}

// probeNavigationTarget runs one probe and classifies its outcome.
func probeNavigationTarget(ctx context.Context, target navigationTarget, probe NavigationProbe) NavigationEntry {
	entry := NavigationEntry{
		SiteName: target.siteName,
		Path:     target.path,
		URL:      target.rawURL,
		Scheme:   target.scheme,
		Host:     target.host,
		Port:     target.port,
	}
	statusCode, elapsed, err := probe(ctx, target.rawURL)
	entry.ResponseTimeMS = elapsed.Milliseconds()
	entry.LastChecked = time.Now().Unix()
	switch {
	case err != nil:
		entry.Status = NavigationStatusError
		entry.Error = err.Error()
	case statusCode < 400:
		entry.Status = NavigationStatusOnline
		entry.StatusCode = statusCode
	default:
		entry.Status = NavigationStatusOffline
		entry.StatusCode = statusCode
	}
	return entry
}

// newHTTPNavigationProbe returns the production probe: one GET with a five
// second deadline and at most three redirects followed.
func newHTTPNavigationProbe() NavigationProbe {
	client := &http.Client{
		Timeout: navigationProbeTimeout,
		CheckRedirect: func(_ *http.Request, via []*http.Request) error {
			if len(via) >= navigationMaxRedirects {
				return fmt.Errorf("stopped after %d redirects", navigationMaxRedirects)
			}
			return nil
		},
	}
	return func(ctx context.Context, rawURL string) (int, time.Duration, error) {
		probeCtx, cancel := context.WithTimeout(ctx, navigationProbeTimeout)
		defer cancel()

		request, err := http.NewRequestWithContext(probeCtx, http.MethodGet, rawURL, nil)
		if err != nil {
			return 0, 0, err
		}
		started := time.Now()
		response, err := client.Do(request)
		elapsed := time.Since(started)
		if err != nil {
			return 0, elapsed, err
		}
		defer response.Body.Close()
		// Drain a bounded part of the body so the probe does not wait on an
		// unbounded response and the connection can be reused.
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, navigationMaxBodyBytes))
		return response.StatusCode, elapsed, nil
	}
}
