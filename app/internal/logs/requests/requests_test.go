package requests

import (
	"fmt"
	"testing"
	"time"

	"j-mon/internal/logs/logline"
)

func parse(t *testing.T, line string) (Request, bool) {
	t.Helper()
	var p logline.Parser
	e, ok := p.Next(line)
	if !ok {
		t.Fatalf("no entry from %q", line)
	}
	return Parse("web", &e)
}

func TestParse(t *testing.T) {
	cases := []struct {
		line string
		want string // method, route, status, time and database time
	}{
		{`{"event":"http.request","method":"GET","route":"/orders/:id","status":200,"latency_ms":12.5,"db_ms":10}`, "GET /orders/:id 200 12.5ms 10ms"},
		{`{"cursor":"c","t":1765000000000000,"src":"web","msg":"{\"method\":\"get\",\"route\":\"/a\",\"status\":\"503\",\"duration_s\":2}"}`, "GET /a 503 2s -"},
		{`{"http.request.method":"POST","http.route":"/a","http.response.status_code":201,"duration_us":1500}`, "POST /a 201 1.5ms -"},
		{`{"method":"GET","route":"GET /items/{id}","status":200,"elapsed":"1.5s"}`, "GET /items/{id} 200 1.5s -"},
		{`{"method":"GET","route":"","path":"/wp-admin","status":404,"latency_ms":1}`, "GET (no route) 404 1ms -"},
		{`{"method":"GET","path":"/orders/123/lines?page=2","statusCode":200,"responseTime":1,"response_time_ms":3}`, "GET /orders/:id/lines 200 3ms -"},
		{`{"method":"GET","url":"/u/7f9c24e8-3b12-4fef-91e0-5d6a7b8c9d00/v2/oauth2","status":200,"latency_ms":0}`, "GET /u/:id/v2/oauth2 200 0s -"},
		{`{"method":"GET","route":"/health","status":503,"latency_ms":1}`, "GET /health 503 1ms -"},

		{line: `{"method":"GET","route":"/health","status":200,"latency_ms":1}`},
		{line: `{"method":"GET","route":"/a","status":200}`},
		{line: `{"method":"GET","route":"/a","status":200,"duration":12}`},
		{line: `{"method":"GET","route":"/a","status":200,"latency_ms":-1}`},
		{line: `{"method":"GET","route":"/a","status":"ok","latency_ms":1}`},
		{line: `{"method":"GET","route":"/ws","status":101,"latency_ms":900000}`},
		{line: `{"method":"GET","url":"https://api.example.com/a","status":200,"latency_ms":1}`},
		{line: `{"method":"recalculate totals","path":"/a","status":200,"latency_ms":1}`},
		{line: `{"route":"/a","status":200,"latency_ms":1}`},
		{line: `192.0.2.1 - - [16/Nov/2026:10:00:00 +0000] "GET /a HTTP/1.1" 200 12 "-" "curl"`},
		{line: `[GIN] 2026/11/16 - 21:12:45 | 200 | 83ms | 192.0.2.1 | GET "/a"`},
	}
	for _, tc := range cases {
		r, ok := parse(t, tc.line)
		got := ""
		if ok {
			db := "-"
			if r.HasDB {
				db = r.DB.String()
			}
			got = fmt.Sprintf("%s %s %d %s %s", r.Method, r.Route, r.Status, r.Took, db)
		}
		if got != tc.want {
			t.Errorf("%s\n got %q\nwant %q", tc.line, got, tc.want)
		}
	}
}

