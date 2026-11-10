package certshard

import "errors"

// Errors returned by the package. Most failures wrap one of these sentinels, so
// callers match them with errors.Is.
var (
	// ErrNotFound reports a certificate record that does not exist.
	ErrNotFound = errors.New("certshard: certificate record not found")
	// ErrVersionConflict reports a stale optimistic version guard.
	ErrVersionConflict = errors.New("certshard: certificate record version conflict")
	// ErrAlreadyExists reports a create for a uid that is already present.
	ErrAlreadyExists = errors.New("certshard: certificate record already exists")
	// ErrNoSealer reports an operation that needs the node database Sealer
	// while the database was opened without one.
	ErrNoSealer = errors.New("certshard: certificate sealing key is unavailable")
	// ErrInvalidUID reports a uid that is not a hyphenated RFC 4122 UUID with
	// version 4 or 5 and the RFC 4122 variant.
	ErrInvalidUID = errors.New("certshard: invalid certificate uid")
	// ErrInvalidRecord reports a malformed certificate record, such as an
	// unknown file kind or a duplicate certificate file.
	ErrInvalidRecord = errors.New("certshard: invalid certificate record")
	// ErrMaterialInPayload reports a payload that tries to carry certificate
	// material; material must go through Store.SetMaterial only.
	ErrMaterialInPayload = errors.New("certshard: certificate payload must not contain material")
)
