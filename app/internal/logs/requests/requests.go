// Package requests finds HTTP requests in log lines and adds them up by
// route.
//
// A request line is a JSON object with a method, a route or path, a status
// and a duration, whichever app wrote it. Access logs in other formats are
// not read: those that nginx and Gin write by default have no route pattern,
// and most have no duration either.
package requests

import (
	"math"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"j-mon/internal/logs/logline"
)

// Request is one request, as its log line describes it.
type Request struct {
	Service string
	At      time.Time
	Method  string
	// Route is the route's pattern. For an app that logs only paths it is the
	// path with what look like ids replaced, and it is NoRoute if the app says
	// that none matched.
	Route  string
	Status int
	Took   time.Duration
	// DB is the time spent in the database, if HasDB.
	DB    time.Duration
	HasDB bool
}

const NoRoute = "(no route)"

func (r *Request) ServerError() bool { return r.Status >= 500 }

// Names each part of a request goes by, best first, in lower case and
// without a leading "http." or "http_".
var (
	methodKeys = []string{"method", "request.method", "request_method"}
	routeKeys  = []string{"route", "route_pattern", "path_template"}
	pathKeys   = []string{"path", "url.path", "uri", "url", "request_uri", "target"}
	statusKeys = []string{"status", "status_code", "statuscode", "response.status_code"}

	tookKeys = durationKeys("latency", "duration", "elapsed", "took", "response_time", "responsetime", "request_time", "request_duration")
	dbKeys   = durationKeys("db", "db_time", "db_duration", "database")
)

type durationKey struct {
	name string
	// unit is 0 for a value that carries its own, like "12.5ms".
	unit time.Duration
}

var unitSuffixes = []durationKey{
	{"_ms", time.Millisecond}, {"ms", time.Millisecond}, {"_us", time.Microsecond}, {"_ns", time.Nanosecond},
	{"_s", time.Second}, {"_sec", time.Second}, {"_secs", time.Second}, {"_seconds", time.Second}, {"", 0},
}

func durationKeys(names ...string) (keys []durationKey) {
	for _, name := range names {
		for _, suffix := range unitSuffixes {
			keys = append(keys, durationKey{name + suffix.name, suffix.unit})
		}
	}
	return keys
}

// Parse reads the request a log line describes. ok is false for any other
// line, and for a successful health check.
func Parse(service string, e *logline.Entry) (r Request, ok bool) {
	if e.Summary == "" { // not a JSON object
		return r, false
	}
	_, fields, ok := logline.Fields(e.Text)
	if !ok {
		return r, false
	}
	values := make(map[string]string, len(fields))
	for _, f := range fields {
		if f.Nested != nil {
			continue
		}
		key := strings.ToLower(f.Key)
		key = strings.TrimPrefix(strings.TrimPrefix(key, "http."), "http_")
		if _, dup := values[key]; !dup {
			values[key] = f.Value
		}
	}

	r = Request{Service: service, At: e.Received, Method: strings.ToUpper(first(values, methodKeys))}
	if r.At.IsZero() {
		r.At = e.Time
	}
	if !reMethod.MatchString(r.Method) {
		return r, false
	}
	if r.Status, _ = strconv.Atoi(first(values, statusKeys)); r.Status < 100 || r.Status > 599 {
		return r, false
	}
	// A connection upgraded to a websocket lasts as long as it is used.
	if r.Status == 101 {
		return r, false
	}
	if r.Took, ok = duration(values, tookKeys); !ok {
		return r, false
	}
	if r.Route, ok = route(values, r.Method); !ok {
		return r, false
	}
	if !r.ServerError() && logline.IsProbe("GET "+r.Route+" ") {
		return r, false
	}
	r.DB, r.HasDB = duration(values, dbKeys)
	return r, true
}

var reMethod = regexp.MustCompile(`^[A-Z]{3,10}$`)

func first(values map[string]string, keys []string) string {
	for _, k := range keys {
		if v := values[k]; v != "" {
			return v
		}
	}
	return ""
}

func route(values map[string]string, method string) (string, bool) {
	for _, k := range routeKeys {
		if v, ok := values[k]; ok {
			// Go's ServeMux patterns start with the method.
			v = strings.TrimSpace(strings.TrimPrefix(v, method+" "))
			if v == "" || v == "null" {
				return NoRoute, true
			}
			return v, true
		}
	}
	path := first(values, pathKeys)
	// An absolute URL is a request the app made, not one it served.
	if !strings.HasPrefix(path, "/") {
		return "", false
	}
	return withoutIDs(path), true
}

