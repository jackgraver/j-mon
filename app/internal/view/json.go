package view

import (
	"io"
	"time"

	"github.com/jackgraver/j-cli/output"

	"j-mon/internal/problems"
	"j-mon/internal/protocol"
	"j-mon/internal/query"
)

// The types here are what -o json prints, which scripts depend on: add fields,
// but don't rename or remove any. docs/json.md describes them. They are apart
// from the query types so that those can change, and so that what isn't known
// is null, where a query type has a zero and a flag beside it.

type statusJSON struct {
	Servers []serverJSON `json:"servers"`
	// CollectorProblems is nil when no remote collector was read.
	CollectorProblems []string `json:"collector_problems"`
}

type hostJSON struct {
	serverJSON
	Agent     *agentJSON             `json:"agent"`
	Processes *query.ProcessSnapshot `json:"processes"`
	History   []historyJSON          `json:"history"`
}

type serverJSON struct {
	ID           string `json:"id"`
	Hostname     string `json:"hostname"`
	OS           string `json:"os"`
	Kernel       string `json:"kernel"`
	Cores        *int   `json:"cores"`
	AgentVersion string `json:"agent_version"`

	Status    string    `json:"status"`
	FirstSeen time.Time `json:"first_seen"`
	LastSeen  time.Time `json:"last_seen"`

	SampledAt  *time.Time      `json:"sampled_at"`
	UptimeSecs *uint64         `json:"uptime_secs"`
	CPU        *cpuJSON        `json:"cpu"`
	Load       *loadJSON       `json:"load"`
	Memory     *memoryJSON     `json:"memory"`
	Swap       *swapJSON       `json:"swap"`
	Disks      []diskJSON      `json:"disks"`
	Network    []interfaceJSON `json:"network"`

	// Services is nil if the agent has never reported any.
	Services       []serviceJSON `json:"services"`
	ServicesAt     *time.Time    `json:"services_at"`
	HiddenServices []string      `json:"hidden_services"`
}

type cpuJSON struct {
	BusyPct   float64 `json:"busy_pct"`
	UserPct   float64 `json:"user_pct"`
	SystemPct float64 `json:"system_pct"`
	IowaitPct float64 `json:"iowait_pct"`
	StealPct  float64 `json:"steal_pct"`
}

type loadJSON struct {
	One     float64 `json:"1m"`
	Five    float64 `json:"5m"`
	Fifteen float64 `json:"15m"`
}

type memoryJSON struct {
	UsedPct        float64 `json:"used_pct"`
	UsedBytes      uint64  `json:"used_bytes"`
	TotalBytes     uint64  `json:"total_bytes"`
	AvailableBytes *uint64 `json:"available_bytes"`
}

type swapJSON struct {
	UsedPct    float64 `json:"used_pct"`
	UsedBytes  uint64  `json:"used_bytes"`
	TotalBytes uint64  `json:"total_bytes"`
}

type diskJSON struct {
	MountPoint     string   `json:"mount_point"`
	Device         string   `json:"device"`
	FSType         string   `json:"fs_type"`
	UsedPct        *float64 `json:"used_pct"`
	UsedBytes      uint64   `json:"used_bytes"`
	TotalBytes     uint64   `json:"total_bytes"`
	AvailableBytes *uint64  `json:"available_bytes"`
	InodesUsedPct  *float64 `json:"inodes_used_pct"`
}

type interfaceJSON struct {
	Name          string   `json:"name"`
	RxBytesPerSec *float64 `json:"rx_bytes_per_sec"`
	TxBytesPerSec *float64 `json:"tx_bytes_per_sec"`
	NewErrors     *uint64  `json:"new_errors"`
	NewDropped    *uint64  `json:"new_dropped"`
}

type serviceJSON struct {
	Key       string `json:"key"`
	Name      string `json:"name"`
	Kind      string `json:"kind"`
	Container string `json:"container"`
	Project   string `json:"project"`
	Instance  string `json:"instance"`

	State         *string    `json:"state"`
	Problem       *string    `json:"problem"`
	StartedAt     *time.Time `json:"started_at"`
	FinishedAt    *time.Time `json:"finished_at"`
	LastSeen      time.Time  `json:"last_seen"`
	ExitCode      *int       `json:"exit_code"`
	StoppedByUser bool       `json:"stopped_by_user"`

	CPUPct         *float64 `json:"cpu_pct"`
	MemBytes       *uint64  `json:"mem_bytes"`
	MemLimitBytes  *uint64  `json:"mem_limit_bytes"`
	Restarts       *uint64  `json:"restarts"`
	RecentRestarts uint64   `json:"recent_restarts"`
	OOMKills       *uint64  `json:"oom_kills"`
}

type agentJSON struct {
	CPUPct            *float64   `json:"cpu_pct"`
	MemBytes          *uint64    `json:"mem_bytes"`
	BacklogBytes      uint64     `json:"backlog_bytes"`
	BacklogLimitBytes uint64     `json:"backlog_limit_bytes"`
	BacklogOldestAt   *time.Time `json:"backlog_oldest_at"`
	protocol.AgentCounts
}

