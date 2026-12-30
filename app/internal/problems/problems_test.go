package problems

import (
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"j-mon/internal/grade"
	"j-mon/internal/logs/errcount"
	"j-mon/internal/protocol"
	"j-mon/internal/query"
)

var now = time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

const gib = 1 << 30

func ptr[T any](v T) *T { return &v }

// healthy is a host with 20 minutes of quiet samples, two weeks of flat disk
// use and one running container.
func healthy(id string) Host {
	h := Host{Status: query.HostStatus{Host: protocol.Host{ID: id}, LastSeen: now}}
	for i := range 120 {
		s := query.Snapshot{
			At:            now.Add(-time.Duration(i) * 10 * time.Second),
			CPU:           query.CPUUsage{Derived: i < 119, BusyPct: 5},
			MemTotalBytes: 8 * gib, MemUsedBytes: 2 * gib,
			SwapTotalBytes: 2 * gib,
			Net:            []query.Iface{{Name: "eth0", Rates: i < 119, RxPacketsPerSec: 100}},
		}
		if i == 0 {
			s.Filesystems = []query.Filesystem{filesystem(40)}
		}
		h.Status.Samples = append(h.Status.Samples, s)
	}
	h.Disks = history(DiskWindow, func(float64) float64 { return 40 })
	setService(&h, func(int, *query.ServiceReading) {})
	return h
}

// filesystem is 100 GiB and as many inodes, bytes pct used.
func filesystem(pct float64) query.Filesystem {
	used := uint64(pct * gib)
	return query.Filesystem{
		MountPoint: "/", TotalBytes: 100 * gib, UsedBytes: used, AvailableBytes: 100*gib - used,
		InodesTotal: 100 * gib, InodesUsed: 10 * gib,
	}
}

// history is one filesystem's usage every two hours, pct being given days
// before now as a negative number.
func history(length time.Duration, pct func(day float64) float64) []query.FilesystemSeries {
	s := query.FilesystemSeries{MountPoint: "/"}
	for ago := time.Duration(0); ago < length; ago += 2 * time.Hour {
		s.Readings = append(s.Readings, query.FilesystemReading{At: now.Add(-ago), Filesystem: filesystem(pct(-ago.Hours() / 24))})
	}
	return []query.FilesystemSeries{s}
}

func withDisk(length time.Duration, pct func(day float64) float64) func(*Host) {
	return func(h *Host) {
		h.Disks = history(length, pct)
		h.Status.Samples[0].Filesystems = []query.Filesystem{filesystem(pct(0))}
	}
}

// setService replaces the host's services with one container, whose readings
// change edits. Reading i is 10i seconds old.
func setService(h *Host, change func(i int, r *query.ServiceReading)) {
	id := query.ServiceIdentity{Key: "container/web", Kind: protocol.KindContainer, Name: "web", Container: "web"}
	series := query.ServiceSeries{ServiceIdentity: id}
	started := now.Add(-48 * time.Hour)
	for i := range 360 {
		r := query.ServiceReading{
			At: now.Add(-time.Duration(i) * 10 * time.Second), State: protocol.StateRunning, StartedAt: &started,
			MemBytes: ptr(uint64(100)), MemLimitBytes: ptr(uint64(1000)),
			RestartsDelta: ptr(uint64(0)), OOMKillsDelta: ptr(uint64(0)),
		}
		change(i, &r)
		series.Readings = append(series.Readings, r)
	}
	h.Services = []query.ServiceSeries{series}
	h.Status.Services = &query.ServiceList{At: now, Services: []query.Service{{ServiceIdentity: id, ServiceReading: series.Readings[0]}}}
}

func withService(change func(i int, r *query.ServiceReading)) func(*Host) {
	return func(h *Host) { setService(h, change) }
}

func withSamples(change func(i int, s *query.Snapshot)) func(*Host) {
	return func(h *Host) {
		for i := range h.Status.Samples {
			change(i, &h.Status.Samples[i])
		}
	}
}

func check(h Host) Report { return Check(Facts{Now: now, Hosts: []Host{h}}) }

