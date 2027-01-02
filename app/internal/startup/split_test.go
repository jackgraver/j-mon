package startup

import (
	"testing"
	"time"
)

func TestParseSplitTime(t *testing.T) {
	zone := time.FixedZone("", 2*3600)
	now := time.Date(2026, 12, 31, 15, 0, 0, 0, zone)
	for s, want := range map[string]string{
		"2026-12-30 14:05":     "2026-12-30T14:05:00+02:00",
		"2026-12-30T14:05:09":  "2026-12-30T14:05:09+02:00",
		"2026-12-30T14:05:00Z": "2026-12-30T14:05:00Z",
		"2026-12-30":           "2026-12-30T00:00:00+02:00",
		"14:05":                "2026-12-31T14:05:00+02:00",
		"-2h":                  "2026-12-31T13:00:00+02:00",
		"-1d12h":               "2026-12-30T03:00:00+02:00",
		"2h":                   "",
		"-forever":             "",
		"-":                    "",
		"":                     "",
	} {
		got, ok := parseSplitTime(s, now)
		if ok != (want != "") || ok && got.Format(time.RFC3339) != want {
			t.Errorf("%q: %v %v, want %q", s, got, ok, want)
		}
	}
}
