package protocol

import (
	"errors"
	"fmt"
	"math"
	"time"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
)

// MaxServices caps the services in one sample. The agent stops at the same
// number, dropping the longest-stopped containers first.
const MaxServices = 64

// MaxServiceNameLen bounds each of a service's names, in bytes.
const MaxServiceNameLen = 256

// ServiceKind is what runs a service.
type ServiceKind string

const (
	KindContainer ServiceKind = "container"
	KindSystemd   ServiceKind = "systemd"
)

// ServiceState is Docker's word for what a container is doing. A systemd
// service is only ever StateRunning: the agent cannot see one that is not.
type ServiceState string

const (
	// StateUnknown is a container whose record the agent could not read, or
	// which that record says is running when nothing is.
	StateUnknown    ServiceState = ""
	StateCreated    ServiceState = "created"
	StateRunning    ServiceState = "running"
	StatePaused     ServiceState = "paused"
	StateRestarting ServiceState = "restarting"
	StateExited     ServiceState = "exited"
	StateDead       ServiceState = "dead"
)

// Service is a container or systemd service at sample time. A nil field is
// one the agent does not know, which is never the same as zero.
type Service struct {
	Kind ServiceKind `json:"kind"`

	// ID is the container id, or the unit name including ".service". A
	// recreated container is a new ID; a restarted one is not.
	ID string `json:"id"`

	// Name is what the logs call this service (their "src"): the compose
	// service, else the container name, else the unit without ".service".
	// Two containers can share one.
	Name string `json:"name"`

	// Container is the container's own name, unique on its host, and
	// Project its compose project.
	Container string `json:"container,omitempty"`
	Project   string `json:"project,omitempty"`

	State ServiceState `json:"state,omitempty"`

	StartedAt *time.Time `json:"started_at,omitempty"`
	// FinishedAt and ExitCode are how the last run ended, and are set only
	// while the service is not running.
	FinishedAt *time.Time `json:"finished_at,omitempty"`
	ExitCode   *int       `json:"exit_code,omitempty"`
	// StoppedByUser separates "docker stop" from stopping by itself.
	StoppedByUser bool `json:"stopped_by_user,omitempty"`

	// Restarts counts restarts made by Docker's restart policy. Docker
	// zeroes it on a manual start. Always nil for systemd, whose count is
	// only available over D-Bus.
	Restarts *uint64 `json:"restarts,omitempty"`

	// CPUSecs and OOMKills are cumulative since StartedAt.
	CPUSecs  *float64 `json:"cpu_secs,omitempty"`
	OOMKills *uint64  `json:"oom_kills,omitempty"`

	// MemBytes is the working set: memory in use less reclaimable page
	// cache, as docker stats counts it.
	MemBytes *uint64 `json:"mem_bytes,omitempty"`
	// MemLimitBytes is nil when there is no limit, too.
	MemLimitBytes *uint64 `json:"mem_limit_bytes,omitempty"`
}

// Validate checks one service entry.
func (s *Service) Validate() error {
	if s.Kind != KindContainer && s.Kind != KindSystemd {
		return fmt.Errorf("kind %q is not one this collector knows", s.Kind)
	}
	if s.ID == "" || s.Name == "" {
		return errors.New("id and name are required")
	}
	for _, text := range []string{s.ID, s.Name, s.Container, s.Project, string(s.State)} {
		if len(text) > MaxServiceNameLen {
			return fmt.Errorf("a name is %d bytes, limit is %d", len(text), MaxServiceNameLen)
		}
		if hasControlChars(text) {
			return errors.New("a name contains control characters")
		}
	}
	if s.CPUSecs != nil && *s.CPUSecs < 0 {
		return fmt.Errorf("cpu_secs %g is negative", *s.CPUSecs)
	}
	return nil
}

// Resource attributes of a service. One with a container.id or a
// systemd.unit.name is a service of its host.
const (
	AttrServiceName      = "service.name"
	AttrServiceNamespace = "service.namespace" // the compose project
	AttrContainerID      = "container.id"
	AttrContainerName    = "container.name"
	AttrSystemdUnit      = "systemd.unit.name" // systemd receiver
)

