package helper

import "testing"

func TestFirstNonEmpty(t *testing.T) {
	if got := FirstNonEmpty("", "  ", " value ", "other"); got != "value" {
		t.Fatalf("FirstNonEmpty = %q, want %q", got, "value")
	}
	if got := FirstNonEmpty("", " "); got != "" {
		t.Fatalf("FirstNonEmpty(empty values) = %q, want empty", got)
	}
}

func TestIsSpaceByte(t *testing.T) {
	for _, b := range []byte{' ', '\t', '\n', '\r'} {
		if !IsSpaceByte(b) {
			t.Fatalf("IsSpaceByte(%q) = false, want true", b)
		}
	}
	for _, b := range []byte{'a', '0', '\v', '\f'} {
		if IsSpaceByte(b) {
			t.Fatalf("IsSpaceByte(%q) = true, want false", b)
		}
	}
}
