package problems

import (
	"strings"
	"testing"
	"time"

	"j-mon/internal/grade"
	"j-mon/internal/protocol"
	"j-mon/internal/query"
)

// selfReporting is a healthy host whose agent says how it is doing.
func selfReporting(change func(*protocol.AgentHealth)) Host {
	h := healthy("web-01")
	h.Status.Host.AgentVersion = "0.1.0"
	a := &protocol.AgentHealth{BacklogBytes: 1 << 20, BacklogLimitBytes: 200 << 20}
	change(a)
	h.Status.Samples[0].Agent = a
	return h
}

func readings(counts ...protocol.AgentCounts) (out []query.AgentReading) {
	for i, c := range counts {
		out = append(out, query.AgentReading{At: now.Add(time.Duration(i-len(counts)) * time.Hour), AgentCounts: c})
	}
	return out
}

// expect checks for exactly one problem, or none if kind is empty.
func expect(t *testing.T, r Report, kind Kind, severity grade.Level, detail string) {
	t.Helper()
	if kind == "" {
		if len(r.Problems) > 0 {
			t.Errorf("problems = %+v, want none", r.Problems)
		}
		return
	}
	if len(r.Problems) != 1 {
		t.Fatalf("problems = %+v, want one", r.Problems)
	}
	if p := r.Problems[0]; p.Kind != kind || p.Severity != severity || !strings.Contains(p.Detail, detail) {
		t.Errorf("problem = %+v, want %s with %q", p, kind, detail)
	}
}

func TestLostSamples(t *testing.T) {
	type counts = protocol.AgentCounts
	for name, tc := range map[string]struct {
		readings []query.AgentReading
		detail   string
		since    time.Duration
	}{
		"nothing known":        {nil, "", 0},
		"only before":          {readings(counts{SamplesLost: 5, FilesDamaged: 1}), "", 0},
		"lost":                 {readings(counts{SamplesLost: 5}, counts{SamplesLost: 6}, counts{SamplesLost: 9}), "4 samples could not be saved", 2 * time.Hour},
		"one":                  {readings(counts{}, counts{SamplesLost: 1}), "1 sample could", time.Hour},
		"new backlog":          {readings(counts{SamplesLost: 5}, counts{}), "", 0},
		"new backlog and lost": {readings(counts{SamplesLost: 5}, counts{SamplesLost: 2}), "2 samples", time.Hour},
		"dropped":              {readings(counts{}, counts{FilesDropped: 2}), "2 files of samples nobody had collected", time.Hour},
		"damaged":              {readings(counts{}, counts{FilesDamaged: 1}), "1 file of samples could not be read back", time.Hour},
		"thinned":              {readings(counts{}, counts{FilesThinned: 3}), "over half full, so 3 files", time.Hour},
	} {
		t.Run(name, func(t *testing.T) {
			h := selfReporting(func(*protocol.AgentHealth) {})
			h.AgentChanges = tc.readings
			r := check(h)
			if tc.detail == "" {
				expect(t, r, "", 0, "")
				return
			}
			expect(t, r, KindLostSamples, grade.Warn, tc.detail)
			if want := now.Add(-tc.since); !r.Problems[0].Since.Equal(want) {
				t.Errorf("since %s, want %s", r.Problems[0].Since, want)
			}
		})
	}
}

func TestAgentsThatDoNotSay(t *testing.T) {
	h := healthy("web-01")
	if r := check(h); len(r.Unchecked) != 0 {
		t.Errorf("a host with no j-mon-agent: %+v", r.Unchecked)
	}
	h.Status.Host.AgentVersion = "0.1.0"
	r := check(h)
	expect(t, r, "", 0, "")
	if len(r.Unchecked) != 1 || !strings.Contains(r.Unchecked[0].Why, "older than this j-mon") || !r.Clear() {
		t.Errorf("unchecked = %+v, clear %v", r.Unchecked, r.Clear())
	}
}

func TestBacklog(t *testing.T) {
	ago := func(d time.Duration) *time.Time { return ptr(now.Add(-d)) }
	for name, tc := range map[string]struct {
		pct      uint64
		oldest   *time.Time
		caughtUp *time.Time
		detail   string
	}{
		"a day away, just pulled":        {45, ago(24 * time.Hour), ago(0), ""},
		"nearly full, just pulled":       {95, ago(24 * time.Hour), ago(0), ""},
		"nearly full":                    {85, ago(24 * time.Hour), nil, "85% full"},
		"nearly full since the pull":     {85, ago(time.Hour), ago(2 * time.Hour), "85% full"},
		"large":                          {75, ago(24 * time.Hour), nil, ""},
		"live":                           {1, ago(10 * time.Second), ago(5 * time.Hour), ""},
		"pulled, then pulling stopped":   {5, ago(5 * time.Hour), ago(5 * time.Hour), ""},
		"collected long ago, still here": {5, ago(9 * time.Hour), ago(5 * time.Hour), "confirmations aren't reaching it"},
	} {
		t.Run(name, func(t *testing.T) {
			h := selfReporting(func(a *protocol.AgentHealth) {
				a.BacklogBytes, a.OldestAt = a.BacklogLimitBytes/100*tc.pct, tc.oldest
			})
			f := Facts{Now: now, Hosts: []Host{h}}
			if tc.caughtUp != nil {
				f.Pulls = []query.Pull{{Target: "web", HostID: h.Status.Host.ID, Live: true, Started: *tc.caughtUp, Updated: now, CaughtUp: tc.caughtUp}}
			}
			kind := KindBacklog
			if tc.detail == "" {
				kind = ""
			}
			expect(t, Check(f), kind, grade.Warn, tc.detail)
		})
	}
}
