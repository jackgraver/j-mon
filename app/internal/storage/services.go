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
)

// serviceSchema is separate from schema only to keep services in one file;
// both are applied on every Open, which is how a database from before
// services gains these tables.
//
// service_samples is keyed by time rather than by sample id so that one
// service's history is one range of the primary key.
const serviceSchema = `
-- One row per container (not per name: a recreated one is a new row) or
-- systemd unit.
CREATE TABLE IF NOT EXISTS services (
	id            INTEGER PRIMARY KEY,
	host_id       TEXT    NOT NULL REFERENCES hosts(id) ON DELETE CASCADE,
	kind          TEXT    NOT NULL,
	instance      TEXT    NOT NULL,
	name          TEXT    NOT NULL,
	container     TEXT    NOT NULL DEFAULT '',
	project       TEXT    NOT NULL DEFAULT '',
	first_seen_ms INTEGER NOT NULL,
	last_seen_ms  INTEGER NOT NULL,
	UNIQUE (host_id, kind, instance)
);

-- NULL is "not known" in every column.
CREATE TABLE IF NOT EXISTS service_samples (
	service_id      INTEGER NOT NULL REFERENCES services(id) ON DELETE CASCADE,
	at_ms           INTEGER NOT NULL,
	state           TEXT,
	started_ms      INTEGER,
	finished_ms     INTEGER,
	exit_code       INTEGER,
	stopped_by_user INTEGER NOT NULL DEFAULT 0,
	cpu_secs        REAL,
	mem_bytes       INTEGER,
	mem_limit_bytes INTEGER,
	restarts        INTEGER,
	oom_kills       INTEGER,
	PRIMARY KEY (service_id, at_ms)
) WITHOUT ROWID;

-- The newest sample that said what the host was running, which is how an
-- empty list is told from no list.
CREATE TABLE IF NOT EXISTS service_scans (
	host_id TEXT    PRIMARY KEY REFERENCES hosts(id) ON DELETE CASCADE,
	at_ms   INTEGER NOT NULL
) WITHOUT ROWID;
`

// serviceUpsert keeps the newest names (Compose renames containers while
// recreating them), but not over the bare id that stands in for a name when
// the agent could not read Docker's record.
const serviceUpsert = `
INSERT INTO services (host_id, kind, instance, name, container, project, first_seen_ms, last_seen_ms)
VALUES (?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(host_id, kind, instance) DO UPDATE SET
	name      = CASE WHEN excluded.last_seen_ms >= services.last_seen_ms AND (excluded.container != '' OR services.container = '') THEN excluded.name ELSE services.name END,
	project   = CASE WHEN excluded.last_seen_ms >= services.last_seen_ms AND (excluded.container != '' OR services.container = '') THEN excluded.project ELSE services.project END,
	container = CASE WHEN excluded.last_seen_ms >= services.last_seen_ms AND excluded.container != '' THEN excluded.container ELSE services.container END,
	first_seen_ms = MIN(services.first_seen_ms, excluded.first_seen_ms),
	last_seen_ms  = MAX(services.last_seen_ms, excluded.last_seen_ms)
RETURNING id`

const serviceSampleInsert = `
INSERT INTO service_samples (
	service_id, at_ms, state, started_ms, finished_ms, exit_code, stopped_by_user,
	cpu_secs, mem_bytes, mem_limit_bytes, restarts, oom_kills
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(service_id, at_ms) DO NOTHING`

const serviceScanUpsert = `
INSERT INTO service_scans (host_id, at_ms) VALUES (?, ?)
ON CONFLICT(host_id) DO UPDATE SET at_ms = MAX(service_scans.at_ms, excluded.at_ms)`

// saveServices stores what a new sample says of the host's services.
func saveServices(ctx context.Context, stmts serviceStmts, hostID string, smp *protocol.Sample) error {
	if smp.Services == nil {
		return nil
	}
	at := msOf(smp.At)
	if _, err := stmts.scan.ExecContext(ctx, hostID, at); err != nil {
		return fmt.Errorf("record service scan: %w", err)
	}
	for i := range smp.Services {
		s := &smp.Services[i]
		var id int64
		if err := stmts.service.QueryRowContext(ctx,
			hostID, s.Kind, s.ID, s.Name, s.Container, s.Project, at, at,
		).Scan(&id); err != nil {
			return fmt.Errorf("upsert service %q: %w", s.Name, err)
		}
		var state any
		if s.State != protocol.StateUnknown {
			state = string(s.State)
		}
		if _, err := stmts.sample.ExecContext(ctx, id, at,
			state, nullMs(s.StartedAt), nullMs(s.FinishedAt), s.ExitCode, s.StoppedByUser,
			s.CPUSecs, s.MemBytes, s.MemLimitBytes, s.Restarts, s.OOMKills,
		); err != nil {
			return fmt.Errorf("insert reading of service %q: %w", s.Name, err)
		}
	}
	return nil
}

