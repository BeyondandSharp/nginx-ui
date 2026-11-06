// Package signing implements the DB-free half of the node authentication
// protocol: request signing, request verification, replay protection, and the
// pairing confirmation exchange.
//
// The controller keeps its database-backed relationship management in
// internal/nodeauth. The minimal agent embeds this package with a small file
// credential store instead, so it never needs GORM, the model package, or the
// controller settings.
package signing

import (
	"context"
	"errors"
	"time"
)

// DefaultBodyLimit matches the controller's signed-node request limit.
const DefaultBodyLimit int64 = 128 << 20

var (
	// ErrCredentialUnknown is returned when a credential is missing, revoked,
	// or otherwise not eligible to sign a request.
	ErrCredentialUnknown = errors.New("node signing credential is unknown or revoked")
	// ErrRequestBodyTooLarge is returned when a signed body exceeds the limit.
	ErrRequestBodyTooLarge = errors.New("node request body is too large")
)

// Credential is the controller identity a target trusts, without any database
// or encryption dependency. Public keys are not secret and may be stored on
// disk with owner-only permissions.
type Credential struct {
	CredentialID         string
	ControllerInstanceID string
	PublicKey            []byte
	PreviousPublicKey    []byte
	PreviousValidUntil   *time.Time
}

// Store resolves the controller credentials a target trusts. Implementations
// must return ErrCredentialUnknown (or any error) for a revoked credential.
type Store interface {
	LookupControllerCredential(ctx context.Context, credentialID string) (*Credential, error)
	TouchControllerCredential(ctx context.Context, credentialID string, at time.Time) error
}
