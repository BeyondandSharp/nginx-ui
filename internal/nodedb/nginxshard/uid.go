package nginxshard

import (
	"crypto/rand"
	"fmt"
	"strings"
)

// NewUID returns a new random RFC 4122 version 4 UUID in lower-case,
// hyphenated form. The legacy import uses it to assign an external identity to
// a row that the controller never had a uid for.
func NewUID() (string, error) {
	var buffer [16]byte
	if _, err := rand.Read(buffer[:]); err != nil {
		return "", fmt.Errorf("nginxshard: generate uid: %w", err)
	}
	buffer[6] = (buffer[6] & 0x0f) | 0x40
	buffer[8] = (buffer[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x",
		buffer[0:4], buffer[4:6], buffer[6:8], buffer[8:10], buffer[10:16]), nil
}

// resolveUID validates a caller-supplied uid, or generates a new one when the
// field is empty.
func resolveUID(uid string) (string, error) {
	if strings.TrimSpace(uid) == "" {
		return NewUID()
	}
	return normalizeUID(uid)
}

// normalizeUID validates and canonicalizes an external identity. The ownership
// contract requires a lower-case, hyphenated RFC 4122 UUID. Version 4 is the
// random form NewUID generates; version 5 is accepted for the deterministic,
// name-based identifiers the migration tool derives from controller row
// identities so that an export is reproducible and an import stays idempotent.
// Any other version is rejected. Comparisons are case-insensitive, so storage
// always normalizes to lower case.
func normalizeUID(uid string) (string, error) {
	normalized := strings.ToLower(strings.TrimSpace(uid))
	if len(normalized) != 36 {
		return "", fmt.Errorf("%w: %q is not a canonical UUID", ErrInvalidUID, uid)
	}
	for index := 0; index < len(normalized); index++ {
		character := normalized[index]
		switch index {
		case 8, 13, 18, 23:
			if character != '-' {
				return "", fmt.Errorf("%w: %q is not a canonical UUID", ErrInvalidUID, uid)
			}
		default:
			if !((character >= '0' && character <= '9') || (character >= 'a' && character <= 'f')) {
				return "", fmt.Errorf("%w: %q is not a canonical UUID", ErrInvalidUID, uid)
			}
		}
	}
	switch normalized[14] {
	case '4', '5':
	default:
		return "", fmt.Errorf("%w: %q is not a version 4 or version 5 UUID", ErrInvalidUID, uid)
	}
	switch normalized[19] {
	case '8', '9', 'a', 'b':
	default:
		return "", fmt.Errorf("%w: %q has an invalid UUID variant", ErrInvalidUID, uid)
	}
	return normalized, nil
}
