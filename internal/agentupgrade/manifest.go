package agentupgrade

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	// ManifestFileName is the manifest a release directory must contain.
	ManifestFileName = "manifest.json"
	// ManifestSchema is the only manifest schema this controller understands.
	ManifestSchema = 1

	// Release channels. They mirror the upgrade channel of the local instance.
	ChannelStable     = "stable"
	ChannelPrerelease = "prerelease"
	ChannelDev        = "dev"

	// MinReleaseSize and MaxReleaseSize bound one agent binary. An agent is a
	// few megabytes; the range rejects an empty or absurdly large file before
	// it is pushed to the node.
	MinReleaseSize int64 = 1 << 20
	MaxReleaseSize int64 = 64 << 20

	// maxNotesBytes bounds the release notes read for the upgrade page.
	maxNotesBytes = 1 << 20
)

var (
	// versionPattern is the version shape the upgrade page accepts
	// (isUpgradeTarget in app/src/lib/upgrade.ts), including its lower case
	// only pre-release/build suffix. Suggested form:
	// v<upstream>+agent.<UTC stamp>. A version the page cannot name as a target
	// must never reach a node.
	versionPattern = regexp.MustCompile(`^v?\d+\.\d+\.\d+(-[0-9a-z.-]+)?(\+[0-9a-z.-]+)?$`)
	// sha256Pattern requires lower case hexadecimal: the agent compares the
	// digest as a string, and an upper case value would silently never match.
	sha256Pattern = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// Release is one entry of manifest.json: a build for one platform.
type Release struct {
	Version   string    `json:"version"`
	Channel   string    `json:"channel"`
	OS        string    `json:"os"`
	Arch      string    `json:"arch"`
	Variant   string    `json:"variant"`
	File      string    `json:"file"`
	Size      int64     `json:"size"`
	SHA256    string    `json:"sha256"`
	BuiltAt   time.Time `json:"built_at"`
	Commit    string    `json:"commit"`
	NotesFile string    `json:"notes_file"`
}

// Manifest is the parsed manifest.json.
type Manifest struct {
	Schema      int       `json:"schema"`
	GeneratedAt time.Time `json:"generated_at"`
	Releases    []Release `json:"releases"`
}

// Selection describes the release the controller is looking for. Channel is
// the page selection (empty means stable), Target an optional exact version,
// and OS/Arch/Variant the platform the agent reported.
type Selection struct {
	Channel string
	Target  string
	OS      string
	Arch    string
	Variant string
}

// Catalog wraps the release directory of the controller. It caches the parsed
// manifest by modification time and size, so editing manifest.json takes effect
// on the next request without a restart.
type Catalog struct {
	mu       sync.RWMutex
	dir      string
	manifest *Manifest
	modTime  time.Time
	size     int64
}

// catalogCache keeps one Catalog per release directory, so repeated requests
// reuse the parsed manifest instead of rereading it from disk.
var catalogCache = struct {
	sync.Mutex
	byDir map[string]*Catalog
}{byDir: make(map[string]*Catalog)}

// CatalogFor returns the shared catalog of dir. The empty directory yields a
// catalog that reports the missing configuration, which lets the API answer
// with the same clear error as a missing manifest.
func CatalogFor(dir string) *Catalog {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return &Catalog{}
	}
	key := dir
	if absolute, err := filepath.Abs(dir); err == nil {
		key = absolute
	}
	catalogCache.Lock()
	defer catalogCache.Unlock()
	if catalog, ok := catalogCache.byDir[key]; ok {
		return catalog
	}
	catalog := &Catalog{dir: key}
	catalogCache.byDir[key] = catalog
	return catalog
}

// NewCatalog returns an uncached catalog, used by tests that want a fresh
// manifest cache for one directory.
func NewCatalog(dir string) *Catalog {
	if strings.TrimSpace(dir) == "" {
		return &Catalog{}
	}
	if absolute, err := filepath.Abs(dir); err == nil {
		dir = absolute
	}
	return &Catalog{dir: dir}
}

// Dir is the release directory the catalog reads.
func (c *Catalog) Dir() string {
	if c == nil {
		return ""
	}
	return c.dir
}

