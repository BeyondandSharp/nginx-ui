package plugin

import (
	"errors"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/plugin/protocol"
	"github.com/0xJacky/Nginx-UI/internal/version"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/uozi-tech/cosy"
)

// useLiteVersion pins the Lite version for one test. It is lower than every
// official release and must never decide a plugin compatibility answer.
func useLiteVersion(t *testing.T, lite string) {
	t.Helper()
	previous := version.Version
	version.Version = lite
	t.Cleanup(func() { version.Version = previous })
}

func TestHostVersionIsTheUpstreamBase(t *testing.T) {
	useLiteVersion(t, "0.0.1")
	assert.Equal(t, version.UpstreamVersion, hostVersion())
	assert.NotEqual(t, version.Version, hostVersion())
}

func TestCheckHostVersionComparesTheUpstreamBase(t *testing.T) {
	useLiteVersion(t, "0.0.1")

	require.NoError(t, checkHostVersion(&protocol.Manifest{}))
	require.NoError(t, checkHostVersion(&protocol.Manifest{MinNginxUIVersion: "3.0.0"}))
	require.NoError(t, checkHostVersion(&protocol.Manifest{MinNginxUIVersion: version.UpstreamVersion}))

	err := checkHostVersion(&protocol.Manifest{MinNginxUIVersion: "99.0.0"})
	var cosyErr *cosy.Error
	require.True(t, errors.As(err, &cosyErr))
	assert.Equal(t, "plugin", cosyErr.Scope)
	assert.Equal(t, int32(55019), cosyErr.Code)
	// The operator is told which official release the node is based on.
	assert.Equal(t, "plugin needs nginx-ui 99.0.0 or newer, this node is based on nginx-ui "+version.UpstreamVersion, err.Error())
}

func TestReleaseRunsOnComparesTheUpstreamBase(t *testing.T) {
	useLiteVersion(t, "0.0.1")
	const portable = "https://example.com/pkg.tar.gz"
	runs := func(minimum string) bool {
		release := &CatalogRelease{
			APIVersion:        protocol.APIVersion,
			DownloadURL:       portable,
			MinNginxUIVersion: minimum,
		}
		return releaseRunsOn(release, HostPlatform())
	}

	assert.True(t, runs(""))
	assert.True(t, runs("3.0.0"))
	assert.True(t, runs(version.UpstreamVersion))
	assert.False(t, runs("99.0.0"))
}