type serviceStmts struct{ service, sample, scan *sql.Stmt }

func nullMs(t *time.Time) any {
	if t == nil {
		return nil
	}
	return msOf(*t)
}

// pruneServices follows Prune: readings older than the cutoff go, and the
// services left with none. The scan goes with them, so a host long silent
// reads as unknown rather than as running nothing.
func pruneServices(ctx context.Context, db *sql.DB, cutoff time.Time) error {
	// Naming the services lets each be deleted by a range of the key.
	if _, err := db.ExecContext(ctx,
		`DELETE FROM service_samples WHERE service_id IN (SELECT id FROM services) AND at_ms < ?`,
		msOf(cutoff)); err != nil {
		return fmt.Errorf("prune service readings: %w", err)
	}
	if _, err := db.ExecContext(ctx,
		`DELETE FROM services WHERE last_seen_ms < ?`, msOf(cutoff)); err != nil {
		return fmt.Errorf("prune services: %w", err)
	}
	if _, err := db.ExecContext(ctx,
		`DELETE FROM service_scans WHERE at_ms < ?`, msOf(cutoff)); err != nil {
		return fmt.Errorf("prune service scans: %w", err)
	}
	return nil
}

// storedService is a services row.
type storedService struct {
	query.ServiceIdentity
	id         int64
	instance   string
	lastSeenMs int64
}

func (s *Store) loadServiceRows(ctx context.Context, hostID string) ([]storedService, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, kind, instance, name, container, project, last_seen_ms
		 FROM services WHERE host_id = ? ORDER BY last_seen_ms, id`, hostID)
	if err != nil {
		return nil, fmt.Errorf("select services: %w", err)
	}
	defer rows.Close()
	var out []storedService
	for rows.Next() {
		var r storedService
		if err := rows.Scan(&r.id, &r.Kind, &r.instance, &r.Name, &r.Container, &r.Project, &r.lastSeenMs); err != nil {
			return nil, fmt.Errorf("scan service: %w", err)
		}
		r.Key = string(r.Kind) + "/" + cmp.Or(r.Container, r.instance)
		out = append(out, r)
	}
	return out, rows.Err()
}

// loadReadings returns up to limit of one service row's readings in
// [fromMs, toMs], newest first, with nothing derived.
func (s *Store) loadReadings(ctx context.Context, svc storedService, fromMs, toMs int64, limit int) ([]query.ServiceReading, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT at_ms, state, started_ms, finished_ms, exit_code, stopped_by_user,
		        cpu_secs, mem_bytes, mem_limit_bytes, restarts, oom_kills
		 FROM service_samples WHERE service_id = ? AND at_ms BETWEEN ? AND ?
		 ORDER BY at_ms DESC LIMIT ?`, svc.id, fromMs, toMs, limit)
	if err != nil {
		return nil, fmt.Errorf("select service readings: %w", err)
	}
	defer rows.Close()
	var out []query.ServiceReading
	for rows.Next() {
		r := query.ServiceReading{Instance: svc.instance}
		var atMs int64
		var state sql.NullString
		var started, finished *int64
		if err := rows.Scan(&atMs, &state, &started, &finished, &r.ExitCode, &r.StoppedByUser,
			&r.CPUSecs, &r.MemBytes, &r.MemLimitBytes, &r.Restarts, &r.OOMKills); err != nil {
			return nil, fmt.Errorf("scan service reading: %w", err)
		}
		r.At, r.State = timeOf(atMs), protocol.ServiceState(state.String)
		r.StartedAt, r.FinishedAt = timePtr(started), timePtr(finished)
		out = append(out, r)
	}
	return out, rows.Err()
}

func timePtr(ms *int64) *time.Time {
	if ms == nil {
		return nil
	}
	t := timeOf(*ms)
	return &t
}

// loadServices attaches each host's current services. Rates need the
// reading before, and RecentRestarts the whole window, so it reads as far
// back as the samples already loaded.
func (s *Store) loadServices(ctx context.Context, hosts []query.HostStatus) error {
	for i := range hosts {
		h := &hosts[i]
		var atMs int64
		err := s.db.QueryRowContext(ctx, `SELECT at_ms FROM service_scans WHERE host_id = ?`, h.Host.ID).Scan(&atMs)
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

// ServiceHistory returns the history of the host's services that match.
func (s *Store) ServiceHistory(ctx context.Context, hostID string, f query.ServiceFilter) ([]query.ServiceSeries, error) {
	var known int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM hosts WHERE id = ?`, hostID).Scan(&known); err != nil {
		return nil, fmt.Errorf("select host: %w", err)
	}
	if known == 0 {
		return nil, fmt.Errorf("%q: %w", hostID, query.ErrNoHost)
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
