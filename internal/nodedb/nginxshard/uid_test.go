package nginxshard

import (
	"errors"
	"strings"
	"testing"
)

func TestNormalizeUIDVersions(t *testing.T) {
	const (
		version4 = "123e4567-e89b-42d3-a456-426614174000"
		version5 = "2ed6657d-e927-568b-95e1-2665a8aea6a2"
		version1 = "f81d4fae-7dec-11d0-a765-00a0c91e6bf6"
		version3 = "5df41881-3aed-3515-88a7-2f4a814cf09e"
	)
	tests := []struct {
		name    string
		uid     string
		want    string
		wantErr bool
	}{
		{name: "version 4 accepted", uid: version4, want: version4},
		{name: "version 5 accepted", uid: version5, want: version5},
		{name: "uppercase version 5 normalized", uid: strings.ToUpper(version5), want: version5},
		{name: "version 1 rejected", uid: version1, wantErr: true},
		{name: "version 3 rejected", uid: version3, wantErr: true},
		{
			name:    "version 5 with an invalid variant rejected",
			uid:     "2ed6657d-e927-568b-75e1-2665a8aea6a2",
			wantErr: true,
		},
		{name: "malformed uid rejected", uid: "not-a-uuid", wantErr: true},
		{name: "empty uid rejected", uid: "", wantErr: true},
	}
	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			got, err := normalizeUID(testCase.uid)
			if testCase.wantErr {
				if !errors.Is(err, ErrInvalidUID) {
					t.Fatalf("normalizeUID(%q) error = %v, want ErrInvalidUID", testCase.uid, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("normalizeUID(%q) error = %v", testCase.uid, err)
			}
			if got != testCase.want {
				t.Fatalf("normalizeUID(%q) = %q, want %q", testCase.uid, got, testCase.want)
			}
		})
	}
}
