package storage

import (
	"cmp"
	"context"
	"database/sql"
	"fmt"
	"slices"
	"time"

	"j-mon/internal/protocol"
	"j-mon/internal/query"
	"j-mon/internal/storage/db"
)

// serviceRun is consecutive readings of one service under the same names.
type serviceRun struct {
	row      db.UpsertServiceParams
	readings []serviceReading
}

type serviceReading struct {
	atMs int64
	*protocol.Service
}

// saveServices stores the services of samples not stored before. Upserting a
// service once per run, with the run's earliest and latest times, leaves the
// same row as once per reading: which names win depends only on the newest
// time they were seen and on the names stored before.
func saveServices(ctx context.Context, q *db.Queries, hostID string, samples []*protocol.Sample) error {
	runs, scannedMs, scanned := serviceRuns(hostID, samples)
	if !scanned {
		return nil
	}
	if err := q.UpsertServiceScan(ctx, db.UpsertServiceScanParams{HostID: hostID, AtMs: scannedMs}); err != nil {
		return fmt.Errorf("record service scan: %w", err)
	}
	for _, run := range runs {
		id, err := q.UpsertService(ctx, run.row)
		if err != nil {
			return fmt.Errorf("upsert service %q: %w", run.row.Name, err)
		}
		for _, s := range run.readings {
			var state *string
			if s.State != protocol.StateUnknown {
				known := string(s.State)
				state = &known
			}
			if err := q.InsertServiceSample(ctx, db.InsertServiceSampleParams{
				ServiceID: id, AtMs: s.atMs, State: state,
				StartedMs: msPtr(s.StartedAt), FinishedMs: msPtr(s.FinishedAt), ExitCode: s.ExitCode, StoppedByUser: s.StoppedByUser,
				CpuSecs: s.CPUSecs, MemBytes: s.MemBytes, MemLimitBytes: s.MemLimitBytes, Restarts: s.Restarts, OomKills: s.OOMKills,
			}); err != nil {
				return fmt.Errorf("insert reading of service %q: %w", s.Name, err)
			}
		}
	}
	return nil
}

// serviceRuns groups the samples' services into runs, ordered by first
// reading. scanned is false if no sample says what the host was running;
// otherwise scannedMs is the newest that does.
func serviceRuns(hostID string, samples []*protocol.Sample) (runs []*serviceRun, scannedMs int64, scanned bool) {
	type key struct {
		kind     protocol.ServiceKind
		instance string
	}
	current := map[key]*serviceRun{}
	for _, smp := range samples {
		if smp.Services == nil {
			continue
		}
		at := msOf(smp.At)
		if !scanned || at > scannedMs {
			scannedMs, scanned = at, true
		}
		for i := range smp.Services {
			s := &smp.Services[i]
			k := key{s.Kind, s.ID}
			run := current[k]
			if run == nil || run.row.Name != s.Name || run.row.Container != s.Container || run.row.Project != s.Project {
				run = &serviceRun{row: db.UpsertServiceParams{
					HostID: hostID, Kind: s.Kind, Instance: s.ID, Name: s.Name, Container: s.Container, Project: s.Project,
					FirstSeenMs: at, LastSeenMs: at,
				}}
				current[k] = run
				runs = append(runs, run)
			}
			run.row.FirstSeenMs = min(run.row.FirstSeenMs, at)
			run.row.LastSeenMs = max(run.row.LastSeenMs, at)
			run.readings = append(run.readings, serviceReading{at, s})
		}
	}
	return runs, scannedMs, scanned
}

// pruneServices follows Prune: readings older than the cutoff go, and the
// services left with none. The scan goes with them, so a host long silent
// reads as unknown rather than as running nothing.
func (s *Store) pruneServices(ctx context.Context, cutoff time.Time) error {
	ms := msOf(cutoff)
	if err := s.q.PruneServiceSamples(ctx, ms); err != nil {
		return fmt.Errorf("prune service readings: %w", err)
	}
	if err := s.q.PruneServices(ctx, ms); err != nil {
		return fmt.Errorf("prune services: %w", err)
	}
	if err := s.q.PruneServiceScans(ctx, ms); err != nil {
		return fmt.Errorf("prune service scans: %w", err)
	}
	return nil
}

