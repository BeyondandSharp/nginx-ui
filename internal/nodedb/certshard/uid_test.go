package certshard

import (
	"errors"
	"strings"
	"testing"
)

func TestNormalizeUIDAcceptsVersions4And5(t *testing.T) {
	cases := []struct {
		name  string
		input string
		want  string
	}{
		{"version 4 lower case", testUIDA, testUIDA},
		{"version 4 upper case", strings.ToUpper(testUIDA), testUIDA},
		// uuid.uuid5(uuid.NAMESPACE_DNS, "python.org") from the Python
		// documentation: a known RFC 4122 version 5 identifier.
		{"version 5 known value", "886313e1-3b8a-5372-9b90-0c9aee199e5d", "886313e1-3b8a-5372-9b90-0c9aee199e5d"},
		{"version 5 upper case", "886313E1-3B8A-5372-9B90-0C9AEE199E5D", "886313e1-3b8a-5372-9b90-0c9aee199e5d"},
		{"surrounding space", "  " + testUIDA + "  ", testUIDA},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			got, err := NormalizeUID(testCase.input)
			if err != nil {
				t.Fatalf("NormalizeUID(%q): %v", testCase.input, err)
			}
			if got != testCase.want {
				t.Errorf("NormalizeUID(%q) = %q, want %q", testCase.input, got, testCase.want)
			}
		})
	}

	// A version 5 uid must satisfy the same import idempotency identity as any
	// other accepted uid.
	uid, err := NormalizeUID("886313e1-3b8a-5372-9b90-0c9aee199e5d")
	if err != nil {
		t.Fatalf("NormalizeUID version 5: %v", err)
	}
	if uid != "886313e1-3b8a-5372-9b90-0c9aee199e5d" {
		t.Errorf("version 5 normalization = %q", uid)
	}
}

func TestNormalizeUIDRejectsOtherVersionsAndVariants(t *testing.T) {
	invalid := []struct {
		name  string
		input string
	}{
		{"version 1", "11111111-1111-1111-8111-111111111111"},
		{"version 2", "11111111-1111-2111-8111-111111111111"},
		{"version 3", "11111111-1111-3111-8111-111111111111"},
		{"version 6", "11111111-1111-6111-8111-111111111111"},
		{"version 7", "11111111-1111-7111-8111-111111111111"},
		{"version 8", "11111111-1111-8111-8111-111111111111"},
		{"version 4 wrong variant c", "11111111-1111-4111-c111-111111111111"},
		{"version 4 wrong variant 0", "11111111-1111-4111-0111-111111111111"},
		{"version 5 wrong variant c", "11111111-1111-5111-c111-111111111111"},
		{"version 5 wrong variant 0", "11111111-1111-5111-0111-111111111111"},
		{"missing hyphens", "11111111111141118111111111111111"},
		{"truncated", "11111111-1111-4111-811"},
		{"not a uid", "not-a-uid"},
		{"empty", ""},
	}
	for _, testCase := range invalid {
		t.Run(testCase.name, func(t *testing.T) {
			got, err := NormalizeUID(testCase.input)
			if !errors.Is(err, ErrInvalidUID) {
				t.Fatalf("NormalizeUID(%q) = %q, %v; want ErrInvalidUID", testCase.input, got, err)
			}
			if got != "" {
				t.Errorf("NormalizeUID(%q) returned a value on error: %q", testCase.input, got)
			}
		})
	}
}

func TestNewUIDProducesVersion4(t *testing.T) {
	seen := make(map[string]bool)
	for iteration := 0; iteration < 50; iteration++ {
		uid, err := NewUID()
		if err != nil {
			t.Fatalf("NewUID: %v", err)
		}
		if seen[uid] {
			t.Fatalf("NewUID returned the duplicate %q", uid)
		}
		seen[uid] = true
		if uid[14] != '4' {
			t.Errorf("NewUID version nibble = %q, want '4'", uid[14])
		}
		if !strings.ContainsRune("89ab", rune(uid[19])) {
			t.Errorf("NewUID variant nibble = %q, want one of 89ab", uid[19])
		}
		normalized, err := NormalizeUID(uid)
		if err != nil || normalized != uid {
			t.Errorf("NormalizeUID(NewUID()) = %q, %v; want %q, nil", normalized, err, uid)
		}
	}
}
