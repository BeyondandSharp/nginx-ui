package helper

import "strings"

// FirstNonEmpty returns the first value that is not empty after trimming.
func FirstNonEmpty(values ...string) string {
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

// IsSpaceByte reports whether b is one of the ASCII whitespace bytes.
func IsSpaceByte(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r'
}
