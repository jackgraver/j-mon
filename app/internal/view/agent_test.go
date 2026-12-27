package view

import (
	"strings"
	"testing"
	"time"

	"j-mon/internal/protocol"
	"j-mon/internal/query"
)

func TestDetailSaysHowTheAgentIsDoing(t *testing.T) {
	h := host("web-01", 0, 10, 10, 10)
	line := func() string {
		out := render(t, func(b *strings.Builder) error { return Detail(b, &h, testOptions()) })
		for _, l := range strings.Split(out, "\n") {
			if strings.HasPrefix(l, "offsite agent: ") {
				return l
			}
		}
		return ""
	}
	if got := line(); got != "" {
		t.Errorf("an agent that doesn't say: %q", got)
	}

	health := func(cpu float64) *protocol.AgentHealth {
		mem := uint64(2 << 20)
		return &protocol.AgentHealth{BacklogBytes: 5 << 20, BacklogLimitBytes: 200 << 20, CPUSecs: &cpu, MemBytes: &mem}
	}
	h.Samples[0].Agent = health(1.0)
	if got := line(); !strings.Contains(got, "all collected") || strings.Contains(got, "CPU") || strings.Contains(got, "so far") {
		t.Errorf("one sample: %q", got)
	}

	oldest := now.Add(-3 * time.Hour)
	h.Samples[0].Agent.OldestAt = &oldest
	h.Samples[0].Agent.AgentCounts = protocol.AgentCounts{SamplesLost: 7, FilesDamaged: 1}
	// It restarted between the last two.
	for i, cpu := range []float64{0.9, 0.8, 5} {
		h.Samples = append(h.Samples, query.Snapshot{At: now.Add(-time.Duration(i+1) * 100 * time.Second), Agent: health(cpu)})
	}
	want := "offsite agent: 2.0M memory  ·  0.10% CPU  ·  5.0M of 200M on disk, not collected for 3h  ·  so far: 7 samples lost, 1 file damaged"
	if got := line(); got != want {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}
