package view

import (
	"regexp"
	"strings"
	"testing"
	"time"

	"j-mon/internal/logs/requests"
)

func TestComparedRoutes(t *testing.T) {
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	split := requests.Split{At: at}
	status := 200
	add := func(n int, route string, when time.Time, took time.Duration) {
		for range n {
			split.Add(requests.Request{Service: "api", Method: "GET", Route: route, Status: status, Took: took, At: when})
		}
	}
	earlier := at.Add(-time.Second)
	add(20, "/faster", earlier, 400*time.Millisecond)
	add(10, "/faster", at, 100*time.Millisecond)
	add(20, "/slower", earlier, 10*time.Millisecond)
	add(20, "/slower", at, 20*time.Millisecond)
	add(20, "/same", earlier, time.Millisecond)
	add(20, "/same", at, time.Millisecond)
	add(20, "/scarce", earlier, time.Millisecond)
	add(9, "/scarce", at, time.Minute)
	add(20, "/new", at, time.Second)
	add(20, "/gone", earlier, time.Second)
	status = 502
	add(1, "/rare", at, time.Second)
	add(5, "/faster", at, 100*time.Millisecond)
	status = 200
	add(3, "/undated", time.Time{}, time.Second)

	draw := func(minRequests int) string {
		out := render(t, func(b *strings.Builder) error { return ComparedRoutes(b, &split, minRequests, testOptions()) })
		return regexp.MustCompile(` +`).ReplaceAllString(out, " ")
	}
	out := draw(10)
	shows(t, out, "Before 100 HTTP requests", "After 85 HTTP requests",
		"/faster 20 → 15 400ms → 100ms -75% 400ms → 100ms -75% 0 → 5",
		"/slower 20 → 20 10ms → 20ms +100%",
		"/same 20 → 20 1ms → 1ms 0% 1ms → 1ms 0% 0 → 0",
		"/scarce 20 → 9 1ms → "+placeholder+" too few",
		"/new 0 → 20 "+placeholder+" → 1s too few",
		"/gone 20 → 0 1s → "+placeholder+" too few",
		"Left out 1 route with fewer than 10 requests on both sides, 1 of them with a 5xx; -min 1 shows all.")
	last := -1
	for _, route := range []string{"/faster", "/slower", "/same", "/gone", "/new", "/scarce"} {
		i := strings.Index(out, route)
		if i < last {
			t.Errorf("%s is out of order:\n%s", route, out)
		}
		last = i
	}
	if strings.Contains(out, "/undated") {
		t.Errorf("a request without a time was compared:\n%s", out)
	}
	for _, minRequests := range []int{0, 1} {
		shows(t, draw(minRequests), "/scarce 20 → 9 1ms → 60s", "/rare 0 → 1", "too few")
	}
}
