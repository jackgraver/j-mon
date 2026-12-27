package view

import (
	"strings"
	"testing"
	"time"

	"j-mon/internal/query"
)

func TestTargetProblems(t *testing.T) {
	now := time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC)
	ago := func(d time.Duration) *time.Time { at := now.Add(-d); return &at }
	live := query.TargetStatus{Target: "jack@web", HostID: "web-01", LastSuccess: ago(10 * time.Second), LastError: "old"}

	for _, tc := range []struct {
		name   string
		target query.TargetStatus
		want   string // empty for no problem
	}{
		{"live", live, ""},
		{"starting", query.TargetStatus{Target: "a"}, ""},
		{"never reached", query.TargetStatus{Target: "a", Failures: 1, LastError: "no route"},
			"collector can't pull a (never pulled, 1 failed try): no route"},
		{"lost", query.TargetStatus{Target: "jack@web", HostID: "web-01", LastSuccess: ago(5 * time.Minute), Failures: 3, LastError: "timed out"},
			"collector can't pull web-01 (jack@web) (last pulled 5m ago, 3 failed tries): timed out"},
		{"stopped", query.TargetStatus{Target: "a", LastAttempt: ago(time.Hour), LastSuccess: ago(time.Hour)},
			"collector is not pulling a (last pulled 1h ago)"},
		{"gap", query.TargetStatus{Target: "a", LastSuccess: ago(0), GapFrom: ago(2 * time.Hour), GapUntil: ago(time.Hour)},
			"is another collector pulling it?"},
		{"old gap", query.TargetStatus{Target: "a", LastSuccess: ago(0), GapFrom: ago(50 * time.Hour), GapUntil: ago(49 * time.Hour)}, ""},
	} {
		got := strings.Join(TargetProblems([]query.TargetStatus{tc.target}, now), "\n")
		if (tc.want == "") != (got == "") || !strings.Contains(got, tc.want) {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}

	if got := TargetSummary([]query.TargetStatus{live, {Target: "a"}}, now); got != "collector: live connection to 1 of 2 servers" {
		t.Errorf("summary = %q", got)
	}
	if got := TargetSummary(nil, now); got != "" {
		t.Errorf("summary with no targets = %q", got)
	}
}
