package storage

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"j-mon/internal/protocol"
	"j-mon/internal/query"
)

// TestSeriesScale measures file size and query speed over months of app
// metrics. It takes minutes and gigabytes, so it only runs when asked:
//
//	J_MON_SCALE_DAYS=90 J_MON_SCALE_DIR=/var/tmp go test ./internal/storage -run SeriesScale -v -timeout 2h
//
// J_MON_SCALE_BATCH is how many minutes each transaction covers. 1 is what a
// live app does; more is quicker and packs the file a little tighter.
func TestSeriesScale(t *testing.T) {
	days := scaleSetting(t, "J_MON_SCALE_DAYS", 0)
	if days == 0 {
		t.Skip("J_MON_SCALE_DAYS is not set")
	}
	batch := scaleSetting(t, "J_MON_SCALE_BATCH", 1)
	dir, err := os.MkdirTemp(os.Getenv("J_MON_SCALE_DIR"), "j-mon-scale-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	path := filepath.Join(dir, "scale.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	const hosts = 20
	ctx := context.Background()
	end := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	minutes := days * 24 * 60
	begin := end.Add(-time.Duration(minutes) * time.Minute)
	began := time.Now()
	points := 0
	for from := 0; from < minutes; from += batch {
		for host := range hosts {
			series := scaleSeries(host, begin, from+1, min(from+batch, minutes))
			res, err := s.SaveSeries(ctx, series)
			if err != nil {
				t.Fatal(err)
			}
			points += res.Accepted
		}
	}
	took := time.Since(began)
	if _, err := s.db.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%d days, %d hosts: %d points in %s (%.0f/s); %.0f MB, %.1f bytes a point", days, hosts, points,
		took.Round(time.Second), float64(points)/took.Seconds(), float64(info.Size())/1e6, float64(info.Size())/float64(points))

	measure := func(name string, f func() error) {
		began := time.Now()
		if err := f(); err != nil {
			t.Fatal(err)
		}
		t.Logf("%-32s %s", name, time.Since(began).Round(100*time.Microsecond))
	}
	measure("list sources", func() error { _, err := s.MetricSources(ctx); return err })
	for _, d := range []int{0, 1, 7, 14, 30, 90} {
		window, name := time.Duration(d)*24*time.Hour, fmt.Sprintf("%dd", d)
		if d == 0 {
			window, name = time.Hour, "1h"
		}
		if d > days {
			break
		}
		for _, source := range []string{"app-07", ""} {
			label := name + " routes, one app"
			if source == "" {
				label = name + " routes, every app"
			}
			measure(label, func() error {
				_, err := s.Series(ctx, query.SeriesQuery{Metric: query.HTTPMetrics[0], Source: source, Since: end.Add(-window)})
				return err
			})
		}
	}
	measure("sweep one hour", func() error { _, err := s.Prune(ctx, begin.Add(time.Hour)); return err })
	measure("sweep one day", func() error { _, err := s.Prune(ctx, begin.Add(24*time.Hour)); return err })
}

func scaleSetting(t *testing.T, name string, fallback int) int {
	raw := os.Getenv(name)
	if raw == "" {
		return fallback
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 {
		t.Fatalf("%s = %q, want a positive number", name, raw)
	}
	return n
}

// scaleSeries is one app's exports for the minutes from first to last: ten
// routes with two statuses each, and ten gauges and counters. It redeploys
// every three days.
func scaleSeries(host int, begin time.Time, first, last int) []protocol.Series {
	const deployEvery = 3 * 24 * 60
	source := protocol.SourceID{Service: fmt.Sprintf("app-%02d", host), Host: fmt.Sprintf("host-%02d", host)}
	at := func(minute int) time.Time { return begin.Add(time.Duration(minute) * time.Minute) }
	var out []protocol.Series
	for i := range 30 {
		series := protocol.Series{SeriesKey: protocol.SeriesKey{Source: source, Temporality: protocol.Cumulative, Monotonic: true}}
		if i < 20 {
			series.Name, series.Unit, series.Kind = query.HTTPMetrics[0], "s", protocol.KindHistogram
			series.Bounds = "[0.005,0.01,0.025,0.05,0.075,0.1,0.25,0.5,0.75,1,2.5,5,7.5,10]"
			series.Labels = fmt.Sprintf(`{"http.request.method":"GET","http.response.status_code":"%d","http.route":"/api/v1/things/%d"}`,
				[]int{200, 500}[i%2], i/2)
		} else {
			series.Name, series.Kind, series.Labels = fmt.Sprintf("app.metric.%d", i), protocol.KindSum, `{}`
			if i%2 == 0 {
				series.Kind, series.Temporality, series.Monotonic = protocol.KindGauge, "", false
			}
		}
		for minute := first; minute <= last; minute++ {
			// A deploy resets the counters and is seen a minute later.
			uptime := (minute-1)%deployEvery + 1
			p := protocol.Point{At: at(minute), Start: at(minute - uptime)}
			seen := uint64(uptime * (1 + i*7))
			value := float64(seen) * 0.0437
			p.Value = &value
			if series.Kind == protocol.KindHistogram {
				p.Buckets = make([]uint64, 15)
				for b, share := range []uint64{10, 25, 30, 15, 8, 5, 4, 2, 1} {
					p.Buckets[b] = seen * share / 100
					p.Count += p.Buckets[b]
				}
			}
			series.Points = append(series.Points, p)
		}
		out = append(out, series)
	}
	return out
}
