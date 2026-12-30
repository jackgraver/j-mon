package storage

import (
	"context"
	"fmt"
	"time"

	"j-mon/internal/protocol"
	"j-mon/internal/storage/db"
)

// SaveReport stores a validated report in one transaction: either the whole
// batch lands or none of it does. The returned counts tell the agent how
// much of what it sent was new, so it knows its buffer is safe to drop.
func (s *Store) SaveReport(ctx context.Context, r *protocol.Report, receivedAt time.Time) (protocol.Response, error) {
	var out protocol.Response

	oldest, newest := r.Samples[0].At, r.Samples[0].At
	for _, smp := range r.Samples[1:] {
		if smp.At.Before(oldest) {
			oldest = smp.At
		}
		if smp.At.After(newest) {
			newest = smp.At
		}
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return out, fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback()

	q := s.q.WithTx(tx)

	h := &r.Host
	if err := q.UpsertHost(ctx, db.UpsertHostParams{
		ID: h.ID, Hostname: h.Hostname, Os: h.OS, Kernel: h.Kernel, Cores: h.Cores, AgentVersion: h.AgentVersion,
		FirstSeenMs: msOf(oldest), LastSeenMs: msOf(newest),
	}); err != nil {
		return out, fmt.Errorf("upsert host %q: %w", h.ID, err)
	}

	var fresh []*protocol.Sample
	for i := range r.Samples {
		smp := &r.Samples[i]
		t := smp.CPU.Time

		res, err := q.InsertSample(ctx, db.InsertSampleParams{
			HostID: h.ID, AtMs: msOf(smp.At), ReceivedMs: msOf(receivedAt),
			UptimeSecs: smp.UptimeSecs, ElapsedSecs: smp.ElapsedSecs,
			ProcsRunning: smp.ProcsRunning, ProcsBlocked: smp.ProcsBlocked,
			CpuUser: t.User, CpuNice: t.Nice, CpuSystem: t.System, CpuIdle: t.Idle,
			CpuIowait: t.Iowait, CpuIrq: t.IRQ, CpuSoftirq: t.SoftIRQ, CpuSteal: t.Steal,
			Load1: smp.CPU.Load1, Load5: smp.CPU.Load5, Load15: smp.CPU.Load15,
			MemTotalBytes: smp.Memory.TotalBytes, MemUsedBytes: smp.Memory.UsedBytes, MemAvailableBytes: smp.Memory.AvailableBytes,
			SwapTotalBytes: smp.Memory.SwapTotalBytes, SwapUsedBytes: smp.Memory.SwapUsedBytes,
		})
		if err != nil {
			return out, fmt.Errorf("insert sample %d: %w", i, err)
		}
		affected, err := res.RowsAffected()
		if err != nil {
			return out, fmt.Errorf("insert sample %d: %w", i, err)
		}
		if affected == 0 {
			out.Duplicate++
			continue
		}
		sampleID, err := res.LastInsertId()
		if err != nil {
			return out, fmt.Errorf("insert sample %d: %w", i, err)
		}

		for _, f := range smp.Filesystems {
			if err := q.InsertFilesystem(ctx, db.InsertFilesystemParams{
				SampleID: sampleID, MountPoint: f.MountPoint, Device: f.Device, FsType: f.FSType,
				TotalBytes: f.TotalBytes, UsedBytes: f.UsedBytes, AvailableBytes: f.AvailableBytes,
				InodesTotal: f.InodesTotal, InodesUsed: f.InodesUsed,
			}); err != nil {
				return out, fmt.Errorf("insert sample %d filesystem %q: %w", i, f.MountPoint, err)
			}
		}
		for _, n := range smp.Net {
			if err := q.InsertNetUsage(ctx, db.InsertNetUsageParams{
				SampleID: sampleID, Iface: n.Iface,
				RxBytes: n.RxBytes, TxBytes: n.TxBytes, RxPackets: n.RxPackets, TxPackets: n.TxPackets,
				RxErrors: n.RxErrors, TxErrors: n.TxErrors, RxDropped: n.RxDropped, TxDropped: n.TxDropped,
			}); err != nil {
				return out, fmt.Errorf("insert sample %d iface %q: %w", i, n.Iface, err)
			}
		}
		if smp.Agent != nil {
			if err := saveAgentHealth(ctx, q, sampleID, smp.Agent); err != nil {
				return out, fmt.Errorf("insert sample %d agent health: %w", i, err)
			}
		}
		fresh = append(fresh, smp)
		out.Accepted++
	}

	if err := saveServices(ctx, q, h.ID, fresh); err != nil {
		return out, err
	}

	if err := saveProcesses(ctx, q, h.ID, r.Samples); err != nil {
		return out, err
	}

	if r.Position != nil {
		if err := saveBacklogPosition(ctx, q, r.Position, receivedAt); err != nil {
			return out, err
		}
	}

	if err := tx.Commit(); err != nil {
		return protocol.Response{}, fmt.Errorf("commit: %w", err)
	}
	return out, nil
}

// saveProcesses replaces the host's process snapshot with the newest one in
// the batch, if the batch carries a newer one than we already hold.
func saveProcesses(ctx context.Context, q *db.Queries, hostID string, samples []protocol.Sample) error {
	var newest *protocol.Sample
	for i := range samples {
		if samples[i].Processes == nil {
			continue
		}
		if newest == nil || samples[i].At.After(newest.At) {
			newest = &samples[i]
		}
	}
	if newest == nil {
		return nil
	}

	p := newest.Processes
	affected, err := q.UpsertProcesses(ctx, db.UpsertProcessesParams{
		HostID: hostID, AtMs: msOf(newest.At), Total: p.Total, Threads: p.Threads,
		Running: p.Running, Sleeping: p.Sleeping, Blocked: p.Blocked, Zombie: p.Zombie, Stopped: p.Stopped,
	})
	if err != nil {
		return fmt.Errorf("upsert process snapshot for %q: %w", hostID, err)
	}
	if affected == 0 {
		// The stored snapshot is newer; leave its process list alone too.
		return nil
	}

	// The list is replaced wholesale rather than merged: process identity
	// is not stable between samples, so there is nothing to merge against.
	if err := q.ClearProcessTop(ctx, hostID); err != nil {
		return fmt.Errorf("clear process list for %q: %w", hostID, err)
	}

	for i, proc := range p.Top {
		// A null user or null io must stay null in the database: "not
		// measured" is a different answer from zero, and the display
		// renders them differently.
		var ioRead, ioWrite *float64
		if proc.IO != nil {
			ioRead, ioWrite = &proc.IO.ReadBytesPerSec, &proc.IO.WriteBytesPerSec
		}

		if err := q.InsertProcessTop(ctx, db.InsertProcessTopParams{
			HostID: hostID, Idx: int64(i), Pid: proc.PID, Ppid: proc.PPID,
			Name: proc.Name, Command: proc.Command, State: proc.State,
			Uid: proc.UID, User: proc.User, Threads: proc.Threads,
			CpuPct: proc.CPUPct, RssBytes: proc.RSSBytes, VirtualBytes: proc.VirtualBytes, MemPct: proc.MemPct,
			IoReadPerSec: ioRead, IoWritePerSec: ioWrite,
		}); err != nil {
			return fmt.Errorf("insert process %d for %q: %w", proc.PID, hostID, err)
		}
	}
	return nil
}

// Prune deletes samples and app metric points taken before cutoff and reports
// how many went. Child filesystem and interface rows follow via ON DELETE
// CASCADE. Hosts are left in place: a machine that has gone quiet is exactly
// what an operator wants to still see listed, and so is its last known process
// list.
func (s *Store) Prune(ctx context.Context, cutoff time.Time) (int64, error) {
	samples, err := s.q.PruneSamples(ctx, msOf(cutoff))
	if err != nil {
		return 0, fmt.Errorf("prune samples before %s: %w", cutoff.Format(time.RFC3339), err)
	}
	if err := s.pruneServices(ctx, cutoff); err != nil {
		return 0, err
	}
	if err := s.q.PrunePulls(ctx, msOf(cutoff)); err != nil {
		return 0, fmt.Errorf("prune pull history: %w", err)
	}
	if err := s.q.PruneLogChecks(ctx, msOf(cutoff)); err != nil {
		return 0, fmt.Errorf("prune log checks: %w", err)
	}
	points, err := s.pruneSeries(ctx, cutoff)
	return samples + points, err
}