type storedService struct {
	query.ServiceIdentity
	id         int64
	instance   string
	lastSeenMs int64
}

func (s *Store) loadServiceRows(ctx context.Context, hostID string) ([]storedService, error) {
	rows, err := s.q.ListServices(ctx, hostID)
	if err != nil {
		return nil, fmt.Errorf("select services: %w", err)
	}
	var out []storedService
	for _, r := range rows {
		out = append(out, storedService{
			ServiceIdentity: query.ServiceIdentity{
				Key:  string(r.Kind) + "/" + cmp.Or(r.Container, r.Instance),
				Kind: r.Kind, Name: r.Name, Container: r.Container, Project: r.Project,
			},
			id: r.ID, instance: r.Instance, lastSeenMs: r.LastSeenMs,
		})
	}
	return out, nil
}

// loadReadings returns up to limit of one service row's readings in
// [fromMs, toMs], newest first, with nothing derived.
func (s *Store) loadReadings(ctx context.Context, svc storedService, fromMs, toMs int64, limit int) ([]query.ServiceReading, error) {
	rows, err := s.q.ListServiceSamples(ctx, db.ListServiceSamplesParams{
		ServiceID: svc.id, FromMs: fromMs, ToMs: toMs, MaxRows: int64(limit),
	})
	if err != nil {
		return nil, fmt.Errorf("select service readings: %w", err)
	}
	var out []query.ServiceReading
	for _, r := range rows {
		state := protocol.StateUnknown
		if r.State != nil {
			state = protocol.ServiceState(*r.State)
		}
		out = append(out, query.ServiceReading{
			At: timeOf(r.AtMs), Instance: svc.instance, State: state,
			StartedAt: timePtr(r.StartedMs), FinishedAt: timePtr(r.FinishedMs),
			ExitCode: r.ExitCode, StoppedByUser: r.StoppedByUser,
			CPUSecs: r.CpuSecs, MemBytes: r.MemBytes, MemLimitBytes: r.MemLimitBytes,
			Restarts: r.Restarts, OOMKills: r.OomKills,
		})
	}
	return out, nil
}

// loadServices attaches each host's current services. Rates need the
// reading before, and RecentRestarts the whole window, so it reads as far
// back as the samples already loaded.
func (s *Store) loadServices(ctx context.Context, hosts []query.HostStatus) error {
	for i := range hosts {
		h := &hosts[i]
		atMs, err := s.q.ServiceScan(ctx, h.Host.ID)
		if err == sql.ErrNoRows {
			continue
		}
		if err != nil {
			return fmt.Errorf("select service scan: %w", err)
		}
		rows, err := s.loadServiceRows(ctx, h.Host.ID)
		if err != nil {
			return err
		}
		fromMs := atMs
		if n := len(h.Samples); n > 0 {
			fromMs = min(fromMs, msOf(h.Samples[n-1].At))
		}

		list := &query.ServiceList{At: timeOf(atMs), Services: []query.Service{}}
		for _, svc := range rows {
			if svc.lastSeenMs < atMs {
				if svc.Kind != protocol.KindSystemd || svc.lastSeenMs < atMs-query.GoneFor.Milliseconds() {
					continue
				}
				last, err := s.loadReadings(ctx, svc, svc.lastSeenMs, svc.lastSeenMs, 1)
				if err != nil {
					return err
				}
				if len(last) > 0 && last[0].StartedAt != nil && last[0].At.Sub(*last[0].StartedAt) >= query.LongRunning {
					list.Gone = append(list.Gone, query.Service{ServiceIdentity: svc.ServiceIdentity, ServiceReading: last[0]})
				}
				continue
			}
			readings, err := s.loadReadings(ctx, svc, fromMs, atMs, query.MaxServiceReadings)
			if err != nil {
				return err
			}
			if len(readings) == 0 {
				continue
			}
			deriveServices(readings)
			list.Services = append(list.Services, query.Service{ServiceIdentity: svc.ServiceIdentity, ServiceReading: readings[0]})
			if n := restartsIn(readings); n > 0 {
				if list.RecentRestarts == nil {
					list.RecentRestarts = map[string]uint64{}
				}
				list.RecentRestarts[svc.Key] += n
			}
		}
		slices.SortFunc(list.Services, byName)
		slices.SortFunc(list.Gone, byName)
		h.Services = list
	}
	return nil
}

