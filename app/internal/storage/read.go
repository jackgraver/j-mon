package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"

	"j-mon/internal/protocol"
	"j-mon/internal/query"
	"j-mon/internal/storage/db"
)

// Store implements query.Source.
var _ query.Source = (*Store)(nil)

// maxParams chunks IN-clause lookups. SQLite's bound-parameter ceiling is
// high but finite, and a deep history can produce a lot of sample ids.
const maxParams = 500

// Overview returns every known host with up to history recent samples each.
// The per-process list is omitted: a fleet view has no room to show it, and
// loading it for every host would dominate the query for nothing.
func (s *Store) Overview(ctx context.Context, history int) ([]query.HostStatus, error) {
	return s.read(ctx, "", history, false)
}

// Host returns one host with up to history recent samples, including its
// process list.
func (s *Store) Host(ctx context.Context, id string, history int) (*query.HostStatus, error) {
	hosts, err := s.read(ctx, id, history, true)
	if err != nil {
		return nil, err
	}
	if len(hosts) == 0 {
		return nil, fmt.Errorf("%q: %w", id, query.ErrNoHost)
	}
	h := &hosts[0]
	stored, err := s.q.CountSamples(ctx, h.Host.ID)
	if err != nil {
		return nil, fmt.Errorf("count samples: %w", err)
	}
	if stored.Count > 0 {
		h.Stored = &query.StoredSamples{Count: int(stored.Count), OldestAt: timeOf(stored.OldestMs)}
	}
	return h, nil
}

func (s *Store) read(ctx context.Context, hostID string, history int, withTop bool) ([]query.HostStatus, error) {
	if history < 1 {
		history = 1
	}

	hosts, err := s.loadHosts(ctx, hostID)
	if err != nil {
		return nil, err
	}
	if len(hosts) == 0 {
		return nil, nil
	}

	// Host by host, so that each read is a seek of samples_host_at. Ranking
	// every host's samples in one query scans the whole table.
	for i := range hosts {
		h := &hosts[i]
		if h.Samples, err = s.loadSamples(ctx, h.Host.ID, history); err != nil {
			return nil, err
		}
		derive(h.Samples)
		if h.Processes, err = s.loadProcesses(ctx, h.Host.ID, withTop); err != nil {
			return nil, err
		}
	}
	return hosts, s.loadServices(ctx, hosts)
}

func (s *Store) requireHost(ctx context.Context, hostID string) error {
	known, err := s.q.CountHost(ctx, hostID)
	if err != nil {
		return fmt.Errorf("select host: %w", err)
	}
	if known == 0 {
		return fmt.Errorf("%q: %w", hostID, query.ErrNoHost)
	}
	return nil
}

func (s *Store) loadHosts(ctx context.Context, hostID string) ([]query.HostStatus, error) {
	rows, err := s.q.ListHosts(ctx, hostID)
	if err != nil {
		return nil, fmt.Errorf("select hosts: %w", err)
	}
	var out []query.HostStatus
	for _, r := range rows {
		out = append(out, query.HostStatus{
			Host: protocol.Host{
				ID: r.ID, Hostname: r.Hostname, OS: r.Os, Kernel: r.Kernel,
				Cores: r.Cores, AgentVersion: r.AgentVersion,
			},
			FirstSeen: timeOf(r.FirstSeenMs), LastSeen: timeOf(r.LastSeenMs),
			PulledFrom: r.PulledFrom,
		})
	}
	return out, nil
}