func TestHostRules(t *testing.T) {
	const minute = 6 // readings
	noise := rand.New(rand.NewPCG(1, 2))
	cases := []struct {
		name     string
		change   func(*Host)
		kind     Kind // empty: nothing may be reported
		severity grade.Level
		detail   string
	}{
		{name: "healthy", change: func(*Host) {}},

		// Load.
		{"cpu busy", withSamples(func(_ int, s *query.Snapshot) { s.CPU.BusyPct = 80 }), KindCPU, grade.Warn, "80% busy"},
		{"cpu saturated", withSamples(func(_ int, s *query.Snapshot) { s.CPU.BusyPct = 97 }), KindCPU, grade.Crit, "97%"},
		{"cpu saturated with dips", withSamples(func(i int, s *query.Snapshot) {
			if i%10 != 3 {
				s.CPU.BusyPct = 97
			}
		}), KindCPU, grade.Crit, "97%"},
		{name: "cpu just below", change: withSamples(func(_ int, s *query.Snapshot) { s.CPU.BusyPct = 74.9 })},
		{name: "cpu spike", change: withSamples(func(i int, s *query.Snapshot) {
			if i == 0 {
				s.CPU.BusyPct = 100
			}
		})},
		{name: "cpu busy for five minutes", change: withSamples(func(i int, s *query.Snapshot) {
			if i < 5*minute {
				s.CPU.BusyPct = 100
			}
		})},
		{name: "cpu was busy until five minutes ago", change: withSamples(func(i int, s *query.Snapshot) {
			if i > 5*minute {
				s.CPU.BusyPct = 100
			}
		})},
		{name: "underived cpu", change: withSamples(func(_ int, s *query.Snapshot) { s.CPU = query.CPUUsage{BusyPct: 100, StealPct: 100} })},
		{"steal", withSamples(func(_ int, s *query.Snapshot) { s.CPU.StealPct = 6 }), KindSteal, grade.Warn, "6% stolen"},
		{"heavy steal", withSamples(func(_ int, s *query.Snapshot) { s.CPU.StealPct = 15 }), KindSteal, grade.Crit, ""},
		{name: "a little steal", change: withSamples(func(_ int, s *query.Snapshot) { s.CPU.StealPct = 4 })},
		{"iowait", withSamples(func(_ int, s *query.Snapshot) { s.CPU.IowaitPct = 25 }), KindIowait, grade.Warn, "25% waiting"},
		{name: "some iowait", change: withSamples(func(_ int, s *query.Snapshot) { s.CPU.IowaitPct = 10 })},
		{"memory", withSamples(func(_ int, s *query.Snapshot) { s.MemUsedBytes = 7782 << 20 }), KindMemory, grade.Crit, "95% used"},
		{"swap", withSamples(func(_ int, s *query.Snapshot) { s.SwapUsedBytes = 1639 << 20 }), KindSwap, grade.Warn, "80% used"},
		{name: "no swap", change: withSamples(func(_ int, s *query.Snapshot) { s.SwapTotalBytes = 0 })},

		// Network.
		{"errors moving", withSamples(func(_ int, s *query.Snapshot) { s.Net[0].ErrorsDelta = 1 }), KindNet, grade.Warn, "91 errors"},
		{"many drops", withSamples(func(_ int, s *query.Snapshot) { s.Net[0].DroppedDelta = 80 }), KindNet, grade.Warn, "dropped"},
		{name: "a trickle of drops", change: withSamples(func(i int, s *query.Snapshot) {
			if i%minute == 0 {
				s.Net[0].DroppedDelta = 1
			}
		})},
		{name: "idle card that always drops", change: withSamples(func(_ int, s *query.Snapshot) {
			s.Net[0].DroppedDelta, s.Net[0].RxPacketsPerSec = 7, 2
		})},
		{name: "drops lost in the traffic", change: withSamples(func(_ int, s *query.Snapshot) {
			s.Net[0].DroppedDelta, s.Net[0].RxPacketsPerSec = 80, 1e5
		})},
		{name: "one burst", change: withSamples(func(i int, s *query.Snapshot) {
			if i == 4 {
				s.Net[0].ErrorsDelta = 500
			}
		})},
		{name: "high counters that stand still", change: withSamples(func(_ int, s *query.Snapshot) { s.Net[0].RxErrors = 1e6 })},
		{name: "underived deltas", change: withSamples(func(_ int, s *query.Snapshot) { s.Net[0].ErrorsDelta, s.Net[0].Rates = 9, false })},

		// Disks.
		{"disk nearly full", withDisk(DiskWindow, func(float64) float64 { return 80 }), KindDiskBytes, grade.Warn, "80% of space used"},
		{"disk full", withDisk(DiskWindow, func(float64) float64 { return 95 }), KindDiskBytes, grade.Crit, "95%"},
		{"disk full, no history", withDisk(0, func(float64) float64 { return 95 }), KindDiskBytes, grade.Crit, "95%"},
		{"inodes nearly out", func(h *Host) { h.Status.Samples[0].Filesystems[0].InodesUsed = 92 * gib }, KindDiskInodes, grade.Crit, "92% of inodes used"},
		{name: "no inode table", change: func(h *Host) {
			h.Status.Samples[0].Filesystems[0].InodesTotal, h.Status.Samples[0].Filesystems[0].InodesUsed = 0, 0
		}},
		{"filling in five days", withDisk(DiskWindow, func(d float64) float64 { return 70 + 6*max(d, -10) }), KindDiskBytes, grade.Warn, "full in about 5 days"},
		{"filling with noise", withDisk(DiskWindow, func(d float64) float64 { return 70 + 4.5*d + noise.Float64() }), KindDiskBytes, grade.Warn, "full in about 6 days"},
		{"nearly there", withDisk(DiskWindow, func(d float64) float64 { return 92 + 5*d }), KindDiskBytes, grade.Crit, "full in about 38 hours"},
		{"daily steps", withDisk(DiskWindow, func(d float64) float64 { return 74 + 5*math.Floor(d) }), KindDiskBytes, grade.Warn, "full in about 5 days"},
		{name: "filling slowly", change: withDisk(DiskWindow, func(d float64) float64 { return 50 + d })},
		{name: "flat with noise", change: withDisk(DiskWindow, func(float64) float64 { return 70 + 4*noise.Float64() })},
		{name: "being emptied", change: withDisk(DiskWindow, func(d float64) float64 { return 30 - 4*d })},
		{name: "one big file", change: withDisk(DiskWindow, func(d float64) float64 {
			if d > -3 {
				return 74
			}
			return 20
		})},
		{name: "one big file halfway", change: withDisk(DiskWindow, func(d float64) float64 {
			if d > -7 {
				return 74
			}
			return 10
		})},
		{name: "weekly rotation", change: withDisk(DiskWindow, func(d float64) float64 { return 20 + 50*math.Mod(d+14.5, 7)/7 })},
		{name: "daily rotation", change: withDisk(DiskWindow, func(d float64) float64 { return 20 + 50*math.Mod(d+15, 1) })},
		{name: "daily rotation, short history", change: withDisk(4*24*time.Hour, func(d float64) float64 { return 20 + 50*math.Mod(d+15, 1) })},
		{name: "two days of growth", change: withDisk(48*time.Hour, func(d float64) float64 { return 70 + 10*d })},
		{name: "further ahead than the history", change: withDisk(4*24*time.Hour, func(d float64) float64 { return 70 + 5*d })},
		{name: "grown by a resize", change: func(h *Host) {
			withDisk(DiskWindow, func(d float64) float64 { return 60 + 4*d })(h)
			for i := range h.Disks[0].Readings {
				if i > 5 {
					h.Disks[0].Readings[i].TotalBytes = 70 * gib
				}
			}
		}},

		// Services.
		{"container failed", withService(func(_ int, r *query.ServiceReading) {
			r.State, r.ExitCode, r.FinishedAt = protocol.StateExited, ptr(1), ptr(now.Add(-time.Hour))
		}), KindServiceDown, grade.Crit, "down (exit 1)"},
		{"container killed", withService(func(_ int, r *query.ServiceReading) { r.State, r.ExitCode = protocol.StateExited, ptr(137) }),
			KindServiceDown, grade.Crit, "out of memory"},
		{name: "container stopped by hand", change: withService(func(_ int, r *query.ServiceReading) {
			r.State, r.ExitCode, r.StoppedByUser = protocol.StateExited, ptr(137), true
		})},
		{name: "job that finished", change: withService(func(_ int, r *query.ServiceReading) {
			r.State, r.ExitCode, r.StartedAt, r.FinishedAt = protocol.StateExited, ptr(0), ptr(now.Add(-time.Hour)), ptr(now.Add(-59*time.Minute))
		})},
		{"unit gone", func(h *Host) {
			h.Status.Services.Gone = []query.Service{{ServiceIdentity: query.ServiceIdentity{Key: "systemd/caddy.service", Name: "caddy"}, ServiceReading: query.ServiceReading{At: now.Add(-time.Hour)}}}
		}, KindServiceDown, grade.Crit, "no longer running"},
		{"crash loop", withService(func(i int, r *query.ServiceReading) {
			r.State, r.ExitCode = protocol.StateRestarting, ptr(2)
			if i%60 == 0 {
				r.RestartsDelta = ptr(uint64(2))
			}
		}), KindRestarts, grade.Crit, "restarting (exit 2), 12 times"},
		{"crashed once", withService(func(i int, r *query.ServiceReading) {
			if i == 50 {
				r.RestartsDelta, r.Restarted = ptr(uint64(1)), true
			}
		}), KindRestarts, grade.Warn, "restarted once"},
		{"crashes often", withService(func(i int, r *query.ServiceReading) {
			if i%100 == 50 {
				r.RestartsDelta, r.Restarted = ptr(uint64(1)), true
			}
		}), KindRestarts, grade.Crit, "restarted 4 times"},
		{"unit starting over and over", withService(func(i int, r *query.ServiceReading) { r.RestartsDelta, r.Restarted = nil, i%60 == 0 }),
			KindRestarts, grade.Warn, "started again 6 times"},
		{name: "restarted by hand", change: withService(func(i int, r *query.ServiceReading) { r.RestartsDelta, r.Restarted = nil, i == 50 })},
		{"out of memory inside", withService(func(i int, r *query.ServiceReading) {
			if i == 9 {
				r.OOMKillsDelta = ptr(uint64(2))
			}
		}), KindOOM, grade.Warn, "killed twice"},
		{"near its limit", withService(func(_ int, r *query.ServiceReading) { r.MemBytes = ptr(uint64(930)) }), KindServiceMem, grade.Crit, "93% of its memory limit"},
		{name: "a memory spike", change: withService(func(i int, r *query.ServiceReading) {
			if i < minute {
				r.MemBytes = ptr(uint64(990))
			}
		})},
		{name: "no limit", change: withService(func(_ int, r *query.ServiceReading) { r.MemBytes, r.MemLimitBytes = ptr(uint64(gib)), nil })},
		{name: "services from an older sample", change: func(h *Host) {
			withService(func(_ int, r *query.ServiceReading) { r.State = protocol.StateDead })(h)
			h.Status.Services.At = now.Add(-time.Minute)
		}},

		// Logs.
		{"errors rising", withLogs(time.Hour, 30, 8), KindLogErrors, grade.Warn, "logged 30 errors in the last 15 minutes, against 2"},
		{"errors from nothing", withLogs(time.Hour, 10, 0), KindLogErrors, grade.Warn, "against 0"},
		{name: "errors as usual", change: withLogs(time.Hour, 100, 400)},
		{name: "a few errors", change: withLogs(time.Hour, 9, 0)},
		{name: "errors but nothing to compare with", change: withLogs(5*time.Minute, 100, 0)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := healthy("web-01")
			tc.change(&h)
			got := check(h).Problems
			if tc.kind == "" {
				if len(got) != 0 {
					t.Fatalf("reported %+v", got)
				}
				return
			}
			if len(got) != 1 {
				t.Fatalf("want one %s problem, got %+v", tc.kind, got)
			}
			if p := got[0]; p.Kind != tc.kind || p.Severity != tc.severity || !strings.Contains(p.Detail, tc.detail) || p.Host != "web-01" {
				t.Errorf("got %+v", p)
			}
		})
	}
}

