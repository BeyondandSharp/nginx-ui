//go:build agenttestfail

package main

import "os"

// The agenttestfail build tag produces a binary that can answer --version (so
// the upgrade verifier accepts it) but exits immediately when started as a
// service. It exists only to exercise the watchdog rollback path in tests and
// in the local Docker smoke test; release builds never set this tag.
func init() {
	testFailAfterStartup = func() { os.Exit(1) }
}
