package storage

import (
	"context"
	"fmt"
	"math"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"j-mon/internal/protocol"
	"j-mon/internal/query"
)

var seriesStart = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

func minute(n int) time.Time { return seriesStart.Add(time.Duration(n) * time.Minute) }

func counterKey(labels string) protocol.SeriesKey {
	return protocol.SeriesKey{
		Source: protocol.SourceID{Service: "checkout"}, Name: "orders", Labels: labels,
		Kind: protocol.KindSum, Temporality: protocol.Cumulative, Monotonic: true,
	}
}

// at is a point at minute n of a counter that began at minute start.
func at(n, start int, v float64) protocol.Point {
	return protocol.Point{At: minute(n), Start: minute(start), Value: &v}
}

func saveSeries(t *testing.T, s *Store, key protocol.SeriesKey, points ...protocol.Point) SeriesResult {
	t.Helper()
	res, err := s.SaveSeries(context.Background(), []protocol.Series{{SeriesKey: key, Points: points}})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func readSeries(t *testing.T, s *Store, name string, since int) []query.Series {
	t.Helper()
	series, err := s.Series(context.Background(), query.SeriesQuery{Metric: name, Since: minute(since)})
	if err != nil {
		t.Fatal(err)
	}
	return series
}

func TestSeriesGrowth(t *testing.T) {
	delta := counterKey(`{}`)
	delta.Temporality = protocol.Delta
	cases := []struct {
		name     string
		key      protocol.SeriesKey
		points   []protocol.Point
		increase float64
		seconds  float64
	}{
		{"baseline from before the window", counterKey(`{}`),
			[]protocol.Point{at(-1, -90, 50), at(0, -90, 100), at(1, -90, 130), at(2, -90, 160)}, 60, 120},
		{"a gap is spanned", counterKey(`{}`),
			[]protocol.Point{at(0, -90, 100), at(10, -90, 700)}, 600, 600},
		{"started in the window", counterKey(`{}`),
			[]protocol.Point{at(2, 1, 5), at(3, 1, 11)}, 11, 120},
		{"restart announced by its start time", counterKey(`{}`),
			[]protocol.Point{at(0, -90, 100), at(1, -90, 110), at(3, 2, 200), at(4, 2, 201)}, 211, 240},
		{"restart without a new start time", counterKey(`{}`),
			[]protocol.Point{at(0, -90, 100), at(1, -90, 110), at(2, -90, 4)}, 14, 120},
		{"old and new process overlap in a deploy", counterKey(`{}`),
			[]protocol.Point{at(0, -90, 100), at(2, 1, 5), at(3, -90, 120), at(4, 1, 9)}, 29, 240},
		{"one reading says nothing", counterKey(`{}`), []protocol.Point{at(0, -90, 100)}, 0, 0},
		{"delta", delta, []protocol.Point{at(1, 0, 5), at(2, 1, 7), at(4, 3, 1)}, 13, 240},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := testStore(t)
			saveSeries(t, s, tc.key, tc.points...)
			series := readSeries(t, s, "orders", 0)
			if len(series) != 1 || series[0].Counter == nil {
				t.Fatalf("Series = %+v", series)
			}
			c := series[0].Counter
			if c.Increase != tc.increase || c.To.Sub(c.From).Seconds() != tc.seconds {
				t.Errorf("grew %v over %vs, want %v over %vs", c.Increase, c.To.Sub(c.From).Seconds(), tc.increase, tc.seconds)
			}
			if _, ok := c.PerSec(); ok != (tc.seconds > 0) {
				t.Errorf("rate known = %v", ok)
			}
		})
	}
}

// TestFirstErrorIsCounted covers a counter that appears long after its app
// started. Its first reading is all the evidence there is of the error.
func TestFirstErrorIsCounted(t *testing.T) {
	s := testStore(t)
	saveSeries(t, s, counterKey(`{"status":"200"}`), at(0, -90, 100), at(1, -90, 110), at(2, -90, 120))
	saveSeries(t, s, counterKey(`{"status":"500"}`), at(1, -90, 1), at(2, -90, 1))
	for _, got := range readSeries(t, s, "orders", 0) {
		want := map[string]float64{"200": 20, "500": 1}[got.Labels["status"]]
		if got.Counter.Increase != want {
			t.Errorf("status %s grew %v, want %v", got.Labels["status"], got.Counter.Increase, want)
		}
		if seconds := got.Counter.To.Sub(got.Counter.From).Seconds(); seconds != 120 {
			t.Errorf("status %s covers %vs, want the 120 its source reported for", got.Labels["status"], seconds)
		}
	}
}

func TestSeriesHistogram(t *testing.T) {
	s := testStore(t)
	key := counterKey(`{}`)
	key.Kind, key.Bounds = protocol.KindHistogram, "[0.1,1]"
	point := func(n int, sum float64, buckets ...uint64) protocol.Point {
		p := at(n, -90, sum)
		p.Buckets = buckets
		for _, b := range buckets {
			p.Count += b
		}
		return p
	}
	saveSeries(t, s, key, point(0, 10, 5, 5, 0), point(1, 14, 13, 6, 1), point(2, 15, 14, 6, 300))
	h := readSeries(t, s, "orders", 0)[0].Histogram
	if h == nil || h.Increase != 310 || *h.Sum != 5 || fmt.Sprint(h.Buckets) != "[9 1 300]" || fmt.Sprint(h.Bounds) != "[0.1 1]" {
		t.Errorf("Histogram = %+v", h)
	}
}

