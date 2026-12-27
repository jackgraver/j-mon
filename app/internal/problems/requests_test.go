package problems

import (
	"strings"
	"testing"
	"time"

	"j-mon/internal/logs/requests"
)

// traffic is n requests to a route, of which failed got a 500.
type traffic struct {
	route     string
	n, failed int
	took      time.Duration
}

func tallyOf(all []traffic) (t requests.Tally) {
	for _, r := range all {
		for i := range r.n {
			status := 200
			if i < r.failed {
				status = 500
			}
			t.Add(requests.Request{Service: "web", Method: "GET", Route: r.route, Status: status, Took: r.took, At: now})
		}
	}
	return t
}

func TestRequestLogs(t *testing.T) {
	const ms = time.Millisecond
	spread := func(failed int) (out []traffic) {
		for _, route := range []string{"/a", "/b", "/c", "/d", "/e", "/f"} {
			out = append(out, traffic{route, 12, failed, 10 * ms})
		}
		return out
	}
	cases := []struct {
		name            string
		recent, earlier []traffic
		problem         string // kind, subject and part of the detail
		unchecked       string
	}{
		{"slower", []traffic{{"/a", 10, 0, 500 * ms}}, []traffic{{"/a", 30, 0, 100 * ms}},
			"slow-route web GET /a usually takes 500ms over the last 24 hours (10 requests), against 100ms in the 7 days before", ""},
		{"always slow", []traffic{{"/a", 50, 0, 3 * time.Second}}, []traffic{{"/a", 50, 0, 3 * time.Second}}, "", ""},
		{"slower by too little to notice", []traffic{{"/a", 50, 0, 150 * ms}}, []traffic{{"/a", 50, 0, 10 * ms}}, "", ""},
		{"as slow as it sometimes is", []traffic{{"/a", 50, 0, 500 * ms}}, []traffic{{"/a", 40, 0, 100 * ms}, {"/a", 10, 0, 600 * ms}}, "", ""},
		{"a few slow ones", []traffic{{"/a", 40, 0, 100 * ms}, {"/a", 10, 0, 9 * time.Second}}, []traffic{{"/a", 50, 0, 100 * ms}}, "", ""},
		{"too few now", []traffic{{"/a", 9, 9, 9 * time.Second}}, []traffic{{"/a", 50, 0, 100 * ms}}, "", "1 of the 1 used in the last 24 hours had too few"},
		{"too few before", []traffic{{"/a", 50, 50, 9 * time.Second}}, []traffic{{"/a", 29, 0, 100 * ms}}, "", "1 of the 1 used"},
		{"new route", []traffic{{"/a", 50, 0, 100 * ms}, {"/b", 50, 0, time.Second}}, []traffic{{"/a", 50, 0, 100 * ms}}, "", "1 of the 2 used"},
		{"none now", nil, []traffic{{"/a", 50, 0, 100 * ms}}, "", "no requests in the last 24 hours"},

		{"failing", []traffic{{"/a", 20, 5, 10 * ms}}, []traffic{{"/a", 100, 1, 10 * ms}},
			"route-errors web GET /a 5 of 20 requests failed (5xx) in the last 24 hours, against 1 of 100 in the 7 days before", ""},
		{"a few failures", []traffic{{"/a", 20, 4, 10 * ms}}, []traffic{{"/a", 100, 0, 10 * ms}}, "", ""},
		{"a small share failing", []traffic{{"/a", 500, 20, 10 * ms}}, []traffic{{"/a", 500, 0, 10 * ms}}, "", ""},
		{"failing as usual", []traffic{{"/a", 20, 10, 10 * ms}}, []traffic{{"/a", 100, 50, 10 * ms}}, "", ""},
		{"failures spread over routes", spread(1), append(spread(0), traffic{"/a", 100, 0, 10 * ms}),
			"route-errors web 6 of 72 requests failed", "5 of the 6 used"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := healthy("web-01")
			h.Requests = []requests.Periods{{Service: "web", Recent: tallyOf(tc.recent), Earlier: tallyOf(tc.earlier)}}
			r := check(h)
			problem, unchecked := "", ""
			for _, p := range r.Problems {
				problem += string(p.Kind) + " " + p.Subject + " " + p.Detail
			}
			for _, u := range r.Unchecked {
				unchecked += u.What + ": " + u.Why
			}
			if (problem == "") != (tc.problem == "") || !strings.Contains(problem, tc.problem) || len(r.Problems) > 1 {
				t.Errorf("problems %q, want %q", problem, tc.problem)
			}
			if (unchecked == "") != (tc.unchecked == "") || !strings.Contains(unchecked, tc.unchecked) {
				t.Errorf("unchecked %q, want %q", unchecked, tc.unchecked)
			}
		})
	}

	h := healthy("web-01")
	h.Requests = []requests.Periods{{Service: "web", Unread: "gave up after 1m0s"}}
	if u := check(h).Unchecked; len(u) != 1 || u[0].What != "web routes" || u[0].Why != "gave up after 1m0s" {
		t.Errorf("unread: %+v", u)
	}
}