// Service metrics. Semconv names container CPU and memory; the limit and
// restart count are the collector-contrib docker stats receiver's, and
// systemd.service.* its systemd receiver's.
const (
	MetricContainerCPU      = "container.cpu.time"
	MetricContainerMemory   = "container.memory.working_set"
	MetricContainerMemLimit = "container.memory.usage.limit"
	MetricContainerRestarts = "container.restarts"
	MetricContainerOOMKills = "j_mon.container.oom_kill.count"

	MetricSystemdCPU      = "systemd.service.cpu.time" // microseconds
	MetricSystemdMemory   = "j_mon.systemd.service.memory.working_set"
	MetricSystemdMemLimit = "j_mon.systemd.service.memory.limit"
	MetricSystemdOOMKills = "j_mon.systemd.service.oom_kill.count"

	// MetricServiceCount is on the host's own resource, and present whenever
	// the agent could look for services, so that none is an answer.
	MetricServiceCount = "j_mon.service.count"
	// MetricServiceState is 1, with the state as an attribute.
	MetricServiceState    = "j_mon.service.state"
	MetricServiceStart    = "j_mon.service.start_time"
	MetricServiceEnd      = "j_mon.service.end_time"
	MetricServiceExitCode = "j_mon.service.exit_code"

	attrServiceState     = "j_mon.service.state"
	attrServiceStoppedBy = "j_mon.service.stopped_by"
	stateUnknownOnWire   = "unknown"
)

// serviceOf is the service a resource describes, or nil if it is not one.
func serviceOf(a attrs) *Service {
	s := &Service{
		Name:      a.str(AttrServiceName),
		Container: a.str(AttrContainerName),
		Project:   a.str(AttrServiceNamespace),
	}
	if id := a.str(AttrContainerID); id != "" {
		s.Kind, s.ID = KindContainer, id
		if s.Name == "" {
			s.Name = s.Container
		}
		if s.Name == "" {
			s.Name = id[:min(len(id), 12)]
		}
		return s
	}
	if unit := a.str(AttrSystemdUnit); unit != "" {
		s.Kind, s.ID = KindSystemd, unit
		if s.Name == "" {
			s.Name = unit
		}
		return s
	}
	return nil
}

// servicePoint files a point of a service's resource. It reports false for
// a metric that is not about the service: other exporters put container.id
// on resources that describe the host.
func (d *decoder) servicePoint(host string, base *Service, name string, p *metricspb.NumberDataPoint) bool {
	var set func(*Service)
	switch name {
	case MetricContainerCPU, MetricSystemdCPU:
		secs := number(p)
		if name == MetricSystemdCPU {
			secs /= 1e6
		}
		set = func(s *Service) {
			// Other sources may split it by mode; the total is the sum.
			if s.CPUSecs != nil {
				secs += *s.CPUSecs
			}
			s.CPUSecs = &secs
		}
	case MetricContainerMemory, MetricSystemdMemory:
		set = func(s *Service) { s.MemBytes = ptr(count(p)) }
	case MetricContainerMemLimit, MetricSystemdMemLimit:
		set = func(s *Service) { s.MemLimitBytes = ptr(count(p)) }
	case MetricContainerOOMKills, MetricSystemdOOMKills:
		set = func(s *Service) { s.OOMKills = ptr(count(p)) }
	case MetricContainerRestarts:
		set = func(s *Service) { s.Restarts = ptr(count(p)) }
	case MetricServiceState:
		a := attrsOf(p.GetAttributes())
		set = func(s *Service) {
			if state := a.str(attrServiceState); state != stateUnknownOnWire {
				s.State = ServiceState(state)
			}
			s.StoppedByUser = a.str(attrServiceStoppedBy) == "user"
		}
	case MetricServiceStart:
		set = func(s *Service) { s.StartedAt = unixTime(number(p)) }
	case MetricServiceEnd:
		set = func(s *Service) { s.FinishedAt = unixTime(number(p)) }
	case MetricServiceExitCode:
		set = func(s *Service) { s.ExitCode = ptr(int(count(p))) }
	default:
		return false
	}

	b := d.sample(host, p.GetTimeUnixNano())
	key := serviceKey{base.Kind, base.ID}
	i, ok := b.services[key]
	if !ok {
		i = len(b.sample.Services)
		b.services[key] = i
		b.sample.Services = append(b.sample.Services, *base)
	}
	set(&b.sample.Services[i])
	return true
}