// withoutIDs replaces the segments of a path that look like ids, so that
// requests for different things count as one route.
func withoutIDs(path string) string {
	path, _, _ = strings.Cut(path, "?")
	path, _, _ = strings.Cut(path, "#")
	segments := strings.Split(path, "/")
	for i, s := range segments {
		if isID(s) {
			segments[i] = ":id"
		}
	}
	return strings.Join(segments, "/")
}

func isID(segment string) bool {
	if plain, err := url.PathUnescape(segment); err == nil {
		segment = plain
	}
	const digits = "0123456789"
	switch {
	case !strings.ContainsAny(segment, digits):
		return false
	case strings.Trim(segment, digits) == "":
		return true
	case len(segment) >= 8 && strings.Trim(strings.ToLower(segment), digits+"abcdef-") == "":
		return true
	}
	return len(segment) >= 20
}

func duration(values map[string]string, keys []durationKey) (time.Duration, bool) {
	for _, k := range keys {
		v, ok := values[k.name]
		if !ok {
			continue
		}
		if k.unit == 0 {
			if d, err := time.ParseDuration(v); err == nil && d > 0 {
				return d, true
			}
			continue
		}
		if n, err := strconv.ParseFloat(v, 64); err == nil && n >= 0 && n*float64(k.unit) < math.MaxInt64 {
			return time.Duration(n * float64(k.unit)), true
		}
	}
	return 0, false
}

// Route is the requests to one route of a service.
type Route struct {
	Service, Method, Path string

	// ClientErrors got a 4xx, and ServerErrors a 5xx.
	ClientErrors, ServerErrors int

	took       []time.Duration
	total      time.Duration
	sorted     bool
	db, dbTook time.Duration
}

func (r *Route) Requests() int { return len(r.took) }

// Total is the time that all the requests took together.
func (r *Route) Total() time.Duration { return r.total }

// Quantile is the time that a share q of the requests took at most.
func (r *Route) Quantile(q float64) time.Duration {
	if !r.sorted {
		slices.Sort(r.took)
		r.sorted = true
	}
	return r.took[max(0, int(math.Ceil(q*float64(len(r.took))))-1)]
}

// DBShare is how much of the time went to the database; ok is false if no
// request said.
func (r *Route) DBShare() (share float64, ok bool) {
	if r.dbTook == 0 {
		return 0, false
	}
	// Queries that run at the same time add up to more than the request.
	return min(1, r.db.Seconds()/r.dbTook.Seconds()), true
}

func (r *Route) add(q *Request) {
	r.took = append(r.took, q.Took)
	r.total += q.Took
	r.sorted = false
	switch {
	case q.ServerError():
		r.ServerErrors++
	case q.Status >= 400:
		r.ClientErrors++
	}
	if q.HasDB {
		r.db += q.DB
		r.dbTook += q.Took
	}
}

// OtherRoutes is where requests go once a Tally holds maxRoutes, as it might
// for an app that logs paths with names in them.
const (
	OtherRoutes = "(other routes)"
	maxRoutes   = 2000
)

// Tally adds up requests by route.
type Tally struct {
	// Oldest and Newest are when the first and last request were made.
	Oldest, Newest time.Time
	routes         map[routeKey]*Route
}

type routeKey struct{ service, method, path string }

func (t *Tally) Add(q Request) {
	if t.routes == nil {
		t.routes = map[routeKey]*Route{}
	}
	key := routeKey{q.Service, q.Method, q.Route}
	if t.routes[key] == nil {
		if len(t.routes) >= maxRoutes {
			key = routeKey{service: q.Service, path: OtherRoutes}
		}
		if t.routes[key] == nil {
			t.routes[key] = &Route{Service: key.service, Method: key.method, Path: key.path}
		}
	}
	t.routes[key].add(&q)
	if t.Oldest.IsZero() || q.At.Before(t.Oldest) {
		t.Oldest = q.At
	}
	if q.At.After(t.Newest) {
		t.Newest = q.At
	}
}

// Routes is every route seen, in no particular order.
func (t *Tally) Routes() []*Route {
	out := make([]*Route, 0, len(t.routes))
	for _, r := range t.routes {
		out = append(out, r)
	}
	return out
}

// Route is the route like r in t, or nil.
func (t *Tally) Route(r *Route) *Route {
	return t.routes[routeKey{r.Service, r.Method, r.Path}]
}