type historyJSON struct {
	At         time.Time `json:"at"`
	CPUPct     *float64  `json:"cpu_pct"`
	MemUsedPct *float64  `json:"mem_used_pct"`
}

type problemsJSON struct {
	Problems          []problemJSON   `json:"problems"`
	ErrorBursts       []problemJSON   `json:"error_bursts"`
	Muted             []problemJSON   `json:"muted"`
	Unchecked         []uncheckedJSON `json:"unchecked"`
	Checked           []checkedJSON   `json:"checked"`
	ServersChecked    int             `json:"servers_checked"`
	ServersNotChecked int             `json:"servers_not_checked"`
	LogsRead          bool            `json:"logs_read"`
	LogsReadAt        *time.Time      `json:"logs_read_at"`
}

type problemJSON struct {
	ID             string     `json:"id"`
	ShortID        string     `json:"short_id"`
	Kind           string     `json:"kind"`
	Severity       string     `json:"severity"`
	Server         string     `json:"server"`
	Subject        string     `json:"subject"`
	Detail         string     `json:"detail"`
	Since          *time.Time `json:"since"`
	SinceOrEarlier bool       `json:"since_or_earlier"`
}

type checkedJSON struct {
	Server string `json:"server"`
	What   string `json:"what"`
	Result string `json:"result"`
}

type uncheckedJSON struct {
	Server string `json:"server"`
	// What is nil if nothing on the server was checked.
	What *string `json:"what"`
	Why  string  `json:"why"`
}

const (
	statusStale = "stale"
	stateGone   = "gone"
)

// OverviewJSON is Overview for programs. collectorProblems is nil if no remote
// collector was read.
func OverviewJSON(w io.Writer, hosts []query.HostStatus, collectorProblems []string, o Options) error {
	o = o.normalise()
	out := statusJSON{Servers: make([]serverJSON, len(hosts)), CollectorProblems: collectorProblems}
	for i := range hosts {
		out.Servers[i] = serverForJSON(&hosts[i], o)
	}
	return output.JSON(w, out)
}

// DetailJSON is Detail for programs.
func DetailJSON(w io.Writer, h *query.HostStatus, o Options) error {
	out := hostJSON{
		serverJSON: serverForJSON(h, o.normalise()),
		Agent:      agentForJSON(h),
		Processes:  h.Processes,
		History:    make([]historyJSON, len(h.Samples)),
	}
	for i := range h.Samples {
		s := &h.Samples[i]
		out.History[i] = historyJSON{
			At:         s.At.UTC(),
			CPUPct:     known(s.CPU.Derived, s.CPU.BusyPct),
			MemUsedPct: known(s.MemTotalBytes > 0, s.MemPct()),
		}
	}
	return output.JSON(w, out)
}

// ProblemsJSON is Problems for programs. It always lists the muted problems.
func ProblemsJSON(w io.Writer, r problems.Report) error {
	out := problemsJSON{
		Problems:          problemsForJSON(r.Problems),
		ErrorBursts:       problemsForJSON(r.Bursts),
		Muted:             problemsForJSON(r.Muted),
		Unchecked:         make([]uncheckedJSON, len(r.Unchecked)),
		Checked:           make([]checkedJSON, len(r.Checked)),
		ServersChecked:    r.Seen,
		ServersNotChecked: r.Unseen,
		LogsRead:          !r.LogsAt.IsZero(),
		LogsReadAt:        known(!r.LogsAt.IsZero(), r.LogsAt.UTC()),
	}
	for i, c := range r.Checked {
		out.Checked[i] = checkedJSON{Server: c.Host, What: c.What, Result: c.Result}
	}
	for i, u := range r.Unchecked {
		out.Unchecked[i] = uncheckedJSON{Server: u.Host, What: known(u.What != "", u.What), Why: u.Why}
	}
	return output.JSON(w, out)
}

func problemsForJSON(found []problems.Problem) []problemJSON {
	out := make([]problemJSON, len(found))
	for i := range found {
		p := &found[i]
		out[i] = problemJSON{
			ID: p.ID, ShortID: problems.ShortID(p.ID), Kind: string(p.Kind), Severity: levelWord(p.Severity),
			Server: p.Host, Subject: p.Subject, Detail: p.Detail,
			Since: known(!p.Since.IsZero(), p.Since.UTC()), SinceOrEarlier: p.OrEarlier,
		}
	}
	return out
}