// loadSamples returns a host's newest samples, newest first.
func (s *Store) loadSamples(ctx context.Context, hostID string, history int) ([]query.Snapshot, error) {
	rows, err := s.q.RecentSamples(ctx, db.RecentSamplesParams{HostID: hostID, Limit: int64(history)})
	if err != nil {
		return nil, fmt.Errorf("select samples: %w", err)
	}
	var out []query.Snapshot
	ids := make([]int64, 0, len(rows))
	for _, r := range rows {
		ids = append(ids, r.ID)
		out = append(out, query.Snapshot{
			At: timeOf(r.AtMs), ReceivedAt: timeOf(r.ReceivedMs),
			UptimeSecs: r.UptimeSecs, ElapsedSecs: r.ElapsedSecs,
			ProcsRunning: r.ProcsRunning, ProcsBlocked: r.ProcsBlocked,
			CPUTime: protocol.CPUTime{
				User: r.CpuUser, Nice: r.CpuNice, System: r.CpuSystem, Idle: r.CpuIdle,
				Iowait: r.CpuIowait, IRQ: r.CpuIrq, SoftIRQ: r.CpuSoftirq, Steal: r.CpuSteal,
			},
			Load1: r.Load1, Load5: r.Load5, Load15: r.Load15,
			MemTotalBytes: r.MemTotalBytes, MemUsedBytes: r.MemUsedBytes, MemAvailableBytes: r.MemAvailableBytes,
			SwapTotalBytes: r.SwapTotalBytes, SwapUsedBytes: r.SwapUsedBytes,
		})
	}

	byID := make(map[int64]*query.Snapshot, len(out))
	for i := range out {
		byID[ids[i]] = &out[i]
	}
	for chunk := range slices.Chunk(ids, maxParams) {
		filesystems, err := s.q.ListFilesystems(ctx, chunk)
		if err != nil {
			return nil, fmt.Errorf("select filesystems: %w", err)
		}
		for _, f := range filesystems {
			snap := byID[f.SampleID]
			snap.Filesystems = append(snap.Filesystems, filesystemOf(f))
		}
		ifaces, err := s.q.ListNetUsage(ctx, chunk)
		if err != nil {
			return nil, fmt.Errorf("select interfaces: %w", err)
		}
		for _, n := range ifaces {
			snap := byID[n.SampleID]
			snap.Net = append(snap.Net, query.Iface{
				Name: n.Iface, RxBytes: n.RxBytes, TxBytes: n.TxBytes, RxPackets: n.RxPackets, TxPackets: n.TxPackets,
				RxErrors: n.RxErrors, TxErrors: n.TxErrors, RxDropped: n.RxDropped, TxDropped: n.TxDropped,
			})
		}
		agents, err := s.q.ListAgentSamples(ctx, chunk)
		if err != nil {
			return nil, fmt.Errorf("select agent health: %w", err)
		}
		for _, a := range agents {
			byID[a.SampleID].Agent = agentHealthOf(a)
		}
	}
	return out, nil
}

// loadProcesses returns a host's process snapshot, or nil if it never sent
// one. The per-process list is only loaded when withTop is set, which is the
// single-host view.
func (s *Store) loadProcesses(ctx context.Context, hostID string, withTop bool) (*query.ProcessSnapshot, error) {
	r, err := s.q.GetProcesses(ctx, hostID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("select process snapshot: %w", err)
	}
	out := &query.ProcessSnapshot{
		At: timeOf(r.AtMs), Total: r.Total, Threads: r.Threads,
		Running: r.Running, Sleeping: r.Sleeping, Blocked: r.Blocked, Zombie: r.Zombie, Stopped: r.Stopped,
	}
	if !withTop {
		return out, nil
	}
	top, err := s.q.ListProcessTop(ctx, hostID)
	if err != nil {
		return nil, fmt.Errorf("select process list: %w", err)
	}
	for _, p := range top {
		// A null user, or null io, means the agent could not measure it.
		// That is not zero, and the distinction has to survive storage as
		// well as the wire.
		var io *protocol.ProcessIO
		if p.IoReadPerSec != nil && p.IoWritePerSec != nil {
			io = &protocol.ProcessIO{ReadBytesPerSec: *p.IoReadPerSec, WriteBytesPerSec: *p.IoWritePerSec}
		}
		out.Top = append(out.Top, protocol.Process{
			PID: p.Pid, PPID: p.Ppid, Name: p.Name, Command: p.Command, State: p.State,
			UID: p.Uid, User: p.User, Threads: p.Threads,
			CPUPct: p.CpuPct, RSSBytes: p.RssBytes, VirtualBytes: p.VirtualBytes, MemPct: p.MemPct, IO: io,
		})
	}
	return out, nil
}

