package query

import (
	"time"

	"j-mon/internal/protocol"
)

// ServiceIdentity says which service a reading is of.
type ServiceIdentity struct {
	// Key identifies the service on its host for as long as it keeps its
	// name, across restarts and container recreation: "container/<container
	// name>" or "systemd/<unit>". It is what ServiceFilter.Key takes.
	Key string `json:"key"`

	Kind protocol.ServiceKind `json:"kind"`

	// Name is the source name the logs use (`j-mon logs`' src), so it is
	// what to filter logs by. Two services on a host can share one: compose
	// replicas, or the same compose service in two projects. Key, Container
	// and Project tell them apart.
	Name      string `json:"name"`
	Container string `json:"container,omitempty"`
	Project   string `json:"project,omitempty"`
}

// ServiceReading is a service at one moment, with what could be derived
// from the reading before it. Nil is unknown throughout, never zero.
type ServiceReading struct {
	At time.Time `json:"at"`

	// Instance is the container id, or the unit name. It changes when a
	// container is recreated, as on a deploy.
	Instance string `json:"instance"`

	State         protocol.ServiceState `json:"state,omitempty"`
	StartedAt     *time.Time            `json:"started_at,omitempty"`
	FinishedAt    *time.Time            `json:"finished_at,omitempty"`
	ExitCode      *int                  `json:"exit_code,omitempty"`
	StoppedByUser bool                  `json:"stopped_by_user,omitempty"`

	MemBytes      *uint64 `json:"mem_bytes,omitempty"`
	MemLimitBytes *uint64 `json:"mem_limit_bytes,omitempty"`

	// Restarts is Docker's count of automatic restarts. Always nil for a
	// systemd service; see Restarted.
	Restarts *uint64 `json:"restarts,omitempty"`
	OOMKills *uint64 `json:"oom_kills,omitempty"`

	// CPUPct is a share of one core since the previous reading, so it may
	// exceed 100. It is nil when there is nothing to diff against: the first
	// reading, one after a restart or recreation, or a counter that went
	// backwards.
	CPUPct *float64 `json:"cpu_pct,omitempty"`

	// RestartsDelta and OOMKillsDelta are how far the counts moved since the
	// previous reading, nil under the same conditions, except that Docker's
	// restart count carries on through a restart.
	RestartsDelta *uint64 `json:"restarts_delta,omitempty"`
	OOMKillsDelta *uint64 `json:"oom_kills_delta,omitempty"`

	// Restarted is whether the same instance has started again since the
	// previous reading, by hand or by itself. It is known for systemd too.
	Restarted bool `json:"restarted,omitempty"`

	// CPUSecs is the raw counter CPUPct comes from, kept out of the JSON as
	// Snapshot.CPUTime is.
	CPUSecs *float64 `json:"-"`
}

// Service is one service and one reading of it.
type Service struct {
	ServiceIdentity
	ServiceReading
}

// ServiceSeries is one service's history.
type ServiceSeries struct {
	ServiceIdentity
	// Readings are newest first, like HostStatus.Samples. One may be missing
	// for any sample: a systemd service has none while it is down.
	Readings []ServiceReading `json:"readings"`
}

// ServiceList is what a host was running when it last said.
type ServiceList struct {
	// At is the sample this comes from. Older than the host's latest sample
	// means the agent has stopped being able to read services.
	At time.Time `json:"at"`

	// Services is ordered by name, then key.
	Services []Service `json:"services"`

	// Gone is the systemd services that stopped being reported within
	// GoneFor of At after running for at least LongRunning, each with its
	// last reading. The agent cannot see a unit that is down, only that it
	// is no longer there.
	Gone []Service `json:"gone,omitempty"`

	// RecentRestarts is, by Key, how many restarts were seen over the
	// samples held in HostStatus.Samples. Services with none are absent.
	RecentRestarts map[string]uint64 `json:"recent_restarts,omitempty"`

	// Hidden names the services HideServices left out.
	Hidden []string `json:"-"`
}

const (
	// LongRunning is how long something must have run to be taken for a
	// service, whose ending is a problem, and not a job that finished.
	LongRunning = time.Hour

	// GoneFor is how long a vanished unit is reported, so one uninstalled on
	// purpose does not stay a problem forever.
	GoneFor = 24 * time.Hour
)

// ServiceProblem is what is wrong with a service, if anything.
type ServiceProblem string

const (
	ServiceOK         ServiceProblem = ""
	ServiceDown       ServiceProblem = "down"
	ServiceRestarting ServiceProblem = "restarting"
)

// Problem judges a reading by its state. A container someone stopped is not
// a problem, nor is one that exited cleanly soon after starting (a
// migration, say). One that failed is, and so is one that ended by itself
// after running for LongRunning, whatever its exit code.
func (r *ServiceReading) Problem() ServiceProblem {
	switch r.State {
	case protocol.StateRestarting:
		return ServiceRestarting
	case protocol.StateDead:
		return ServiceDown
	case protocol.StateExited:
		failed := r.ExitCode != nil && *r.ExitCode != 0
		ran := r.StartedAt != nil && r.FinishedAt != nil && r.FinishedAt.Sub(*r.StartedAt) >= LongRunning
		if !r.StoppedByUser && (failed || ran) {
			return ServiceDown
		}
	}
	return ServiceOK
}

// ServiceFilter selects service history. The zero value is every service's
// newest DefaultServiceReadings readings.
type ServiceFilter struct {
	// Key selects one service; Name selects every service the logs would
	// file under that name. Empty matches all.
	Key  string
	Name string

	// From and To bound the readings, inclusive. Zero is unbounded.
	From, To time.Time

	// Limit caps the readings per service, keeping the newest. Zero is
	// DefaultServiceReadings, and MaxServiceReadings the most.
	Limit int
}

const (
	DefaultServiceReadings = 1000
	// MaxServiceReadings is a little over a day at the default interval.
	MaxServiceReadings = 20_000
)

// Readings is the effective limit.
func (f ServiceFilter) Readings() int {
	if f.Limit <= 0 {
		return DefaultServiceReadings
	}
	return min(f.Limit, MaxServiceReadings)
}

// CurrentServices is the host's service list if it describes the latest
// sample. An older one is what the host used to run, not a finding.
func (h *HostStatus) CurrentServices() *ServiceList {
	latest := h.Latest()
	if h.Services == nil || latest == nil || h.Services.At.Before(latest.At) {
		return nil
	}
	return h.Services
}

// Labels names services as the logs do, adding the container's own name
// where that is shared.
func (l *ServiceList) Labels() func(*Service) string {
	uses := map[string]int{}
	for _, group := range [][]Service{l.Services, l.Gone} {
		for i := range group {
			uses[group[i].Name]++
		}
	}
	return func(s *Service) string {
		if uses[s.Name] > 1 && s.Container != "" && s.Container != s.Name {
			return s.Name + " (" + s.Container + ")"
		}
		return s.Name
	}
}
