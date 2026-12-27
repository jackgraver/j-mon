package protocol

import (
	"math"
	"time"

	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"
)

// AgentHealth is how j-mon-agent itself is doing, as of just before the sample
// it comes with was saved.
type AgentHealth struct {
	// BacklogBytes is what the agent's samples take up on its disk, including
	// some that are confirmed but not deleted yet. Past BacklogLimitBytes the
	// oldest are dropped.
	BacklogBytes      uint64 `json:"backlog_bytes"`
	BacklogLimitBytes uint64 `json:"backlog_limit_bytes"`

	// OldestAt is when the oldest unconfirmed sample was taken; nil if there
	// was none.
	OldestAt *time.Time `json:"oldest_at,omitempty"`

	AgentCounts

	// CPUSecs is since the agent started, so it falls when that restarts.
	CPUSecs  *float64 `json:"cpu_secs,omitempty"`
	MemBytes *uint64  `json:"mem_bytes,omitempty"`
}

// AgentCounts are totals since the agent's backlog directory was made.
type AgentCounts struct {
	// SamplesLost could not be written to the agent's disk.
	SamplesLost uint64 `json:"samples_lost"`
	// FilesThinned and FilesDropped had to make room, and FilesDamaged could not
	// be read back.
	FilesThinned uint64 `json:"files_thinned"`
	FilesDropped uint64 `json:"files_dropped"`
	FilesDamaged uint64 `json:"files_damaged"`
}

const (
	MetricAgentBacklogSize  = "j_mon.agent.backlog.size"
	MetricAgentBacklogLimit = "j_mon.agent.backlog.limit"
	MetricAgentOldestTime   = "j_mon.agent.backlog.oldest_time"
	MetricAgentSamplesLost  = "j_mon.agent.samples.lost"
	MetricAgentBacklogFiles = "j_mon.agent.backlog.files"
	MetricAgentCPUTime      = "j_mon.agent.cpu.time"
	MetricAgentMemory       = "j_mon.agent.memory.usage"

	attrAgentFileFate = "j_mon.agent.file.fate"
)

// agentPoint files a point if it is about the agent itself.
func (s *Sample) agentPoint(name string, attrs attrs, p *metricspb.NumberDataPoint) {
	a := s.Agent
	if a == nil {
		a = &AgentHealth{}
	}
	switch name {
	case MetricAgentBacklogSize:
		a.BacklogBytes = count(p)
	case MetricAgentBacklogLimit:
		a.BacklogLimitBytes = count(p)
	case MetricAgentOldestTime:
		at := time.UnixMilli(int64(math.Round(number(p) * 1e3))).UTC()
		a.OldestAt = &at
	case MetricAgentSamplesLost:
		a.SamplesLost = count(p)
	case MetricAgentBacklogFiles:
		switch attrs.str(attrAgentFileFate) {
		case "thinned":
			a.FilesThinned = count(p)
		case "dropped":
			a.FilesDropped = count(p)
		case "damaged":
			a.FilesDamaged = count(p)
		}
	case MetricAgentCPUTime:
		v := number(p)
		a.CPUSecs = &v
	case MetricAgentMemory:
		v := count(p)
		a.MemBytes = &v
	default:
		return
	}
	s.Agent = a
}

func (e *encoder) agent(a *AgentHealth) {
	e.sum(MetricAgentBacklogSize, "By", false, e.int(a.BacklogBytes))
	e.sum(MetricAgentBacklogLimit, "By", false, e.int(a.BacklogLimitBytes))
	if a.OldestAt != nil {
		e.gauge(MetricAgentOldestTime, "s", e.dbl(float64(a.OldestAt.UnixMilli())/1e3))
	}
	e.sum(MetricAgentSamplesLost, "{sample}", true, e.int(a.SamplesLost))
	e.sum(MetricAgentBacklogFiles, "{file}", true,
		e.int(a.FilesThinned, attrAgentFileFate, "thinned"),
		e.int(a.FilesDropped, attrAgentFileFate, "dropped"),
		e.int(a.FilesDamaged, attrAgentFileFate, "damaged"))
	if a.CPUSecs != nil {
		e.sum(MetricAgentCPUTime, "s", true, e.dbl(*a.CPUSecs))
	}
	if a.MemBytes != nil {
		e.sum(MetricAgentMemory, "By", false, e.int(*a.MemBytes))
	}
}
