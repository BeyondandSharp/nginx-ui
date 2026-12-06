package upgrader

import "embed"

// buildInfoFS holds the platform → release asset name map the upgrader reads to
// pick the right asset of a release (internal/upgrader/build_info.json). The
// map used to be embedded through the .github package; it lives in this package
// so the build does not depend on that directory.
//
//go:embed build_info.json
var buildInfoFS embed.FS
