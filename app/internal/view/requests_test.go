package view

import (
	"slices"
	"strings"
	"testing"
	"time"

	"j-mon/internal/logs/requests"
)

func TestRequestRoutes(t *testing.T) {
	var tally requests.Tally
	add := func(n int, service, route string, status int, took, db time.Duration) {
		for range n {
			tally.Add(requests.Request{Service: service, Method: "GET", Route: route, Status: status, Took: took, DB: db, HasDB: db > 0,
				At: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)})
		}
	}
	add(20, "api", "/fast\x1b[2J", 200, 2*time.Millisecond, 0)
	add(19, "api", "/slow", 200, time.Second, 500*time.Millisecond)
	add(1, "api", "/slow", 502, 2*time.Second, 0)
	add(1, "api", "/once", 500, time.Minute, 0)
	add(2, "api", "/twice", 200, time.Minute, 0)

	drawBy := func(by RouteOrder, minRequests int) string {
		return render(t, func(b *strings.Builder) error { return RequestRoutes(b, &tally, minRequests, by, testOptions()) })
	}
	draw := func(minRequests int) string { return drawBy(ByP95, minRequests) }
	out := draw(10)
	shows(t, out, "43 HTTP requests", "TOTAL", "21s", "40ms", "50%", "Left out 2 routes with fewer than 10 requests, 1 of them with a 5xx; -min 1 shows all.")
	if strings.Contains(out, "\x1b") || strings.Contains(out, "SERVICE") || strings.Index(out, "/slow") > strings.Index(out, "/fast") {
		t.Errorf("want the slowest first, one service unnamed and no escapes from the log:\n%q", out)
	}

	add(50, "api", "/often", 200, 500*time.Millisecond, 0)
	for by, want := range map[RouteOrder][]string{
		ByP95:      {"/slow", "/often", "/fast"},
		ByTotal:    {"/often", "/slow", "/fast"},
		ByRequests: {"/often", "/slow", "/fast"},
	} {
		out := drawBy(by, 10)
		if !slices.IsSortedFunc(want, func(a, b string) int { return strings.Index(out, a) - strings.Index(out, b) }) {
			t.Errorf("by %s, want %q:\n%s", by, want, out)
		}
	}

	add(20, "web", "/", 200, time.Millisecond, 0)
	shows(t, draw(10), "SERVICE", "web")
	if all := draw(1); strings.Contains(all, "Left out") || strings.Index(all, "/once") > strings.Index(all, "/slow") {
		t.Errorf("-min 1:\n%s", all)
	}
	if none := draw(1000); strings.Contains(none, "METHOD") || !strings.Contains(none, "Left out 6 routes") {
		t.Errorf("-min 1000:\n%s", none)
	}
}
