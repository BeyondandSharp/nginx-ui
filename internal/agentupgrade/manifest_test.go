package agentupgrade

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// releaseEntry builds a manifest entry for the selection tests. The fields the
// selection does not use are still filled so a stray validation of the fixture
// would not mask a bug.
func releaseEntry(version, channel, osName, arch, variant string, builtAt time.Time) Release {
	return Release{
		Version: version,
		Channel: channel,
		OS:      osName,
		Arch:    arch,
		Variant: variant,
		File:    "nginx-ui-agent-" + osName + "-" + arch,
		Size:    MinReleaseSize,
		SHA256:  strings.Repeat("a", 64),
		BuiltAt: builtAt,
	}
}

func TestSelectRelease(t *testing.T) {
	builtAt := func(day int) time.Time {
		return time.Date(2026, time.December, day, 12, 0, 0, 0, time.UTC)
	}
	releases := []Release{
		releaseEntry("v3.0.1+agent.202612010900", ChannelStable, "linux", "arm64", "", builtAt(1)),
		releaseEntry("v3.0.2+agent.202612020900", ChannelStable, "linux", "arm64", "", builtAt(2)),
		releaseEntry("v3.0.3+agent.202612030900", ChannelDev, "linux", "arm64", "", builtAt(3)),
		releaseEntry("v3.0.4+agent.202612040900", ChannelPrerelease, "linux", "arm64", "", builtAt(4)),
		releaseEntry("v3.0.9+agent.202612090900", ChannelStable, "linux", "amd64", "", builtAt(9)),
		releaseEntry("v3.1.0+agent.202612050900", ChannelStable, "linux", "arm", "v7", builtAt(5)),
		releaseEntry("v3.1.1+agent.202612060900", ChannelStable, "linux", "arm", "v6", builtAt(6)),
	}

	t.Run("newest stable build of the platform", func(t *testing.T) {
		selected, err := SelectRelease(releases, Selection{OS: "linux", Arch: "arm64"})
		require.NoError(t, err)
		assert.Equal(t, "v3.0.2+agent.202612020900", selected.Version)
	})

	t.Run("channel narrows the candidates", func(t *testing.T) {
		selected, err := SelectRelease(releases, Selection{Channel: ChannelDev, OS: "linux", Arch: "arm64"})
		require.NoError(t, err)
		assert.Equal(t, "v3.0.3+agent.202612030900", selected.Version)

		selected, err = SelectRelease(releases, Selection{Channel: ChannelPrerelease, OS: "linux", Arch: "arm64"})
		require.NoError(t, err)
		assert.Equal(t, "v3.0.4+agent.202612040900", selected.Version)
	})

	t.Run("empty channel means stable", func(t *testing.T) {
		selected, err := SelectRelease(releases, Selection{Channel: "", OS: "linux", Arch: "arm64"})
		require.NoError(t, err)
		assert.Equal(t, "v3.0.2+agent.202612020900", selected.Version)
	})

	t.Run("explicit target selects an older build", func(t *testing.T) {
		selected, err := SelectRelease(releases, Selection{
			OS: "linux", Arch: "arm64", Target: "v3.0.1+agent.202612010900",
		})
		require.NoError(t, err)
		assert.Equal(t, "v3.0.1+agent.202612010900", selected.Version)
	})

	t.Run("target without the leading v matches", func(t *testing.T) {
		selected, err := SelectRelease(releases, Selection{
			OS: "linux", Arch: "arm64", Target: "3.0.1+agent.202612010900",
		})
		require.NoError(t, err)
		assert.Equal(t, "v3.0.1+agent.202612010900", selected.Version)
	})

	t.Run("variant separates 32 bit arm ABIs", func(t *testing.T) {
		selected, err := SelectRelease(releases, Selection{OS: "linux", Arch: "arm", Variant: "v7"})
		require.NoError(t, err)
		assert.Equal(t, "v3.1.0+agent.202612050900", selected.Version)

		selected, err = SelectRelease(releases, Selection{OS: "linux", Arch: "arm", Variant: "v6"})
		require.NoError(t, err)
		assert.Equal(t, "v3.1.1+agent.202612060900", selected.Version)
	})

	t.Run("unsupported platform", func(t *testing.T) {
		_, err := SelectRelease(releases, Selection{OS: "linux", Arch: "riscv64"})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "targets linux/riscv64")
	})

	t.Run("platform known but channel missing", func(t *testing.T) {
		_, err := SelectRelease(releases,
			Selection{Channel: ChannelDev, OS: "linux", Arch: "amd64"})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "no dev agent release")
		assert.Contains(t, err.Error(), "available channels: stable")
	})

	t.Run("unknown channel", func(t *testing.T) {
		_, err := SelectRelease(releases, Selection{Channel: "nightly", OS: "linux", Arch: "arm64"})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "nightly")
	})

	t.Run("target missing", func(t *testing.T) {
		_, err := SelectRelease(releases, Selection{
			OS: "linux", Arch: "arm64", Target: "v9.9.9",
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "v9.9.9")
	})
}

