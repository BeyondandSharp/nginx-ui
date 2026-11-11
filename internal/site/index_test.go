package site

import (
	"os"
	"path/filepath"
	"sort"
	"testing"

	"github.com/0xJacky/Nginx-UI/settings"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// useSiteTestConfRoot points the nginx configuration root at a temporary
// directory, so include resolution and the allowed-root check stay inside the
// test and never consult the host nginx installation.
func useSiteTestConfRoot(t *testing.T) string {
	t.Helper()

	root := t.TempDir()
	previous := settings.NginxSettings.ConfigDir
	settings.NginxSettings.ConfigDir = root
	t.Cleanup(func() { settings.NginxSettings.ConfigDir = previous })

	return root
}

// replaceSiteIncludeSeams installs an in-memory include filesystem.
func replaceSiteIncludeSeams(t *testing.T, stat func(string) (os.FileInfo, error), read func(string) ([]byte, error)) {
	t.Helper()

	previousStat, previousRead := siteIncludeStat, siteIncludeRead
	siteIncludeStat, siteIncludeRead = stat, read
	t.Cleanup(func() {
		siteIncludeStat, siteIncludeRead = previousStat, previousRead
	})
}

// sortedURLs returns the URL set in a stable order; ParseSiteURLs builds it
// from a map, so the order is not part of the contract.
func sortedURLs(urls []string) []string {
	sorted := append([]string(nil), urls...)
	sort.Strings(sorted)
	return sorted
}

func TestParseSiteURLsServerNamesAndListen(t *testing.T) {
	root := useSiteTestConfRoot(t)

	// Each block carries a nested location, the shape of a real site file. A
	// bare block pair is matched differently by the scanner's server-block
	// regex; that behaviour is unchanged by this extraction and is not the
	// point of this test.
	config := []byte(`
server {
    listen 80;
    server_name example.com www.example.com;
    location / {
        proxy_pass http://127.0.0.1:8080;
    }
}

server {
    listen 443 ssl;
    server_name secure.example.com;
    location / {
        proxy_pass http://127.0.0.1:8081;
    }
}

server {
    listen 8443 ssl;
    server_name alt.example.com;
    location / {
        proxy_pass http://127.0.0.1:8082;
    }
}
`)

	urls, err := ParseSiteURLs(filepath.Join(root, "sites-available", "example.com.conf"), config)
	require.NoError(t, err)
	assert.Equal(t, []string{
		"http://example.com",
		"http://www.example.com",
		"https://alt.example.com:8443",
		"https://secure.example.com",
	}, sortedURLs(urls))
}

func TestParseSiteURLsPrefersHTTPSForRedirect(t *testing.T) {
	root := useSiteTestConfRoot(t)

	config := []byte(`
server {
    listen 80;
    server_name redirect.example.com;
    return 301 https://$host$request_uri;
}
`)

	urls, err := ParseSiteURLs(filepath.Join(root, "sites-available", "redirect.conf"), config)
	require.NoError(t, err)
	assert.Equal(t, []string{"https://redirect.example.com"}, urls)
}

func TestParseSiteURLsSkipsPlaceholderServerNames(t *testing.T) {
	root := useSiteTestConfRoot(t)

	config := []byte(`
server {
    listen 80;
    server_name _;
}

server {
    listen 80;
    server_name localhost;
}

server {
    listen 80;
    server_name no-dot-host;
}
`)

	urls, err := ParseSiteURLs(filepath.Join(root, "sites-available", "placeholder.conf"), config)
	require.NoError(t, err)
	assert.Empty(t, urls)
}

func TestParseSiteURLsReadsListenFromInclude(t *testing.T) {
	root := useSiteTestConfRoot(t)
	configPath := filepath.Join(root, "sites-available", "include.conf")
	includePath := filepath.Join(root, "sites-available", "listen.conf")

	replaceSiteIncludeSeams(t,
		func(string) (os.FileInfo, error) { return nil, nil },
		func(path string) ([]byte, error) {
			require.Equal(t, includePath, path)
			return []byte("listen 9443 ssl;\n"), nil
		})

	config := []byte(`
server {
    server_name include.example.com;
    include listen.conf;
}
`)

	urls, err := ParseSiteURLs(configPath, config)
	require.NoError(t, err)
	assert.Equal(t, []string{"https://include.example.com:9443"}, urls)
}

func TestParseSiteURLsIgnoresWildcardInclude(t *testing.T) {
	root := useSiteTestConfRoot(t)

	// A wildcard include may expand to several files, so it is skipped and the
	// site keeps its default HTTP URL.
	replaceSiteIncludeSeams(t,
		func(string) (os.FileInfo, error) {
			t.Fatal("a wildcard include must not be resolved")
			return nil, nil
		},
		func(string) ([]byte, error) {
			t.Fatal("a wildcard include must not be read")
			return nil, nil
		})

	config := []byte(`
server {
    server_name wildcard.example.com;
    include snippets/*.conf;
}
`)

	urls, err := ParseSiteURLs(filepath.Join(root, "sites-available", "wildcard.conf"), config)
	require.NoError(t, err)
	assert.Equal(t, []string{"http://wildcard.example.com"}, urls)
}

// TestParseSiteURLsDoesNotTouchIndex pins the extraction contract: the parser
// is a pure function of the file content and never mutates the site index.
func TestParseSiteURLsDoesNotTouchIndex(t *testing.T) {
	root := useSiteTestConfRoot(t)

	const indexPath = "parser-untouched.conf"
	previous := IndexedSites
	IndexedSites = map[string]*Index{
		indexPath: {Path: indexPath, Urls: []string{"http://cached.example.com"}},
	}
	t.Cleanup(func() { IndexedSites = previous })

	config := []byte(`
server {
    listen 443 ssl;
    server_name parsed.example.com;
}
`)

	urls, err := ParseSiteURLs(filepath.Join(root, "sites-available", "parsed.conf"), config)
	require.NoError(t, err)
	assert.Equal(t, []string{"https://parsed.example.com"}, urls)

	cached := GetIndexedSite(indexPath)
	assert.Equal(t, indexPath, cached.Path)
	assert.Equal(t, []string{"http://cached.example.com"}, cached.Urls)
}

// TestScanForSiteStillUpdatesIndex keeps the cache behaviour of the scanner:
// it stores the parsed URLs and removes the entry when the file disappears.
func TestScanForSiteStillUpdatesIndex(t *testing.T) {
	root := useSiteTestConfRoot(t)
	configPath := filepath.Join(root, "sites-available", "scan.conf")

	config := []byte(`
server {
    listen 443 ssl;
    server_name scan.example.com;
}
`)

	require.NoError(t, scanForSite(configPath, config))
	indexed := GetIndexedSite("scan.conf")
	assert.Equal(t, configPath, indexed.Path)
	assert.Equal(t, []string{"https://scan.example.com"}, indexed.Urls)

	require.NoError(t, scanForSite(configPath, nil))
	assert.Empty(t, GetIndexedSite("scan.conf").Path)
}