// Manifest returns the parsed manifest, reloading it when the file changed.
// The returned value is a copy: a caller cannot mutate the cache.
func (c *Catalog) Manifest() (*Manifest, error) {
	if c == nil || strings.TrimSpace(c.dir) == "" {
		return nil, errReleaseDirNotConfigured()
	}

	path := filepath.Join(c.dir, ManifestFileName)
	info, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, errManifestMissing(c.dir)
	}
	if err != nil {
		return nil, errManifestUnreadable(c.dir, err)
	}
	if !info.Mode().IsRegular() {
		return nil, errManifestInvalid(c.dir, errors.New("the manifest is not a regular file"))
	}

	c.mu.RLock()
	cached := c.manifest
	fresh := cached != nil && c.modTime.Equal(info.ModTime()) && c.size == info.Size()
	c.mu.RUnlock()
	if fresh {
		return cloneManifest(cached), nil
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	// Another request may have reloaded the manifest while this one waited.
	if c.manifest != nil && c.modTime.Equal(info.ModTime()) && c.size == info.Size() {
		return cloneManifest(c.manifest), nil
	}

	file, err := os.Open(path)
	if err != nil {
		return nil, errManifestUnreadable(c.dir, err)
	}
	defer file.Close()
	// A manifest is a small JSON document; the limit stops a broken file from
	// exhausting memory.
	data, err := io.ReadAll(io.LimitReader(file, 8<<20))
	if err != nil {
		return nil, errManifestUnreadable(c.dir, err)
	}

	manifest := &Manifest{}
	if err := json.Unmarshal(data, manifest); err != nil {
		return nil, errManifestInvalid(c.dir, err)
	}
	if err := validateManifest(manifest, c.dir); err != nil {
		return nil, errManifestInvalid(c.dir, err)
	}

	c.manifest = manifest
	c.modTime = info.ModTime()
	c.size = info.Size()
	return cloneManifest(manifest), nil
}

// Resolve selects the release of one channel for the platform the agent
// reported. See design/certs-logs-upgrade.md §4.2.2.
func (c *Catalog) Resolve(selection Selection) (*Release, error) {
	manifest, err := c.Manifest()
	if err != nil {
		return nil, err
	}
	return SelectRelease(manifest.Releases, selection)
}

// Notes returns the markdown release notes of a release, or an empty string
// when the release has none. The notes are optional: a missing or unreadable
// notes file must not block an upgrade.
func (c *Catalog) Notes(release *Release) string {
	if c == nil || release == nil || strings.TrimSpace(release.NotesFile) == "" {
		return ""
	}
	path, err := resolveInside(c.dir, release.NotesFile)
	if err != nil {
		return ""
	}
	file, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxNotesBytes))
	if err != nil {
		return ""
	}
	return string(data)
}

// SelectRelease picks one release from a manifest. The algorithm is:
// os/arch/variant exact match, then channel, then an optional exact target
// version, otherwise the entry with the newest built_at.
func SelectRelease(releases []Release, selection Selection) (*Release, error) {
	channel, err := normalizeChannel(selection.Channel)
	if err != nil {
		return nil, err
	}

	platform := make([]Release, 0, len(releases))
	for _, release := range releases {
		if release.OS == selection.OS && release.Arch == selection.Arch && release.Variant == selection.Variant {
			platform = append(platform, release)
		}
	}
	if len(platform) == 0 {
		return nil, errPlatformMissing(selection.platformLabel())
	}

	channelMatches := make([]Release, 0, len(platform))
	for _, release := range platform {
		if release.Channel == channel {
			channelMatches = append(channelMatches, release)
		}
	}
	if len(channelMatches) == 0 {
		return nil, errChannelMissing(channel, selection.platformLabel(), strings.Join(availableChannels(platform), ", "))
	}

	if target := strings.TrimSpace(selection.Target); target != "" {
		for _, release := range channelMatches {
			if sameVersion(release.Version, target) {
				selected := release
				return &selected, nil
			}
		}
		return nil, errTargetMissing(target, selection.platformLabel())
	}

	// Newest build wins. The version is the tie breaker so two entries built at
	// the same second (possible in a fast test loop) still resolve
	// deterministically.
	sort.SliceStable(channelMatches, func(i, j int) bool {
		if !channelMatches[i].BuiltAt.Equal(channelMatches[j].BuiltAt) {
			return channelMatches[i].BuiltAt.After(channelMatches[j].BuiltAt)
		}
		return channelMatches[i].Version > channelMatches[j].Version
	})
	selected := channelMatches[0]
	return &selected, nil
}

// platformLabel is the human readable platform of a selection.
func (s Selection) platformLabel() string {
	label := s.OS + "/" + s.Arch
	if s.Variant != "" {
		label += "/" + s.Variant
	}
	return label
}

