package view

import (
	"strings"
	"testing"
	"time"

	"j-mon/internal/protocol"
	"j-mon/internal/query"
)

func shows(t *testing.T, out string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(out, want) {
			t.Errorf("%q is missing from:\n%s", want, out)
		}
	}
}

func TestApp(t *testing.T) {
	o := testOptions()
	sources := []query.MetricSource{
		{SourceID: protocol.SourceID{Service: "checkout", Instance: "a"}, LastSeen: o.Now.Add(-30 * time.Second),
			Metrics: []query.MetricInfo{{Name: "http.server.request.duration", Unit: "s", Kind: protocol.KindHistogram, Series: 4, LastSeen: o.Now}}},
		{SourceID: protocol.SourceID{Service: "checkout", Instance: "b"}, LastSeen: o.Now.Add(-2 * time.Hour),
			Metrics: []query.MetricInfo{{Name: "http.server.request.duration", Unit: "s", Kind: protocol.KindHistogram, Series: 3, LastSeen: o.Now}}},
	}
	window := query.Counter{Increase: 100, From: o.Now.Add(-10 * time.Second), To: o.Now}
	routes := []query.Route{
		{Method: "GET", Path: "/orders/{id}", Requests: window, Errors: 7,
			Statuses: []query.StatusCount{{Code: "200", Count: 93}, {Code: "500", Count: 7}},
			Latency:  &query.Histogram{Bounds: []float64{0.1, 1}, Buckets: []uint64{90, 0, 10}}},
		{Method: "GET", Requests: query.Counter{}},
	}
	out := render(t, func(b *strings.Builder) error { return App(b, sources, routes, time.Hour, o) })
	shows(t, out, "last 1h", "/orders/{id}", "10/s", "7.0%", ">1s", "200×93  500×7", "(no route)", "2h")
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, "(no route)") && strings.Count(line, placeholder) != 5 {
			t.Errorf("an unmeasured route should be all dashes: %q", line)
		}
		if strings.HasPrefix(line, "http.server") && !strings.Contains(line, " 7 ") {
			t.Errorf("instances' series aren't added up: %q", line)
		}
	}
}

func TestMetric(t *testing.T) {
	o := testOptions()
	sum := 3.0
	window := query.Counter{Increase: 20480, From: o.Now.Add(-10 * time.Second), To: o.Now}
	series := []query.Series{
		{Source: protocol.SourceID{Service: "checkout"}, Unit: "By", LastSeen: o.Now, Labels: map[string]string{"b": "2", "a": "1"},
			Level: &query.Level{Last: 2048, Min: 1024, Avg: 1536, Max: 3072}},
		{Source: protocol.SourceID{Host: "web-01"}, Unit: "By", LastSeen: o.Now, Counter: &window},
		{Source: protocol.SourceID{Service: "single"}, LastSeen: o.Now, Counter: &query.Counter{}},
		{Source: protocol.SourceID{Service: "timed"}, Unit: "s", LastSeen: o.Now,
			Histogram: &query.Histogram{Counter: query.Counter{Increase: 2}, Sum: &sum}},
	}
	out := render(t, func(b *strings.Builder) error { return Metric(b, "x", series, 90*time.Minute, o) })
	shows(t, out, "last 1h30m", "a=1 b=2", "2.0K", "2.0K/s", "20K", "(server) web-01", "1.5s", "INCREASE", "MEAN", "LAST")
}

func TestNoApps(t *testing.T) {
	shows(t, render(t, func(b *strings.Builder) error { return Apps(b, nil, testOptions()) }), "j-mon serve")
}

func TestHumanNumbers(t *testing.T) {
	for v, want := range map[float64]string{0: "0", 3: "3", 0.12345: "0.123", 0.0001: "<0.001", 12.34: "12.3",
		456.7: "457", 9999: "9999", 12345: "12.3k", 2.5e6: "2.5M", -4: "-4", 1e12: "1T"} {
		if got := humanCount(v); got != want {
			t.Errorf("humanCount(%v) = %q, want %q", v, got, want)
		}
	}
	for v, want := range map[float64]string{0: "0s", 0.00025: "250µs", 0.0123: "12.3ms", 2.5: "2.5s", 3600: "1h", 5400: "1h30m"} {
		if got := humanSeconds(v); got != want {
			t.Errorf("humanSeconds(%v) = %q, want %q", v, got, want)
		}
	}
}
