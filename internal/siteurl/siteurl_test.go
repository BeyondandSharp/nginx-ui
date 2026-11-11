package siteurl

import (
	"os"
	"path/filepath"
	"sort"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// sortedURLs returns the URL set in a stable order; ParseSiteURLs builds it
// from a map, so the order is not part of the contract.
func sortedURLs(urls []string) []string {
	sorted := append([]string(nil), urls...)
	sort.Strings(sorted)
	return sorted
}

// testConfigDir returns a temporary nginx configuration tree whose
// sites-available directory holds the configuration under test.
func testConfigDir(t *testing.T) (root string, availableDir string) {
	t.Helper()
	root = t.TempDir()
	availableDir = filepath.Join(root, "sites-available")
	require.NoError(t, os.MkdirAll(availableDir, 0o755))
	return root, availableDir
}

func TestParseSiteURLsServerNamesAndListen(t *testing.T) {
	root, availableDir := testConfigDir(t)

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

	urls, err := ParseSiteURLs(config, Options{
		ConfigPath: filepath.Join(availableDir, "example.com.conf"),
		ConfRoot:   root,
	})
	require.NoError(t, err)
	assert.Equal(t, []string{
		"http://example.com",
		"http://www.example.com",
		"https://alt.example.com:8443",
		"https://secure.example.com",
	}, sortedURLs(urls))
}

func TestParseSiteURLsPrefersHTTPSForRedirect(t *testing.T) {
	root, availableDir := testConfigDir(t)

	config := []byte(`
server {
    listen 80;
    server_name redirect.example.com;
    return 301 https://$host$request_uri;
}
`)

	urls, err := ParseSiteURLs(config, Options{
		ConfigPath: filepath.Join(availableDir, "redirect.conf"),
		ConfRoot:   root,
	})
	require.NoError(t, err)
	assert.Equal(t, []string{"https://redirect.example.com"}, urls)
}

func TestParseSiteURLsSkipsPlaceholderServerNames(t *testing.T) {
	root, availableDir := testConfigDir(t)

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

	urls, err := ParseSiteURLs(config, Options{
		ConfigPath: filepath.Join(availableDir, "placeholder.conf"),
		ConfRoot:   root,
	})
	require.NoError(t, err)
	assert.Empty(t, urls)
}

func TestParseSiteURLsReadsListenFromInclude(t *testing.T) {
	root, availableDir := testConfigDir(t)
	includePath := filepath.Join(availableDir, "listen.conf")

	options := Options{
		ConfigPath: filepath.Join(availableDir, "include.conf"),
		ConfRoot:   root,
		Stat:       func(string) (os.FileInfo, error) { return nil, nil },
		ReadFile: func(path string) ([]byte, error) {
			require.Equal(t, includePath, path)
			return []byte("listen 9443 ssl;\n"), nil
		},
	}
	config := []byte(`
server {
    server_name include.example.com;
    include listen.conf;
}
`)

	urls, err := ParseSiteURLs(config, options)
	require.NoError(t, err)
	assert.Equal(t, []string{"https://include.example.com:9443"}, urls)
}

func TestParseSiteURLsIgnoresWildcardInclude(t *testing.T) {
	root, availableDir := testConfigDir(t)

	options := Options{
		ConfigPath: filepath.Join(availableDir, "wildcard.conf"),
		ConfRoot:   root,
		Stat: func(string) (os.FileInfo, error) {
			t.Fatal("a wildcard include must not be resolved")
			return nil, nil
		},
		ReadFile: func(string) ([]byte, error) {
			t.Fatal("a wildcard include must not be read")
			return nil, nil
		},
	}
	config := []byte(`
server {
    server_name wildcard.example.com;
    include snippets/*.conf;
}
`)

	urls, err := ParseSiteURLs(config, options)
	require.NoError(t, err)
	assert.Equal(t, []string{"http://wildcard.example.com"}, urls)
}

func TestParseSiteURLsSkipsIncludeWithoutReaders(t *testing.T) {
	root, availableDir := testConfigDir(t)

	config := []byte(`
server {
    server_name noreader.example.com;
    include listen.conf;
}
`)

	urls, err := ParseSiteURLs(config, Options{
		ConfigPath: filepath.Join(availableDir, "noreader.conf"),
		ConfRoot:   root,
	})
	require.NoError(t, err)
	assert.Equal(t, []string{"http://noreader.example.com"}, urls)
}

func TestParseSiteURLsBlocksIncludeOutsideConfRoot(t *testing.T) {
	root, availableDir := testConfigDir(t)

	options := Options{
		ConfigPath: filepath.Join(availableDir, "outside.conf"),
		ConfRoot:   root,
		Stat:       func(string) (os.FileInfo, error) { return nil, nil },
		ReadFile: func(string) ([]byte, error) {
			t.Fatal("an include outside the configuration root must not be read")
			return nil, nil
		},
	}
	config := []byte(`
server {
    server_name outside.example.com;
    include ../../outside.conf;
}
`)

	urls, err := ParseSiteURLs(config, options)
	require.NoError(t, err)
	assert.Equal(t, []string{"http://outside.example.com"}, urls)
}

func TestParseSiteURLsDefaultsToHTTPWhenListenIsMissing(t *testing.T) {
	root, availableDir := testConfigDir(t)

	config := []byte(`
server {
    server_name nolisten.example.com;
}
`)

	urls, err := ParseSiteURLs(config, Options{
		ConfigPath: filepath.Join(availableDir, "nolisten.conf"),
		ConfRoot:   root,
	})
	require.NoError(t, err)
	assert.Equal(t, []string{"http://nolisten.example.com"}, urls)
}

func TestParseSiteURLsIgnoresEmptyContent(t *testing.T) {
	root, availableDir := testConfigDir(t)

	urls, err := ParseSiteURLs(nil, Options{
		ConfigPath: filepath.Join(availableDir, "empty.conf"),
		ConfRoot:   root,
	})
	require.NoError(t, err)
	assert.Empty(t, urls)
}