// derive turns the counters the agent sent into the rates the display wants,
// by diffing each sample against the one before it. Samples arrive newest
// first, so a sample's predecessor is the next element along.
//
// A value is left unset rather than reported as zero whenever the diff
// cannot be trusted: nothing to compare against, a host that rebooted
// (uptime went backwards, so every kernel counter restarted), or a counter
// that moved backwards on its own. Zero and "unknown" mean very different
// things when you are looking at a quiet machine.
func derive(samples []query.Snapshot) {
	for i := 0; i+1 < len(samples); i++ {
		cur, prev := &samples[i], &samples[i+1]

		elapsed := cur.At.Sub(prev.At).Seconds()
		if elapsed <= 0 {
			continue
		}
		if rebooted(cur, prev) {
			continue
		}

		deriveCPU(cur, prev)
		deriveNet(cur, prev, elapsed)
	}
}

// rebooted reports whether the host restarted between the two samples, in
// which case every cumulative counter began again from zero.
func rebooted(cur, prev *query.Snapshot) bool {
	return cur.UptimeSecs != 0 && prev.UptimeSecs != 0 && cur.UptimeSecs < prev.UptimeSecs
}

func deriveCPU(cur, prev *query.Snapshot) {
	c, p := cur.CPUTime, prev.CPUTime
	total := c.Total()
	before := p.Total()
	if total <= before {
		// No movement, or the counters reset under us.
		return
	}
	window := total - before

	cur.CPU = query.CPUUsage{
		Derived:   true,
		BusyPct:   timePct(c.Busy(), p.Busy(), window),
		UserPct:   timePct(c.User+c.Nice, p.User+p.Nice, window),
		SystemPct: timePct(c.System+c.IRQ+c.SoftIRQ, p.System+p.IRQ+p.SoftIRQ, window),
		IowaitPct: timePct(c.Iowait, p.Iowait, window),
		StealPct:  timePct(c.Steal, p.Steal, window),
	}
}

// timePct is one mode's share of the CPU time that elapsed.
func timePct(cur, prev, window float64) float64 {
	if cur < prev || window <= 0 {
		return 0
	}
	return (cur - prev) / window * 100
}

func deriveNet(cur, prev *query.Snapshot, elapsed float64) {
	before := make(map[string]query.Iface, len(prev.Net))
	for _, n := range prev.Net {
		before[n.Name] = n
	}

	for j := range cur.Net {
		n := &cur.Net[j]
		was, ok := before[n.Name]
		if !ok || n.RxBytes < was.RxBytes || n.TxBytes < was.TxBytes {
			continue
		}
		n.RxPerSec = float64(n.RxBytes-was.RxBytes) / elapsed
		n.TxPerSec = float64(n.TxBytes-was.TxBytes) / elapsed
		n.RxPacketsPerSec = perSec(n.RxPackets, was.RxPackets, elapsed)
		n.TxPacketsPerSec = perSec(n.TxPackets, was.TxPackets, elapsed)

		// Errors and drops stay as counts, not rates: they are usually
		// flat for years and then jump, and a rate would smear a burst
		// across the window into something that looks like nothing.
		n.ErrorsDelta = delta(n.RxErrors, was.RxErrors) + delta(n.TxErrors, was.TxErrors)
		n.DroppedDelta = delta(n.RxDropped, was.RxDropped) + delta(n.TxDropped, was.TxDropped)
		n.Rates = true
	}
}

func perSec(cur, prev uint64, elapsed float64) float64 {
	if cur < prev {
		return 0
	}
	return float64(cur-prev) / elapsed
}

func delta(cur, prev uint64) uint64 {
	if cur < prev {
		return 0
	}
	return cur - prev
}
