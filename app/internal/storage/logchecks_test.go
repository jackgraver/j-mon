package storage

import (
	"context"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"j-mon/internal/logs/errcount"
	"j-mon/internal/logs/logcheck"
	"j-mon/internal/logs/requests"
)

func TestLogCheck(t *testing.T) {
	ctx := context.Background()
	s, err := Open(filepath.Join(t.TempDir(), "j-mon.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if got, err := s.LogCheck(ctx, "web-01"); got != nil || err != nil {
		t.Fatalf("before any: %+v, %v", got, err)
	}
	// Request times are kept to the millisecond, and Through exactly.
	at := time.UnixMilli(1767100000123)
	want := &logcheck.Snapshot{
		At:     at,
		Errors: &errcount.Counts{Earlier: time.Hour, Services: []errcount.Service{{Service: "web", Recent: 1, Times: []time.Time{at}}}},
		Requests: []requests.History{
			{Service: "quiet", Through: at},
			{Service: "web", Through: at.Add(time.Microsecond), Unread: "no", Requests: []requests.Request{
				{Service: "web", Method: "GET", Route: "/a", At: at, Took: time.Second, Status: 200},
				{Service: "web", Method: "GET", Route: "/b", At: at.Add(-time.Hour), Took: 5, Status: 500},
				{Service: "web", Method: "GET", Route: "/a", At: at.Add(time.Hour), Took: 0, Status: 200},
			}},
		},
	}
	if err := s.SaveLogCheck(ctx, "web-01", want); err != nil {
		t.Fatal(err)
	}
	got, err := s.LogCheck(ctx, "web-01")
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, %v\nwant %+v", got, err, want)
	}
	if _, err := s.db.Exec("UPDATE log_checks SET data = x'00'"); err != nil {
		t.Fatal(err)
	}
	if got, err := s.LogCheck(ctx, "web-01"); got != nil || err != nil {
		t.Errorf("damaged: %+v, %v", got, err)
	}
	if _, err := s.Prune(ctx, at.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := s.db.QueryRow("SELECT COUNT(*) FROM log_checks").Scan(&n); err != nil || n != 0 {
		t.Errorf("%d left, %v", n, err)
	}
}