func byName(a, b query.Service) int {
	return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.Key, b.Key), cmp.Compare(a.Instance, b.Instance))
}

// restartsIn counts the restarts between readings. Docker's count catches
// several between two samples; the start time catches the manual ones, and
// systemd's.
func restartsIn(readings []query.ServiceReading) uint64 {
	var n uint64
	for i := range readings {
		var here uint64
		if readings[i].Restarted {
			here = 1
		}
		if d := readings[i].RestartsDelta; d != nil {
			here = max(here, *d)
		}
		n += here
	}
	return n
}

func (s *Store) ServiceHistory(ctx context.Context, hostID string, f query.ServiceFilter) ([]query.ServiceSeries, error) {
	if err := s.requireHost(ctx, hostID); err != nil {
		return nil, err
	}
	rows, err := s.loadServiceRows(ctx, hostID)
	if err != nil {
		return nil, err
	}

	// A bound no reading is past, when none was asked for.
	toMs := int64(1) << 62
	if !f.To.IsZero() {
		toMs = msOf(f.To)
	}
	limit := f.Readings()

	// Rows come in the order they were last seen, so the last one's names are
	// the current ones.
	series := map[string]*query.ServiceSeries{}
	for _, svc := range rows {
		if (f.Key != "" && svc.Key != f.Key) || (f.Name != "" && svc.Name != f.Name) {
			continue
		}
		// One more than asked for, and from before From if need be: the
		// oldest reading returned is diffed against it.
		readings, err := s.loadReadings(ctx, svc, 0, toMs, limit+1)
		if err != nil {
			return nil, err
		}
		if len(readings) == 0 {
			continue
		}
		sr := series[svc.Key]
		if sr == nil {
			sr = &query.ServiceSeries{}
			series[svc.Key] = sr
		}
		sr.ServiceIdentity = svc.ServiceIdentity
		sr.Readings = append(sr.Readings, readings...)
	}

	out := []query.ServiceSeries{}
	for _, sr := range series {
		slices.SortStableFunc(sr.Readings, func(a, b query.ServiceReading) int { return b.At.Compare(a.At) })
		sr.Readings = sr.Readings[:min(len(sr.Readings), limit+1)]
		deriveServices(sr.Readings)
		keep := min(len(sr.Readings), limit)
		for keep > 0 && sr.Readings[keep-1].At.Before(f.From) {
			keep--
		}
		if keep > 0 {
			sr.Readings = sr.Readings[:keep]
			out = append(out, *sr)
		}
	}
	slices.SortFunc(out, func(a, b query.ServiceSeries) int {
		return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.Key, b.Key))
	})
	return out, nil
}

// deriveServices is derive for one service's readings, newest first. Its
// counters start again whenever it does, and a restart can leave a counter
// higher than before, so the start time is what decides; a counter going
// backwards covers the readings that lack one.
func deriveServices(readings []query.ServiceReading) {
	for i := 0; i+1 < len(readings); i++ {
		cur, prev := &readings[i], &readings[i+1]
		elapsed := cur.At.Sub(prev.At).Seconds()
		if elapsed <= 0 || cur.Instance != prev.Instance {
			continue
		}
		cur.RestartsDelta = countDelta(cur.Restarts, prev.Restarts)
		if cur.StartedAt != nil && prev.StartedAt != nil && !cur.StartedAt.Equal(*prev.StartedAt) {
			cur.Restarted = true
			continue
		}
		cur.OOMKillsDelta = countDelta(cur.OOMKills, prev.OOMKills)
		if cur.CPUSecs != nil && prev.CPUSecs != nil && *cur.CPUSecs >= *prev.CPUSecs {
			pct := (*cur.CPUSecs - *prev.CPUSecs) / elapsed * 100
			cur.CPUPct = &pct
		}
	}
}

func countDelta(cur, prev *uint64) *uint64 {
	if cur == nil || prev == nil || *cur < *prev {
		return nil
	}
	d := *cur - *prev
	return &d
}
