package storage

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"j-mon/internal/protocol"
	"j-mon/internal/query"
)

func agentSample(at time.Time, a *protocol.AgentHealth) protocol.Sample {
	return protocol.Sample{At: at, Memory: protocol.Memory{TotalBytes: 100}, Agent: a}
}

func lost(n uint64) *protocol.AgentHealth {
	return &protocol.AgentHealth{AgentCounts: protocol.AgentCounts{SamplesLost: n}}
}

func TestDatabaseFromBeforeAgentHealthGainsIt(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "j-mon.db")
	store, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	host := protocol.Host{ID: "web-01"}
	if _, err := store.SaveReport(ctx, &protocol.Report{Host: host, Samples: []protocol.Sample{agentSample(base, nil)}}, base); err != nil {
		t.Fatal(err)
	}
	store.Close()
	old, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := old.Exec(`DROP TABLE agent_samples`); err != nil {
		t.Fatal(err)
	}
	old.Close()

	if store, err = Open(path); err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	oldest, cpu, mem := base.Add(-time.Hour), 1.5, uint64(9)
	want := &protocol.AgentHealth{
		BacklogBytes: 1, BacklogLimitBytes: 2, OldestAt: &oldest,
		AgentCounts: protocol.AgentCounts{SamplesLost: 3, FilesThinned: 4, FilesDropped: 5, FilesDamaged: 6},
		CPUSecs:     &cpu, MemBytes: &mem,
	}
	samples := []protocol.Sample{agentSample(base.Add(time.Second), want), agentSample(base.Add(2*time.Second), lost(0))}
	if _, err := store.SaveReport(ctx, &protocol.Report{Host: host, Samples: samples}, base); err != nil {
		t.Fatal(err)
	}
	h, err := store.Host(ctx, "web-01", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(h.Samples) != 3 || !reflect.DeepEqual(h.Samples[0].Agent, lost(0)) || !reflect.DeepEqual(h.Samples[1].Agent, want) || h.Samples[2].Agent != nil {
		t.Errorf("agent = %+v, %+v, %+v", h.Samples[0].Agent, h.Samples[1].Agent, h.Samples[2].Agent)
	}

	if _, err := store.Prune(ctx, base.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := store.db.QueryRow(`SELECT COUNT(*) FROM agent_samples`).Scan(&left); err != nil || left != 0 {
		t.Errorf("%d rows outlived their samples, %v", left, err)
	}
}

func TestAgentChangesGoByWhenSamplesArrived(t *testing.T) {
	ctx := context.Background()
	store, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	day := func(n int) time.Time { return base.AddDate(0, 0, n) }
	save := func(receivedAt time.Time, samples ...protocol.Sample) {
		t.Helper()
		if _, err := store.SaveReport(ctx, &protocol.Report{Host: protocol.Host{ID: "web-01"}, Samples: samples}, receivedAt); err != nil {
			t.Fatal(err)
		}
	}
	save(day(1), agentSample(day(0), lost(1)), agentSample(day(1), lost(2)))
	// Away for a week, and then all of it at once.
	save(day(8), agentSample(day(2), lost(2)), agentSample(day(3), lost(9)), agentSample(day(4), nil), agentSample(day(5), lost(9)), agentSample(day(8), lost(10)))

	reading := func(n int, lost uint64) query.AgentReading {
		return query.AgentReading{At: day(n), AgentCounts: protocol.AgentCounts{SamplesLost: lost}}
	}
	for name, tc := range map[string]struct {
		since time.Time
		want  []query.AgentReading
	}{
		"what arrived today": {day(7), []query.AgentReading{reading(1, 2), reading(3, 9), reading(8, 10)}},
		"everything":         {day(0), []query.AgentReading{reading(0, 1), reading(1, 2), reading(3, 9), reading(8, 10)}},
		"nothing since":      {day(9), []query.AgentReading{reading(8, 10)}},
	} {
		if got, err := store.AgentChanges(ctx, "web-01", tc.since); err != nil || !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s = %+v, %v; want %+v", name, got, err, tc.want)
		}
	}
	if _, err := store.AgentChanges(ctx, "nope", day(0)); !errors.Is(err, query.ErrNoHost) {
		t.Errorf("unknown host: %v", err)
	}
}
