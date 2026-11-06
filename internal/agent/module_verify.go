package agent

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"fmt"
)

// verifyModuleSignature accepts a module manifest only from a paired
// controller. The signature covers the exact manifest bytes sent by the
// controller, so the host can install the artifact without trusting the
// request body alone.
func (s *Server) verifyModuleSignature(ctx context.Context, manifest, signature []byte) error {
	if s.store == nil {
		return errors.New("module installation requires a paired controller")
	}
	if len(signature) != ed25519.SignatureSize {
		return errors.New("module signature has invalid length")
	}
	principal, ok := principalFromContext(ctx)
	if !ok {
		return errors.New("module installation requires a paired controller")
	}
	credential, err := s.store.LookupControllerCredential(ctx, principal.CredentialID)
	if err != nil {
		return fmt.Errorf("lookup controller credential: %w", err)
	}
	if !ed25519.Verify(credential.PublicKey, manifest, signature) {
		return errors.New("module manifest signature is invalid")
	}
	return nil
}

// decodeModulePayload decodes a base64 field of a module install request.
func decodeModulePayload(value string) ([]byte, error) {
	return base64.StdEncoding.DecodeString(value)
}