func withLogs(earlier time.Duration, recent, before int) func(*Host) {
	return func(h *Host) {
		h.LogsAt = now
		h.Logs = &errcount.Counts{Earlier: earlier, Services: []errcount.Service{{Service: "web", Recent: recent, Earlier: before}}}
	}
}

func TestSince(t *testing.T) {
	h := healthy("web-01")
	withSamples(func(i int, s *query.Snapshot) {
		if i <= 90 && i != 20 {
			s.CPU.BusyPct = 95
		}
		s.MemUsedBytes = 8 * gib
	})(&h)
	withDisk(DiskWindow, func(d float64) float64 {
		if d < -3 {
			return 50
		}
		return 80
	})(&h)
	since := map[Kind]Problem{}
	for _, p := range check(h).Problems {
		since[p.Kind] = p
	}
	if p := since[KindCPU]; !p.Since.Equal(now.Add(-15*time.Minute)) || p.OrEarlier {
		t.Errorf("cpu since %s (or earlier %t)", p.Since, p.OrEarlier)
	}
	if p := since[KindMemory]; !p.Since.Equal(h.Status.Samples[119].At) || !p.OrEarlier {
		t.Errorf("memory since %s (or earlier %t)", p.Since, p.OrEarlier)
	}
	if p := since[KindDiskBytes]; !p.Since.Equal(now.Add(-72*time.Hour)) || p.OrEarlier {
		t.Errorf("disk since %s (or earlier %t)", p.Since, p.OrEarlier)
	}
}

