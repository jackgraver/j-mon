package storage

import (
	"context"
	"errors"
	"testing"
	"time"

	"j-mon/internal/query"
)

func TestFilesystemHistoryKeepsTheNewestOfEachSlice(t *testing.T) {
	s := testStore(t)
	// Steps are 10s apart. Slices of 30s from base hold 1-3, 4-6, 7-9 and
	// 10-12, of which the third has no samples.
	save(t, s, report("web-01", 0, 1, 2, 3, 4, 5, 11))
	save(t, s, report("web-02", 6, 9))

	got, err := s.FilesystemHistory(context.Background(), "web-01",
		query.FilesystemFilter{From: base, To: base.Add(2 * time.Minute), Points: 4})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].MountPoint != "/" || got[1].MountPoint != "/data" {
		t.Fatalf("series = %+v", got)
	}
	for _, series := range got {
		var steps []int
		for _, r := range series.Readings {
			steps = append(steps, int(r.At.Sub(base)/(10*time.Second)))
		}
		if len(steps) != 3 || steps[0] != 11 || steps[1] != 5 || steps[2] != 3 {
			t.Errorf("%s: steps %v, want [11 5 3]", series.MountPoint, steps)
		}
	}
	if r := got[0].Readings[0]; r.UsedBytes != 48<<30 || r.AvailableBytes != 47<<30 || r.InodesUsed != 100 || r.InodesTotal != 1000 {
		t.Errorf("reading = %+v", r)
	}
}

func TestFilesystemHistoryRefusals(t *testing.T) {
	s := testStore(t)
	save(t, s, report("web-01", 0))
	ok := query.FilesystemFilter{From: base, To: base.Add(time.Hour), Points: 4}
	if _, err := s.FilesystemHistory(context.Background(), "nope", ok); !errors.Is(err, query.ErrNoHost) {
		t.Errorf("unknown host: %v", err)
	}
	if _, err := s.FilesystemHistory(context.Background(), "web-01", query.FilesystemFilter{}); !errors.Is(err, query.ErrBadRange) {
		t.Errorf("empty filter: %v", err)
	}
}
