package problems

import (
	"slices"
	"strings"
	"testing"
	"time"

	"j-mon/internal/logs/errcount"
)

// every is n errors, the first one this long ago.
func every(gap time.Duration, n int, ago time.Duration) (times []time.Time) {
	for i := range n {
		times = append(times, now.Add(-ago+time.Duration(i)*gap))
	}
	return times
}

func TestErrorBursts(t *testing.T) {
	const s, m = time.Second, time.Minute
	cases := []struct {
		name    string
		earlier time.Duration
		times   []time.Time
		want    string // part of the detail
		rising  bool
	}{
		{name: "a deploy's outage", times: every(s, 6, 4*m+5*s), want: "logged 6 errors within 6 seconds, the last 4 minutes ago"},
		{name: "still going", times: every(s, 6, 10*s), want: "the last 5 seconds ago"},
		{name: "in the earlier period", times: every(s, 60, 40*m), want: "logged 60 errors within 1 minute, the last 39 minutes ago"},
		{name: "one after another", times: slices.Concat(every(s, 6, 40*m), every(s, 7, 20*m)), want: "logged 7 errors within 7 seconds, the last 19 minutes ago; 2 such bursts in the last 75 minutes"},
		{name: "over a few errors now and then", times: slices.Concat(every(5*m, 13, 70*m), every(s, 8, 22*m)), want: "logged 8 errors"},
		{name: "too few", times: every(s, 4, 4*m)},
		{name: "spread out", times: every(40*s, 9, 10*m)},
		{name: "always logs errors", times: every(s, 75*60, 75*m)},
		{name: "always did, and stopped", times: every(s, 30*60, 75*m)},
		{name: "no denser than usual", times: slices.Concat(every(31*s, 120, 70*m), every(10*s, 5, 4*m))},
		{name: "a problem already", times: every(s, 10, 4*m), rising: true},
		{name: "nothing to compare with", earlier: 5 * m, times: every(s, 6, 4*m)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			slices.SortFunc(tc.times, time.Time.Compare)
			service := errcount.Service{Service: "caddy", Times: tc.times}
			for _, at := range tc.times {
				if at.Before(now.Add(-LogRecent)) {
					service.Earlier++
				} else {
					service.Recent++
				}
			}
			if tc.earlier == 0 {
				tc.earlier = LogEarlier
			}
			h := healthy("web-01")
			h.LogsAt = now
			h.Logs = &errcount.Counts{Earlier: tc.earlier, Services: []errcount.Service{service}}
			r := check(h)
			if (len(r.Problems) > 0) != tc.rising {
				t.Errorf("problems: %+v", r.Problems)
			}
			if !tc.rising && !r.Clear() {
				t.Error("a burst counts as a problem")
			}
			if tc.want == "" {
				if len(r.Bursts) > 0 {
					t.Errorf("unwanted: %+v", r.Bursts)
				}
				return
			}
			if len(r.Bursts) != 1 || !strings.Contains(r.Bursts[0].Detail, tc.want) {
				t.Errorf("got %+v, want %q", r.Bursts, tc.want)
			}
		})
	}
}
