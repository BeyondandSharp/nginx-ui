//go:build linux

package main

import "testing"

func TestParseCacheSizeKB(t *testing.T) {
	cases := map[string]int32{
		"":           0,
		"32 kB":      32,
		"1024 KB":    1024,
		"32832 kB":   32832,
		"not-a-size": 0,
	}
	for input, want := range cases {
		if got := parseCacheSizeKB(input); got != want {
			t.Errorf("parseCacheSizeKB(%q) = %d, want %d", input, got, want)
		}
	}
}

func TestUnescapeMountField(t *testing.T) {
	cases := map[string]string{
		"/dev/sda1":          "/dev/sda1",
		`/mnt/my\040disk`:    "/mnt/my disk",
		`/mnt/a\011b`:        "/mnt/a\tb",
		`/mnt/back\134slash`: `/mnt/back\slash`,
		`/mnt/trailing\`:     `/mnt/trailing\`,
		`/mnt/bad\999`:       `/mnt/bad\999`,
	}
	for input, want := range cases {
		if got := unescapeMountField(input); got != want {
			t.Errorf("unescapeMountField(%q) = %q, want %q", input, got, want)
		}
	}
}