func TestWhatCannotBeJudgedIsSaid(t *testing.T) {
	cases := []struct {
		name   string
		change func(*Host)
		what   []string
	}{
		{"healthy", func(*Host) {}, nil},
		{"new host", func(h *Host) {
			h.Status.Samples = h.Status.Samples[:3]
			h.Disks = history(time.Hour, func(float64) float64 { return 40 })
		}, []string{"CPU", "memory", "disk growth"}},
		{"one sample", func(h *Host) { h.Status.Samples = h.Status.Samples[:1] }, []string{"CPU", "memory"}},
		{"no filesystems", func(h *Host) { h.Status.Samples[0].Filesystems = nil }, []string{"disks"}},
		{"old collector", func(h *Host) {
			h.Disks, h.DisksUnread = nil, "too old"
			h.Services, h.ServicesUnread = nil, "too old"
		}, []string{"disk growth", "service restarts and memory"}},
		{"agent without services", func(h *Host) { h.Status.Services = nil }, []string{"services"}},
		{"services no longer readable", func(h *Host) { h.Status.Services.At = now.Add(-time.Hour) }, []string{"services"}},
		{"unknown state", withService(func(_ int, r *query.ServiceReading) { r.State = protocol.StateUnknown }), []string{"service state"}},
		{"logs unreadable", func(h *Host) { h.LogsUnread = "permission denied" }, []string{"logs"}},
		{"journal too short", withLogs(time.Minute, 0, 0), []string{"logs"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := healthy("web-01")
			tc.change(&h)
			var what []string
			for _, u := range check(h).Unchecked {
				what = append(what, u.What)
			}
			if !slices.Equal(what, tc.what) {
				t.Errorf("unchecked %q, want %q", what, tc.what)
			}
		})
	}
}

