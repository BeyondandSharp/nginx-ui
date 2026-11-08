//go:build unembed

package plugins

// UninstallArtifactModuleForTest removes one locally installed module and
// returns the modules removed, matching the authenticated
// DELETE /api/plugins/<name> route without its HTTP guards. The router artifact
// fixture uses it to cover remove, reinstatement and the post-removal 404
// without reaching into package internals.
//
// The file is build-tagged so the exported helper exists only in test builds.
func UninstallArtifactModuleForTest(name string) ([]string, error) {
	h, err := getHost()
	if err != nil {
		return nil, err
	}
	return h.Uninstall(name, false)
}

// ResetHostForTest drops the process-wide local module host. The router
// artifact fixture uses it after a test bound the builtin storage providers to
// a throwaway database, so the next test rebuilds the host against its own
// database and settings instead of inheriting the previous test's handles.
func ResetHostForTest() {
	resetHostForTest()
}