// normalizeChannel maps the empty page selection to stable and rejects an
// unknown one.
func normalizeChannel(channel string) (string, error) {
	switch strings.TrimSpace(channel) {
	case "", ChannelStable:
		return ChannelStable, nil
	case ChannelPrerelease:
		return ChannelPrerelease, nil
	case ChannelDev:
		return ChannelDev, nil
	default:
		return "", errUnknownChannel(channel)
	}
}

// availableChannels returns the sorted channel names present in candidates.
func availableChannels(candidates []Release) []string {
	seen := make(map[string]bool, 3)
	channels := make([]string, 0, 3)
	for _, release := range candidates {
		if seen[release.Channel] {
			continue
		}
		seen[release.Channel] = true
		channels = append(channels, release.Channel)
	}
	sort.Strings(channels)
	return channels
}

// sameVersion compares a manifest version with an upgrade target. The page
// sends the version it just listed, so an exact match is the common case; the
// leading "v" is optional because the frontend compares versions without it.
func sameVersion(a, b string) bool {
	a = strings.TrimSpace(a)
	b = strings.TrimSpace(b)
	if a == b {
		return true
	}
	return strings.TrimPrefix(a, "v") == strings.TrimPrefix(b, "v")
}

// validateManifest enforces the manifest contract. A single invalid entry
// rejects the whole manifest: pushing a binary whose digest or size was not
// validated is worse than refusing every upgrade.
func validateManifest(manifest *Manifest, dir string) error {
	if manifest.Schema != ManifestSchema {
		return fmt.Errorf("unsupported schema %d, the controller reads schema %d", manifest.Schema, ManifestSchema)
	}
	if len(manifest.Releases) == 0 {
		return errors.New("the manifest lists no releases")
	}
	for index, release := range manifest.Releases {
		if !versionPattern.MatchString(release.Version) {
			return fmt.Errorf("release %d has an invalid version %q", index, release.Version)
		}
		switch release.Channel {
		case ChannelStable, ChannelPrerelease, ChannelDev:
		default:
			return fmt.Errorf("release %s has an unknown channel %q", release.Version, release.Channel)
		}
		if strings.TrimSpace(release.OS) == "" || strings.TrimSpace(release.Arch) == "" {
			return fmt.Errorf("release %s does not name an os and an arch", release.Version)
		}
		if _, err := resolveInside(dir, release.File); err != nil {
			return fmt.Errorf("release %s: %w", release.Version, err)
		}
		if release.Size < MinReleaseSize || release.Size > MaxReleaseSize {
			return fmt.Errorf("release %s has size %d, outside %d..%d bytes",
				release.Version, release.Size, MinReleaseSize, MaxReleaseSize)
		}
		if !sha256Pattern.MatchString(release.SHA256) {
			return fmt.Errorf("release %s does not carry a lower case hexadecimal sha256", release.Version)
		}
		if release.NotesFile != "" {
			if _, err := resolveInside(dir, release.NotesFile); err != nil {
				return fmt.Errorf("release %s notes: %w", release.Version, err)
			}
		}
	}
	return nil
}

// resolveInside turns a manifest path into an absolute path below dir and
// refuses anything that escapes it. The check is deliberately redundant: an
// absolute path, any ".." segment and a cleaned path outside dir are all
// rejected.
func resolveInside(dir, rel string) (string, error) {
	rel = strings.TrimSpace(rel)
	if rel == "" {
		return "", errors.New("the path is empty")
	}
	if filepath.IsAbs(rel) {
		return "", errPathEscape(rel)
	}
	for _, part := range strings.Split(filepath.ToSlash(rel), "/") {
		if part == ".." {
			return "", errPathEscape(rel)
		}
	}
	cleaned := filepath.Clean(rel)
	if cleaned == "." || cleaned == ".." {
		return "", errPathEscape(rel)
	}
	full := filepath.Join(dir, cleaned)
	relative, err := filepath.Rel(dir, full)
	if err != nil {
		return "", errPathEscape(rel)
	}
	if relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return "", errPathEscape(rel)
	}
	return full, nil
}

// cloneManifest returns a copy with its own releases slice.
func cloneManifest(manifest *Manifest) *Manifest {
	if manifest == nil {
		return nil
	}
	copy := *manifest
	copy.Releases = append([]Release(nil), manifest.Releases...)
	return &copy
}