func TestReporting(t *testing.T) {
	stale := healthy("web-01")
	stale.Status.LastSeen = now.Add(-time.Hour)
	withSamples(func(_ int, s *query.Snapshot) { s.CPU.BusyPct = 100 })(&stale)
	never := Host{Status: query.HostStatus{Host: protocol.Host{ID: "web-01"}}}

	at := func(ago time.Duration) *time.Time { return ptr(now.Add(-ago)) }
	live := query.TargetStatus{Target: "a@web", HostID: "web-01", LastAttempt: at(time.Hour), LastSuccess: at(time.Second)}
	failing := query.TargetStatus{Target: "a@web", HostID: "web-01", LastAttempt: at(time.Second), LastSuccess: at(time.Hour), Failures: 3, LastError: "no route"}
	stopped := query.TargetStatus{Target: "a@web", HostID: "web-01", LastAttempt: at(2 * time.Hour), LastSuccess: at(time.Hour)}
	pending := query.TargetStatus{Target: "a@web", HostID: "web-01", LastAttempt: at(time.Second)}
	neverAnswered := query.TargetStatus{Target: "a@web", LastAttempt: at(time.Second), Failures: 1, LastError: "refused"}
	gap := live
	gap.GapFrom, gap.GapUntil = at(3*time.Hour), at(2*time.Hour)

	cases := []struct {
		name         string
		host         *Host
		targets      []query.TargetStatus
		kinds        []Kind
		unchecked    int
		seen, unseen int
	}{
		{"fresh, nothing recorded", ptr(healthy("web-01")), nil, nil, 0, 1, 0},
		{"fresh, live", ptr(healthy("web-01")), []query.TargetStatus{live}, nil, 0, 1, 0},
		{"fresh, session just dropped", ptr(healthy("web-01")), []query.TargetStatus{failing}, nil, 0, 1, 0},
		{"stale, nothing recorded", &stale, nil, []Kind{KindCPU}, 1, 0, 1},
		{"stale, live", &stale, []query.TargetStatus{live}, []Kind{KindSilent}, 0, 0, 1},
		{"stale, failing", &stale, []query.TargetStatus{failing}, []Kind{KindUnreachable}, 0, 0, 1},
		{"stale, one of two names live", &stale, []query.TargetStatus{live, failing}, []Kind{KindSilent}, 0, 0, 1},
		{"stale, collector stopped", &stale, []query.TargetStatus{stopped}, []Kind{KindNotPulled}, 0, 0, 1},
		{"stale, pending", &stale, []query.TargetStatus{pending}, nil, 1, 0, 1},
		{"no samples", &never, nil, nil, 1, 0, 1},
		{"no samples, live", &never, []query.TargetStatus{live}, []Kind{KindSilent}, 0, 0, 1},
		{"target that never answered", nil, []query.TargetStatus{neverAnswered}, []Kind{KindUnreachable}, 0, 0, 1},
		{"gap", ptr(healthy("web-01")), []query.TargetStatus{gap}, []Kind{KindGap}, 0, 1, 0},
		{"nothing at all", nil, nil, nil, 0, 0, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := Facts{Now: now, Targets: tc.targets}
			if tc.host != nil {
				f.Hosts = []Host{*tc.host}
			}
			r := Check(f)
			var kinds []Kind
			for _, p := range r.Problems {
				kinds = append(kinds, p.Kind)
			}
			if !slices.Equal(kinds, tc.kinds) || len(r.Unchecked) != tc.unchecked || r.Seen != tc.seen || r.Unseen != tc.unseen {
				t.Errorf("got %+v", r)
			}
			if clear := tc.seen == 1 && len(tc.kinds) == 0; r.Clear() != clear {
				t.Errorf("Clear() = %t", r.Clear())
			}
		})
	}
}

