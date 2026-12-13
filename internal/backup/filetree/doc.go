// Package filetree implements the filesystem primitives used by the restore
// pipeline: safe archive extraction, rollback-aware directory replacement,
// directory copying, and helpers for clearing directories that may be mount
// points.
//
// The package deliberately depends only on the Go standard library so that
// minimal binaries (such as the standalone agent) can reuse the restore logic
// without pulling in the database, settings, or logging layers.
package filetree
