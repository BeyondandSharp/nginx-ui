package version

import (
	"regexp"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestUpstreamVersionIsARelease(t *testing.T) {
	// Plugins compare this value with a semantic version, so it has to stay a
	// plain major.minor.patch release without a "v" prefix or a pre-release.
	assert.Regexp(t, regexp.MustCompile(`^\d+\.\d+\.\d+$`), UpstreamVersion)
}