func TestSeriesLevel(t *testing.T) {
	s := testStore(t)
	key := counterKey(`{}`)
	key.Monotonic = false
	saveSeries(t, s, key, at(-1, -90, 1000), at(0, -90, 4), at(1, -90, 1), at(2, -90, 7))
	got := readSeries(t, s, "orders", 0)[0]
	if got.Level == nil || *got.Level != (query.Level{Last: 7, Min: 1, Max: 7, Avg: 4}) || !got.LastSeen.Equal(minute(2)) {
		t.Errorf("Series = %+v, Level = %+v", got, got.Level)
	}
}

func TestSaveSeriesIsIdempotent(t *testing.T) {
	s := testStore(t)
	key := counterKey(`{}`)
	if res := saveSeries(t, s, key, at(0, -1, 1), at(1, -1, 2)); res.Accepted != 2 || res.Duplicate != 0 {
		t.Errorf("first save = %+v", res)
	}
	if res := saveSeries(t, s, key, at(1, -1, 2), at(2, -1, 3)); res.Accepted != 1 || res.Duplicate != 1 {
		t.Errorf("retry = %+v", res)
	}
}

func TestSeriesCapPerSource(t *testing.T) {
	s := testStore(t)
	var series []protocol.Series
	for i := range MaxSeriesPerSource + 5 {
		series = append(series, protocol.Series{SeriesKey: counterKey(fmt.Sprintf(`{"user":"%d"}`, i)),
			Points: []protocol.Point{at(0, -1, 1), at(1, -1, 1)}})
	}
	res, err := s.SaveSeries(context.Background(), series)
	if err != nil {
		t.Fatal(err)
	}
	if res.Rejected.Total() != 10 || !strings.Contains(res.Rejected.String(), "limit") || res.Accepted != 2*MaxSeriesPerSource {
		t.Errorf("accepted %d, rejected %q", res.Accepted, res.Rejected.String())
	}

	if res := saveSeries(t, s, counterKey(`{"user":"0"}`), at(2, -1, 1)); res.Accepted != 1 {
		t.Errorf("a series already known was refused at the cap: %+v", res)
	}
	other := counterKey(`{}`)
	other.Source.Service = "search"
	if res := saveSeries(t, s, other, at(0, -1, 1)); res.Accepted != 1 {
		t.Errorf("one source's cap applied to another: %+v", res)
	}
}

func TestSeriesCapOverall(t *testing.T) {
	s := testStore(t)
	saveSeries(t, s, counterKey(`{}`), at(0, -1, 1))
	if _, err := s.db.Exec(`
		WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < ?)
		INSERT INTO metric_series (source_id, name, scope, unit, kind, temporality, monotonic, labels, bounds)
		SELECT 1, 'filler', '', '', 'gauge', '', 0, i, '' FROM n`, MaxSeries-1); err != nil {
		t.Fatal(err)
	}
	other := counterKey(`{}`)
	other.Source.Service = "search"
	if res := saveSeries(t, s, other, at(0, -1, 1)); res.Accepted != 0 || res.Rejected.Total() != 1 {
		t.Errorf("SaveSeries past the overall cap = %+v", res)
	}
}

func TestPruneFreesEmptySeries(t *testing.T) {
	s := testStore(t)
	saveSeries(t, s, counterKey(`{"old":"yes"}`), at(0, -1, 1))
	saveSeries(t, s, counterKey(`{"old":"no"}`), at(0, -1, 1), at(10, -1, 1))
	gone := counterKey(`{}`)
	gone.Source.Service = "retired"
	saveSeries(t, s, gone, at(0, -1, 1))

	removed, err := s.Prune(context.Background(), minute(5))
	if err != nil || removed != 3 {
		t.Fatalf("Prune = %d, %v; want 3", removed, err)
	}
	sources, err := s.MetricSources(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(sources) != 1 || sources[0].Service != "checkout" || sources[0].Metrics[0].Series != 1 {
		t.Errorf("sources left = %+v", sources)
	}
}

func TestBucketsRoundTrip(t *testing.T) {
	want := []uint64{0, 1, 127, 128, math.MaxInt64}
	got, err := unpackBuckets(packBuckets(want))
	if err != nil || fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("got %v, %v", got, err)
	}
	if _, err := unpackBuckets([]byte{0x80}); err == nil {
		t.Error("a truncated histogram was read")
	}
}

// TestOldDatabaseGainsSeriesTables opens a database as the previous release
// left it: the same schema version, without the app metric tables.
func TestOldDatabaseGainsSeriesTables(t *testing.T) {
	path := filepath.Join(t.TempDir(), "j-mon.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	save(t, s, report("web-01", 0, 1))
	if _, err := s.db.Exec(`DROP TABLE metric_points; DROP TABLE metric_series; DROP TABLE metric_sources`); err != nil {
		t.Fatal(err)
	}
	s.Close()

	if s, err = Open(path); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	h, err := s.Host(context.Background(), "web-01", 10)
	if err != nil || len(h.Samples) != 2 {
		t.Errorf("old samples = %+v, %v", h, err)
	}
	if res := saveSeries(t, s, counterKey(`{}`), at(0, -1, 1)); res.Accepted != 1 {
		t.Errorf("SaveSeries = %+v", res)
	}
}
