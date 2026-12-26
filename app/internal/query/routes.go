package query

import (
	"cmp"
	"context"
	"slices"
	"strconv"
)

// HTTPMetrics are the names an HTTP server's request durations go by, the
// current OpenTelemetry one first. Older instrumentation sends the second,
// in milliseconds, and some libraries send both during a migration.
var HTTPMetrics = []string{"http.server.request.duration", "http.server.duration"}

// Route is the traffic to one HTTP route of a service, over all its
// instances.
type Route struct {
	Method string
	// Path is empty for requests that matched no route.
	Path     string
	Requests Counter
	Errors   float64
	Statuses []StatusCount
	// Latency is nil if instances used different buckets, since those can't
	// be added up. Its values are in seconds.
	Latency *Histogram
}

// StatusCount is how many responses had one status code. Code is empty for
// requests that got no response.
type StatusCount struct {
	Code  string
	Count float64
}

// ErrorRatio is the share of requests that failed; ok is false if there
// were none.
func (r *Route) ErrorRatio() (ratio float64, ok bool) {
	if r.Requests.Increase == 0 {
		return 0, false
	}
	return r.Errors / r.Requests.Increase, true
}

// HTTPSeries reads the request durations of a service, by whichever of
// HTTPMetrics it sends.
func HTTPSeries(ctx context.Context, src Source, q SeriesQuery) ([]Series, error) {
	for _, name := range HTTPMetrics {
		q.Metric = name
		series, err := src.Series(ctx, q)
		if err != nil || len(series) > 0 {
			return series, err
		}
	}
	return nil, nil
}

// Routes groups request durations by method and route, busiest first.
func Routes(series []Series) []Route {
	type key struct{ method, path string }
	type group struct {
		route    Route
		statuses map[string]float64
		mixed    bool
	}
	groups := map[key]*group{}
	for _, s := range series {
		h := s.Histogram
		if h == nil {
			continue
		}
		k := key{
			firstLabel(s.Labels, "http.request.method", "http.method"),
			firstLabel(s.Labels, "http.route"),
		}
		g, ok := groups[k]
		if !ok {
			g = &group{route: Route{Method: k.method, Path: k.path}, statuses: map[string]float64{}}
			groups[k] = g
		}
		status := firstLabel(s.Labels, "http.response.status_code", "http.status_code")
		g.statuses[status] += h.Increase
		if isServerError(status, s.Labels["error.type"]) {
			g.route.Errors += h.Increase
		}
		g.route.Requests = g.route.Requests.Add(h.Counter)
		if h.Increase > 0 && !g.mixed {
			g.route.Latency, g.mixed = addLatency(g.route.Latency, h, secondsPer(s.Unit))
		}
	}

	routes := make([]Route, 0, len(groups))
	for _, g := range groups {
		for code, n := range g.statuses {
			if n > 0 {
				g.route.Statuses = append(g.route.Statuses, StatusCount{code, n})
			}
		}
		slices.SortFunc(g.route.Statuses, func(a, b StatusCount) int { return cmp.Compare(a.Code, b.Code) })
		routes = append(routes, g.route)
	}
	slices.SortFunc(routes, func(a, b Route) int {
		return cmp.Or(
			cmp.Compare(b.Requests.Increase, a.Requests.Increase),
			cmp.Compare(a.Path, b.Path), cmp.Compare(a.Method, b.Method))
	})
	return routes
}

func firstLabel(labels map[string]string, names ...string) string {
	for _, name := range names {
		if v := labels[name]; v != "" {
			return v
		}
	}
	return ""
}

// isServerError follows the semantic conventions: a 4xx is the client's
// mistake, and a request that ended with no status at all failed if the
// instrumentation gave it an error.type.
func isServerError(status, errorType string) bool {
	if code, err := strconv.Atoi(status); err == nil {
		return code >= 500
	}
	return errorType != ""
}

func secondsPer(unit string) float64 {
	if unit == "ms" {
		return 1e-3
	}
	return 1
}

// addLatency adds h to total, scaled to seconds. mixed reports that their
// buckets differ, which leaves no total.
func addLatency(total, h *Histogram, scale float64) (sum *Histogram, mixed bool) {
	bounds := make([]float64, len(h.Bounds))
	for i, b := range h.Bounds {
		bounds[i] = b * scale
	}
	if total == nil {
		return &Histogram{Bounds: bounds, Buckets: slices.Clone(h.Buckets)}, false
	}
	if !slices.Equal(total.Bounds, bounds) || len(total.Buckets) != len(h.Buckets) {
		return nil, true
	}
	for i, n := range h.Buckets {
		total.Buckets[i] += n
	}
	return total, false
}
