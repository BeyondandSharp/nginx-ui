package site

import (
	"path/filepath"
	"sync"

	"github.com/0xJacky/Nginx-UI/internal/cache"
	"github.com/0xJacky/Nginx-UI/internal/nginx"
	"github.com/0xJacky/Nginx-UI/internal/siteurl"
	"github.com/0xJacky/Nginx-UI/internal/upstream"
)

type Index struct {
	Path         string
	Content      string
	Urls         []string
	ProxyTargets []ProxyTarget
}

var (
	IndexedSites   = make(map[string]*Index)
	siteIndexMutex sync.RWMutex
)

func GetIndexedSite(path string) *Index {
	siteIndexMutex.RLock()
	defer siteIndexMutex.RUnlock()

	if site, ok := IndexedSites[path]; ok {
		return site
	}
	return &Index{}
}

// GetAllIndexedSites returns a snapshot copy of all indexed sites.
// This is safe for concurrent access as it holds the read lock while copying.
func GetAllIndexedSites() map[string]*Index {
	siteIndexMutex.RLock()
	defer siteIndexMutex.RUnlock()

	result := make(map[string]*Index, len(IndexedSites))
	for k, v := range IndexedSites {
		result[k] = v
	}
	return result
}

func init() {
	cache.RegisterCallback("site.scanForSite", scanForSite)
}

func scanForSite(configPath string, content []byte) error {
	// Handle file removal - clean up the index entry
	if len(content) == 0 {
		siteIndexMutex.Lock()
		delete(IndexedSites, filepath.Base(configPath))
		siteIndexMutex.Unlock()
		return nil
	}

	urls, err := ParseSiteURLs(configPath, content)
	if err != nil {
		return err
	}

	siteIndex := Index{
		Path:         configPath,
		Content:      string(content),
		Urls:         urls,
		ProxyTargets: upstream.ParseProxyTargetsFromRawContent(string(content)),
	}

	// Only store if we found valid URLs or proxy targets
	if len(siteIndex.Urls) > 0 || len(siteIndex.ProxyTargets) > 0 {
		siteIndexMutex.Lock()
		IndexedSites[filepath.Base(configPath)] = &siteIndex
		siteIndexMutex.Unlock()
	}

	return nil
}

// siteIncludeStat and siteIncludeRead resolve an include directive while
// parsing one site configuration. They default to the nginx target filesystem
// helpers; tests replace them to parse include content without a real
// filesystem.
var (
	siteIncludeStat = nginx.Stat
	siteIncludeRead = nginx.ReadFile
)

// ParseSiteURLs returns the URLs published by one site configuration file. It
// delegates to the neutral siteurl parser and supplies the controller's target
// filesystem helpers, so the site index keeps its behaviour without the parser
// depending on the cache or the database.
//
// configPath locates the configuration file: a relative include is resolved
// against its directory first and then against the nginx configuration root,
// and an include outside that root is ignored.
func ParseSiteURLs(configPath string, content []byte) ([]string, error) {
	return siteurl.ParseSiteURLs(content, siteurl.Options{
		ConfigPath: configPath,
		ConfRoot:   nginx.GetConfPath(),
		Stat:       siteIncludeStat,
		ReadFile:   siteIncludeRead,
	})
}
