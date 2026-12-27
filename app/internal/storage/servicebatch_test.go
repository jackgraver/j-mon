package storage

import (
	"context"
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	"j-mon/internal/protocol"
)

// TestServicesInABatchMatchOneSampleAtATime saves the same random samples as
// batches and one by one, with names changing, samples out of order and
// samples sent twice, and expects identical rows.
func TestServicesInABatchMatchOneSampleAtATime(t *testing.T) {
	for seed := range uint64(60) {
		batched, single := testStore(t), testStore(t)
		rng := rand.New(rand.NewPCG(seed, 1))
		for range 6 {
			r := randomServices(rng)
			saveReport(t, batched, r)
			for _, smp := range r.Samples {
				saveReport(t, single, &protocol.Report{Host: r.Host, Samples: []protocol.Sample{smp}})
			}
		}
		if got, want := dumpServices(t, batched), dumpServices(t, single); got != want {
			t.Fatalf("seed %d: batched\n%s\none by one\n%s", seed, got, want)
		}
	}
}

func saveReport(t *testing.T, s *Store, r *protocol.Report) {
	t.Helper()
	if _, err := s.SaveReport(context.Background(), r, time.UnixMilli(0)); err != nil {
		t.Fatal(err)
	}
}

func randomServices(rng *rand.Rand) *protocol.Report {
	base := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	r := &protocol.Report{Host: protocol.Host{ID: fmt.Sprint("host-", rng.IntN(2))}}
	for range 1 + rng.IntN(12) {
		smp := protocol.Sample{At: base.Add(time.Duration(rng.IntN(40)) * time.Second)}
		if rng.IntN(5) > 0 {
			smp.Services = []protocol.Service{}
			for id := range 3 {
				if rng.IntN(4) == 0 {
					continue
				}
				cpu := rng.Float64()
				s := protocol.Service{Kind: protocol.KindContainer, ID: fmt.Sprint("id-", id), Name: fmt.Sprint("name-", rng.IntN(3)), CPUSecs: &cpu}
				if rng.IntN(2) == 0 {
					s.Container, s.Project = fmt.Sprint("container-", rng.IntN(2)), fmt.Sprint("project-", rng.IntN(2))
				}
				smp.Services = append(smp.Services, s)
			}
		}
		r.Samples = append(r.Samples, smp)
	}
	return r
}

func dumpServices(t *testing.T, s *Store) string {
	t.Helper()
	var out strings.Builder
	for _, q := range []string{
		`SELECT concat_ws('|', id, host_id, kind, instance, name, container, project, first_seen_ms, last_seen_ms) FROM services ORDER BY id`,
		`SELECT concat_ws('|', service_id, at_ms, cpu_secs) FROM service_samples ORDER BY service_id, at_ms`,
		`SELECT concat_ws('|', host_id, at_ms) FROM service_scans ORDER BY host_id`,
	} {
		rows, err := s.db.Query(q)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				t.Fatal(err)
			}
			fmt.Fprintln(&out, line)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		rows.Close()
	}
	return out.String()
}