type serviceKey struct {
	kind ServiceKind
	id   string
}

// unixTime is seconds since the epoch as a time, to the millisecond, which
// is what storage keeps.
func unixTime(secs float64) *time.Time {
	if secs <= 0 || secs > math.MaxInt64/1e9 {
		return nil
	}
	return ptr(time.UnixMilli(int64(math.Round(secs * 1e3))).UTC())
}

func ptr[T any](v T) *T { return &v }

// encodeService is one service as its resource, as the agent sends it.
func encodeService(hostID string, scope *commonpb.InstrumentationScope, at time.Time, s *Service) *metricspb.ResourceMetrics {
	attrs := []*commonpb.KeyValue{strAttr(AttrHostID, hostID), strAttr(AttrServiceName, s.Name)}
	if s.Project != "" {
		attrs = append(attrs, strAttr(AttrServiceNamespace, s.Project))
	}
	e := encoder{at: uint64(at.UnixNano())}
	if s.StartedAt != nil {
		e.boot = uint64(s.StartedAt.UnixNano())
	}
	memory, limit, oomKills := MetricContainerMemory, MetricContainerMemLimit, MetricContainerOOMKills
	if s.Kind == KindSystemd {
		memory, limit, oomKills = MetricSystemdMemory, MetricSystemdMemLimit, MetricSystemdOOMKills
		attrs = append(attrs, strAttr(AttrSystemdUnit, s.ID))
		if s.CPUSecs != nil {
			e.sum(MetricSystemdCPU, "us", true, e.int(uint64(math.Round(*s.CPUSecs*1e6))))
		}
	} else {
		attrs = append(attrs, strAttr(AttrContainerID, s.ID))
		if s.Container != "" {
			attrs = append(attrs, strAttr(AttrContainerName, s.Container))
		}
		if s.CPUSecs != nil {
			e.sum(MetricContainerCPU, "s", true, e.dbl(*s.CPUSecs))
		}
	}
	if s.MemBytes != nil {
		e.sum(memory, "By", false, e.int(*s.MemBytes))
	}
	if s.MemLimitBytes != nil {
		e.sum(limit, "By", false, e.int(*s.MemLimitBytes))
	}
	if s.OOMKills != nil {
		e.sum(oomKills, "{kill}", true, e.int(*s.OOMKills))
	}
	if s.Restarts != nil {
		e.sum(MetricContainerRestarts, "{restart}", true, e.int(*s.Restarts))
	}
	state := []string{attrServiceState, string(s.State)}
	if s.State == StateUnknown {
		state[1] = stateUnknownOnWire
	}
	if s.StoppedByUser {
		state = append(state, attrServiceStoppedBy, "user")
	}
	e.gauge(MetricServiceState, "1", e.int(1, state...))
	if s.StartedAt != nil {
		e.gauge(MetricServiceStart, "s", e.dbl(float64(s.StartedAt.UnixMilli())/1e3))
	}
	if s.FinishedAt != nil {
		e.gauge(MetricServiceEnd, "s", e.dbl(float64(s.FinishedAt.UnixMilli())/1e3))
	}
	if s.ExitCode != nil {
		e.gauge(MetricServiceExitCode, "1", e.int(uint64(max(*s.ExitCode, 0))))
	}
	return &metricspb.ResourceMetrics{
		Resource:     &resourcepb.Resource{Attributes: attrs},
		ScopeMetrics: []*metricspb.ScopeMetrics{{Scope: scope, Metrics: e.metrics}},
	}
}