func TestWorstFirstWithStableIDs(t *testing.T) {
	a, b := healthy("a"), healthy("b")
	withSamples(func(_ int, s *query.Snapshot) { s.CPU.BusyPct = 80 })(&a)
	withDisk(DiskWindow, func(float64) float64 { return 95 })(&b)
	withService(func(_ int, r *query.ServiceReading) { r.State = protocol.StateDead })(&b)
	ids := func() (out []string) {
		for _, p := range Check(Facts{Now: now, Hosts: []Host{a, b}}).Problems {
			out = append(out, p.ID)
		}
		return out
	}
	want := []string{"service-down/b/container%2Fweb", "disk-bytes/b/%2F", "cpu/a/"}
	if got := ids(); !slices.Equal(got, want) {
		t.Fatalf("ids = %q, want %q", got, want)
	}
	withSamples(func(_ int, s *query.Snapshot) { s.CPU.BusyPct = 99 })(&a)
	if got := ids(); !slices.Contains(got, "cpu/a/") {
		t.Errorf("the id changed with the figure: %q", got)
	}
	for _, k := range []Kind{KindSilent, KindGap, KindSteal, KindServiceMem} {
		if !slices.Contains(kindOrder, k) {
			t.Errorf("%s has no place in the order", k)
		}
	}
}