func serverForJSON(h *query.HostStatus, o Options) serverJSON {
	out := serverJSON{
		ID: h.Host.ID, Hostname: h.Host.Hostname, OS: h.Host.OS, Kernel: h.Host.Kernel,
		Cores: known(h.Host.Cores > 0, h.Host.Cores), AgentVersion: h.Host.AgentVersion,
		Status: statusStale, FirstSeen: h.FirstSeen.UTC(), LastSeen: h.LastSeen.UTC(),
		Disks: []diskJSON{}, Network: []interfaceJSON{}, HiddenServices: []string{},
	}
	if h.Services != nil {
		out.Services = servicesForJSON(h.Services)
		out.ServicesAt = utc(&h.Services.At)
		out.HiddenServices = append(out.HiddenServices, h.Services.Hidden...)
	}
	s := h.Latest()
	if s == nil {
		return out
	}
	if !isStale(h, o) {
		out.Status = levelWord(overallLevel(h))
	}
	out.SampledAt = utc(&s.At)
	out.UptimeSecs = known(s.UptimeSecs > 0, s.UptimeSecs)
	out.CPU = known(s.CPU.Derived, cpuJSON{
		BusyPct: s.CPU.BusyPct, UserPct: s.CPU.UserPct, SystemPct: s.CPU.SystemPct,
		IowaitPct: s.CPU.IowaitPct, StealPct: s.CPU.StealPct,
	})
	out.Load = known(s.Load1 != 0 || s.Load5 != 0 || s.Load15 != 0, loadJSON{s.Load1, s.Load5, s.Load15})
	out.Memory = known(s.MemTotalBytes > 0, memoryJSON{
		UsedPct: s.MemPct(), UsedBytes: s.MemUsedBytes, TotalBytes: s.MemTotalBytes,
		AvailableBytes: known(s.MemAvailableBytes > 0, s.MemAvailableBytes),
	})
	out.Swap = known(s.SwapTotalBytes > 0, swapJSON{UsedPct: s.SwapPct(), UsedBytes: s.SwapUsedBytes, TotalBytes: s.SwapTotalBytes})
	for _, f := range s.Filesystems {
		out.Disks = append(out.Disks, diskJSON{
			MountPoint: f.MountPoint, Device: f.Device, FSType: f.FSType,
			UsedPct: known(f.TotalBytes > 0, f.BytesPct()), UsedBytes: f.UsedBytes, TotalBytes: f.TotalBytes,
			AvailableBytes: known(f.AvailableBytes > 0, f.AvailableBytes),
			InodesUsedPct:  known(f.InodesTotal > 0, f.InodesPct()),
		})
	}
	for _, n := range s.Net {
		out.Network = append(out.Network, interfaceJSON{
			Name:          n.Name,
			RxBytesPerSec: known(n.Rates, n.RxPerSec), TxBytesPerSec: known(n.Rates, n.TxPerSec),
			NewErrors: known(n.Rates, n.ErrorsDelta), NewDropped: known(n.Rates, n.DroppedDelta),
		})
	}
	return out
}

func servicesForJSON(list *query.ServiceList) []serviceJSON {
	out := make([]serviceJSON, 0, len(list.Services)+len(list.Gone))
	for i := range list.Gone {
		s := serviceForJSON(&list.Gone[i], list)
		// The last reading is from when it was still running.
		s.State, s.Problem = known(true, stateGone), known(true, string(query.ServiceDown))
		s.CPUPct, s.MemBytes = nil, nil
		out = append(out, s)
	}
	for i := range list.Services {
		out = append(out, serviceForJSON(&list.Services[i], list))
	}
	return out
}

func serviceForJSON(s *query.Service, list *query.ServiceList) serviceJSON {
	problem := s.Problem()
	return serviceJSON{
		Key: s.Key, Name: s.Name, Kind: string(s.Kind), Container: s.Container, Project: s.Project, Instance: s.Instance,
		State:     known(s.State != protocol.StateUnknown, string(s.State)),
		Problem:   known(problem != query.ServiceOK, string(problem)),
		StartedAt: utc(s.StartedAt), FinishedAt: utc(s.FinishedAt), LastSeen: s.At.UTC(),
		ExitCode: s.ExitCode, StoppedByUser: s.StoppedByUser,
		CPUPct: s.CPUPct, MemBytes: s.MemBytes, MemLimitBytes: s.MemLimitBytes,
		Restarts: s.Restarts, RecentRestarts: list.RecentRestarts[s.Key], OOMKills: s.OOMKills,
	}
}

func agentForJSON(h *query.HostStatus) *agentJSON {
	latest := h.Latest()
	if latest == nil || latest.Agent == nil {
		return nil
	}
	a := latest.Agent
	pct, ok := agentCPU(h.Samples)
	return &agentJSON{
		CPUPct: known(ok, pct), MemBytes: a.MemBytes,
		BacklogBytes: a.BacklogBytes, BacklogLimitBytes: a.BacklogLimitBytes, BacklogOldestAt: utc(a.OldestAt),
		AgentCounts: a.AgentCounts,
	}
}

func levelWord(l level) string {
	switch l {
	case levelCrit:
		return "critical"
	case levelWarn:
		return "warning"
	}
	return "ok"
}

// known is v, or nil (null in JSON) if it isn't known.
func known[T any](ok bool, v T) *T {
	if !ok {
		return nil
	}
	return &v
}

func utc(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	return known(true, t.UTC())
}