// manifestMap is the JSON body used by the manifest tests. It is a map so a
// test can corrupt exactly one field.
func manifestMap(entries ...map[string]any) map[string]any {
	return map[string]any{
		"schema":       ManifestSchema,
		"generated_at": "2026-12-05T12:00:00Z",
		"releases":     entries,
	}
}

func validEntry() map[string]any {
	return map[string]any{
		"version":    "v3.0.6+agent.202612051200",
		"channel":    ChannelStable,
		"os":         "linux",
		"arch":       "arm64",
		"variant":    "",
		"file":       "nginx-ui-agent-linux-arm64",
		"size":       MinReleaseSize,
		"sha256":     strings.Repeat("a", 64),
		"built_at":   "2026-12-05T11:58:00Z",
		"commit":     "acc78497",
		"notes_file": "notes/v3.0.6+agent.202612051200.md",
	}
}

func writeManifestFile(t *testing.T, dir string, manifest map[string]any) string {
	t.Helper()
	data, err := json.MarshalIndent(manifest, "", "  ")
	require.NoError(t, err)
	path := filepath.Join(dir, ManifestFileName)
	require.NoError(t, os.WriteFile(path, data, 0o644))
	return path
}

func writeReleaseBinary(t *testing.T, dir, name string, size int64) []byte {
	t.Helper()
	content := make([]byte, size)
	for index := range content {
		content[index] = byte(index % 251)
	}
	require.NoError(t, os.WriteFile(filepath.Join(dir, name), content, 0o755))
	return content
}

func TestManifestParsesAndSelects(t *testing.T) {
	dir := t.TempDir()
	writeReleaseBinary(t, dir, "nginx-ui-agent-linux-arm64", MinReleaseSize)
	writeManifestFile(t, dir, manifestMap(validEntry()))

	catalog := NewCatalog(dir)
	manifest, err := catalog.Manifest()
	require.NoError(t, err)
	require.Len(t, manifest.Releases, 1)
	assert.Equal(t, ManifestSchema, manifest.Schema)
	assert.Equal(t, "v3.0.6+agent.202612051200", manifest.Releases[0].Version)
	assert.Equal(t, 2026, manifest.Releases[0].BuiltAt.Year())

	selected, err := catalog.Resolve(Selection{OS: "linux", Arch: "arm64"})
	require.NoError(t, err)
	assert.Equal(t, "nginx-ui-agent-linux-arm64", selected.File)
}

func TestManifestReloadsWhenTheFileChanges(t *testing.T) {
	dir := t.TempDir()
	writeReleaseBinary(t, dir, "nginx-ui-agent-linux-arm64", MinReleaseSize)
	first := validEntry()
	writeManifestFile(t, dir, manifestMap(first))

	catalog := NewCatalog(dir)
	selected, err := catalog.Resolve(Selection{OS: "linux", Arch: "arm64"})
	require.NoError(t, err)
	assert.Equal(t, "v3.0.6+agent.202612051200", selected.Version)

	second := validEntry()
	second["version"] = "v3.0.7+agent.202612060900"
	second["built_at"] = "2026-12-06T09:00:00Z"
	path := writeManifestFile(t, dir, manifestMap(second))
	// A coarse file system timestamp must not hide the change.
	future := time.Now().Add(2 * time.Second)
	require.NoError(t, os.Chtimes(path, future, future))

	selected, err = catalog.Resolve(Selection{OS: "linux", Arch: "arm64"})
	require.NoError(t, err)
	assert.Equal(t, "v3.0.7+agent.202612060900", selected.Version)
}

func TestManifestValidation(t *testing.T) {
	tests := []struct {
		name        string
		mutate      func(map[string]any)
		wantMessage string
	}{
		{
			name:        "schema",
			mutate:      func(m map[string]any) { m["schema"] = 2 },
			wantMessage: "unsupported schema",
		},
		{
			name:        "no releases",
			mutate:      func(m map[string]any) { m["releases"] = []any{} },
			wantMessage: "lists no releases",
		},
		{
			name:        "version",
			mutate:      func(m map[string]any) { entry(m)["version"] = "nightly" },
			wantMessage: "invalid version",
		},
		{
			name:        "upper case version suffix",
			mutate:      func(m map[string]any) { entry(m)["version"] = "v1.2.3+Agent.1" },
			wantMessage: "invalid version",
		},
		{
			name:        "channel",
			mutate:      func(m map[string]any) { entry(m)["channel"] = "nightly" },
			wantMessage: "unknown channel",
		},
		{
			name:        "platform",
			mutate:      func(m map[string]any) { delete(entry(m), "arch") },
			wantMessage: "does not name an os and an arch",
		},
		{
			name:        "absolute file",
			mutate:      func(m map[string]any) { entry(m)["file"] = "/etc/passwd" },
			wantMessage: "must be a relative path",
		},
		{
			name:        "parent segment",
			mutate:      func(m map[string]any) { entry(m)["file"] = "../nginx-ui-agent" },
			wantMessage: "must not contain '..'",
		},
		{
			name:        "escaping notes file",
			mutate:      func(m map[string]any) { entry(m)["notes_file"] = "../../notes.md" },
			wantMessage: "must not contain '..'",
		},
		{
			name:        "size too small",
			mutate:      func(m map[string]any) { entry(m)["size"] = MinReleaseSize - 1 },
			wantMessage: "outside",
		},
		{
			name:        "size too large",
			mutate:      func(m map[string]any) { entry(m)["size"] = MaxReleaseSize + 1 },
			wantMessage: "outside",
		},
		{
			name:        "digest shape",
			mutate:      func(m map[string]any) { entry(m)["sha256"] = strings.Repeat("A", 64) },
			wantMessage: "lower case hexadecimal sha256",
		},
		{
			name:        "digest length",
			mutate:      func(m map[string]any) { entry(m)["sha256"] = "abc" },
			wantMessage: "lower case hexadecimal sha256",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			manifest := manifestMap(validEntry())
			test.mutate(manifest)
			writeManifestFile(t, dir, manifest)

			_, err := NewCatalog(dir).Manifest()
			require.Error(t, err)
			assert.Contains(t, err.Error(), test.wantMessage)

			_, err = NewCatalog(dir).Resolve(Selection{OS: "linux", Arch: "arm64"})
			require.Error(t, err)
		})
	}
}