func TestWithoutIDs(t *testing.T) {
	for in, want := range map[string]string{
		"/":                               "/",
		"/api/v1/users":                   "/api/v1/users",
		"/users/42/":                      "/users/:id/",
		"/commit/2e54895a":                "/commit/:id",
		"/files/deadbeef":                 "/files/deadbeef",
		"/s/aGVsbG8gd29ybGQgMTIzNDU2Nzg5": "/s/:id",
		"/a%2Fb?token=1":                  "/a%2Fb",
	} {
		if got := withoutIDs(in); got != want {
			t.Errorf("withoutIDs(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestTally(t *testing.T) {
	const ms = time.Millisecond
	start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	var tally Tally
	for i := 100; i >= 1; i-- {
		r := Request{Service: "web", Method: "GET", Route: "/a", Status: 200, At: start.Add(time.Duration(i) * time.Minute), Took: time.Duration(i) * ms}
		switch {
		case i <= 2:
			r.Status = 500
		case i <= 5:
			r.Status = 404
		case i == 100:
			r.HasDB, r.DB = true, 25*ms
		}
		tally.Add(r)
	}
	tally.Add(Request{Service: "web", Method: "GET", Route: "/b", Status: 200, At: start.Add(time.Hour), Took: ms, HasDB: true, DB: 3 * ms})

	a := tally.Route(&Route{Service: "web", Method: "GET", Path: "/a"})
	if a.Requests() != 100 || a.Quantile(0.5) != 50*ms || a.Quantile(0.95) != 95*ms || a.Quantile(1) != 100*ms || a.ServerErrors != 2 || a.ClientErrors != 3 {
		t.Errorf("/a: %d requests, %s %s %s, %d 5xx, %d 4xx", a.Requests(), a.Quantile(0.5), a.Quantile(0.95), a.Quantile(1), a.ServerErrors, a.ClientErrors)
	}
	if share, ok := a.DBShare(); !ok || share != 0.25 {
		t.Errorf("/a database share = %v, %t: only the request that said counts", share, ok)
	}
	if share, _ := tally.Route(&Route{Service: "web", Method: "GET", Path: "/b"}).DBShare(); share != 1 {
		t.Errorf("/b database share = %v, want at most 1", share)
	}
	if !tally.Oldest.Equal(start.Add(time.Minute)) || !tally.Newest.Equal(start.Add(100*time.Minute)) {
		t.Errorf("from %s to %s", tally.Oldest, tally.Newest)
	}
}

func TestTallyIsBounded(t *testing.T) {
	var tally Tally
	for i := range 3 * maxRoutes {
		tally.Add(Request{Service: "web", Method: "GET", Route: fmt.Sprintf("/user-%d", i), Status: 200})
	}
	if n := len(tally.Routes()); n != maxRoutes+1 {
		t.Errorf("%d routes", n)
	}
	if other := tally.Route(&Route{Service: "web", Path: OtherRoutes}); other == nil || other.Requests() != 2*maxRoutes {
		t.Errorf("other routes = %+v", other)
	}
}

func TestSlowest(t *testing.T) {
	s := Slowest{Method: "GET", Path: "/a"}
	add := func(method, route string, status, took int) {
		s.Add(Request{Service: "web", Method: method, Route: route, Status: status, Took: time.Duration(took), At: time.Unix(int64(took), 0)},
			&logline.Entry{Text: fmt.Sprint(took)})
	}
	for i := range 5 * maxKept {
		add("GET", "/a", 200, i+1000)
	}
	add("GET", "/a", 500, 1)
	add("POST", "/a", 200, 99999)
	add("GET", "/b", 200, 99999)

	if s.Matched != 5*maxKept+1 {
		t.Errorf("matched %d", s.Matched)
	}
	lines := s.Lines(false).Entries
	if len(lines) != maxKept+1 || lines[0].Text != fmt.Sprint(5*maxKept+999) || lines[maxKept].Text != "1" {
		t.Errorf("%d lines, from %q to %q", len(lines), lines[0].Text, lines[len(lines)-1].Text)
	}
	if last := s.Lines(true).Entries; last[0].Text != "1" {
		t.Errorf("slowest last starts with %q", last[0].Text)
	}
}

func TestParseRoute(t *testing.T) {
	for in, want := range map[string][2]string{
		"GET /a/:id":     {"GET", "/a/:id"},
		"post /a":        {"POST", "/a"},
		"/a":             {"", "/a"},
		"(no route)":     {"", "(no route)"},
		"GET (no route)": {"GET", "(no route)"},
	} {
		if method, path := ParseRoute(in); method != want[0] || path != want[1] {
			t.Errorf("ParseRoute(%q) = %q, %q", in, method, path)
		}
	}
}
