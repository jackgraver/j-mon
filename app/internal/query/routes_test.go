package query

import (
	"math"
	"testing"
	"time"

	"j-mon/internal/protocol"
)

func requests(instance, route, status string, fromMin, toMin int, bounds []float64, buckets ...uint64) Series {
	start := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	h := &Histogram{Bounds: bounds, Buckets: buckets, Counter: Counter{
		From: start.Add(time.Duration(fromMin) * time.Minute), To: start.Add(time.Duration(toMin) * time.Minute)}}
	for _, n := range buckets {
		h.Increase += float64(n)
	}
	return Series{Source: protocol.SourceID{Service: "checkout", Instance: instance}, Unit: "s", Histogram: h,
		Labels: map[string]string{"http.request.method": "GET", "http.route": route, "http.response.status_code": status}}
}

func TestRoutes(t *testing.T) {
	bounds := []float64{0.1, 1}
	routes := Routes([]Series{
		requests("a", "/quiet", "200", 0, 10, bounds, 1, 0, 0),
		requests("a", "/busy", "200", 0, 10, bounds, 90, 0, 0),
		requests("a", "/busy", "404", 0, 10, bounds, 4, 0, 0),
		requests("a", "/busy", "500", 0, 10, bounds, 0, 6, 0),
		// A deploy halfway: the new instance adds its own ten minutes.
		requests("b", "/busy", "200", 10, 20, bounds, 100, 0, 0),
	})
	if len(routes) != 2 || routes[0].Path != "/busy" {
		t.Fatalf("Routes = %+v", routes)
	}
	busy := routes[0]
	if ratio, _ := busy.ErrorRatio(); ratio != 0.03 {
		t.Errorf("error ratio = %v, want 0.03: only the 5xx count", ratio)
	}
	if rate, _ := busy.Requests.PerSec(); math.Abs(rate-200.0/1200) > 1e-9 {
		t.Errorf("rate = %v, want 200 requests over 20 minutes", rate)
	}
	if len(busy.Statuses) != 3 || busy.Statuses[0] != (StatusCount{"200", 190}) {
		t.Errorf("Statuses = %+v", busy.Statuses)
	}
	if p99, _ := busy.Latency.Quantile(0.99); p99.Value <= 0.1 || p99.Value > 1 {
		t.Errorf("p99 = %+v, want it in the second bucket", p99)
	}
}

func TestRoutesWithDifferentBucketsHaveNoLatency(t *testing.T) {
	routes := Routes([]Series{
		requests("a", "/x", "200", 0, 10, []float64{0.1}, 5, 0),
		requests("b", "/x", "200", 0, 10, []float64{0.2}, 5, 0),
		requests("c", "/x", "200", 0, 10, []float64{0.1}, 5, 0),
	})
	if routes[0].Latency != nil || routes[0].Requests.Increase != 15 {
		t.Errorf("Route = %+v", routes[0])
	}
}

func TestOldHTTPNames(t *testing.T) {
	s := requests("a", "/x", "", 0, 10, []float64{100, 1000}, 10, 0, 0)
	s.Unit, s.Labels = "ms", map[string]string{"http.method": "POST", "http.route": "/x", "http.status_code": "503"}
	r := Routes([]Series{s})[0]
	p50, _ := r.Latency.Quantile(0.5)
	if r.Method != "POST" || r.Errors != 10 || math.Abs(p50.Value-0.05) > 1e-9 {
		t.Errorf("Route = %+v, p50 = %+v", r, p50)
	}
}

func TestQuantile(t *testing.T) {
	h := &Histogram{Bounds: []float64{1, 2, 4}, Buckets: []uint64{0, 50, 40, 10}}
	for _, tc := range []struct {
		q    float64
		want Quantile
	}{{0.25, Quantile{1.5, false}}, {0.5, Quantile{2, false}}, {0.7, Quantile{3, false}}, {0.99, Quantile{4, true}}} {
		if got, ok := h.Quantile(tc.q); !ok || got != tc.want {
			t.Errorf("Quantile(%v) = %+v, %v; want %+v", tc.q, got, ok, tc.want)
		}
	}
	if _, ok := (&Histogram{Bounds: []float64{1}, Buckets: []uint64{0, 0}}).Quantile(0.5); ok {
		t.Error("an empty histogram has a median")
	}
}