// entry returns the single release of a manifest map.
func entry(manifest map[string]any) map[string]any {
	return manifest["releases"].([]map[string]any)[0]
}

func TestManifestMissingAndMalformed(t *testing.T) {
	t.Run("missing directory configuration", func(t *testing.T) {
		_, err := NewCatalog("").Manifest()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "no agent release directory configured")
	})

	t.Run("missing manifest", func(t *testing.T) {
		dir := t.TempDir()
		_, err := NewCatalog(dir).Manifest()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "manifest is missing")
	})

	t.Run("malformed json", func(t *testing.T) {
		dir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, ManifestFileName), []byte("{"), 0o644))
		_, err := NewCatalog(dir).Manifest()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "is invalid")
	})
}

func TestCatalogNotes(t *testing.T) {
	dir := t.TempDir()
	notesDir := filepath.Join(dir, "notes")
	require.NoError(t, os.MkdirAll(notesDir, 0o755))
	require.NoError(t, os.WriteFile(
		filepath.Join(notesDir, "release.md"), []byte("## Agent build\n\nFirst release."), 0o644))

	manifest := manifestMap(validEntry())
	entry(manifest)["notes_file"] = "notes/release.md"
	writeManifestFile(t, dir, manifest)

	catalog := NewCatalog(dir)
	selected, err := catalog.Resolve(Selection{OS: "linux", Arch: "arm64"})
	require.NoError(t, err)
	assert.Equal(t, "## Agent build\n\nFirst release.", catalog.Notes(selected))

	// A missing notes file is optional and must not block anything.
	entry(manifest)["notes_file"] = "notes/missing.md"
	writeManifestFile(t, dir, manifest)
	selected, err = NewCatalog(dir).Resolve(Selection{OS: "linux", Arch: "arm64"})
	require.NoError(t, err)
	assert.Empty(t, NewCatalog(dir).Notes(selected))
}

func TestVerifyReleaseFile(t *testing.T) {
	dir := t.TempDir()
	content := writeReleaseBinary(t, dir, "nginx-ui-agent-linux-arm64", MinReleaseSize)
	digest := sha256.Sum256(content)
	release := &Release{
		File:   "nginx-ui-agent-linux-arm64",
		Size:   int64(len(content)),
		SHA256: hex.EncodeToString(digest[:]),
	}

	path, err := VerifyReleaseFile(dir, release)
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(dir, release.File), path)

	t.Run("digest mismatch", func(t *testing.T) {
		corrupt := *release
		corrupt.SHA256 = strings.Repeat("0", 64)
		_, err := VerifyReleaseFile(dir, &corrupt)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "sha256 is")
	})

	t.Run("size mismatch", func(t *testing.T) {
		corrupt := *release
		corrupt.Size = release.Size + 100
		_, err := VerifyReleaseFile(dir, &corrupt)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "size is")
	})

	t.Run("missing file", func(t *testing.T) {
		missing := *release
		missing.File = "nginx-ui-agent-linux-amd64"
		_, err := VerifyReleaseFile(dir, &missing)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "is missing from")
	})

	t.Run("path escape", func(t *testing.T) {
		escaping := *release
		escaping.File = "../nginx-ui-agent-linux-arm64"
		_, err := VerifyReleaseFile(dir, &escaping)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "must not contain")
	})

	t.Run("not a regular file", func(t *testing.T) {
		nested := filepath.Join(dir, "directory")
		require.NoError(t, os.Mkdir(nested, 0o755))
		invalid := *release
		invalid.File = "directory"
		_, err := VerifyReleaseFile(dir, &invalid)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "not a regular file")
	})
}
