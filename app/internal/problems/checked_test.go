package problems

import (
	"slices"
	"testing"
	"time"

	"j-mon/internal/logs/requests"
	"j-mon/internal/query"
)

func TestChecked(t *testing.T) {
	const (
		load    = "load: CPU 5%, memory 25%, swap 0% over the last 10 minutes"
		disks   = "disks: fullest is / at 40%, none about to fill up"
		service = "services: all 1 running, no restarts in the last hour"
		network = "network: no errors or dropped packets in the last 15 minutes"
	)
	cases := []struct {
		name   string
		change func(*Host)
		want   []string
	}{
		{"healthy", func(*Host) {}, []string{load, disks, service, network}},
		{"a problem", withSamples(func(_ int, s *query.Snapshot) { s.CPU.BusyPct = 95 }), []string{disks, service, network}},
		{"growth unknown", func(h *Host) { h.Disks = nil }, []string{load, "disks: fullest is / at 40%", service, network}},
		{"restarts unknown", func(h *Host) { h.Services, h.ServicesUnread = nil, "too old" },
			[]string{load, disks, "services: all 1 running", network}},
		{"one deploy", withService(func(i int, r *query.ServiceReading) { r.Restarted = i == 5 }),
			[]string{load, disks, "services: all 1 running, 1 restart in the last hour", network}},
		{"quiet logs", withLogs(time.Hour, 0, 4), []string{load, disks, service, network, "logs: no errors in the last 15 minutes"}},
		{"the usual errors", withLogs(time.Hour, 3, 12),
			[]string{load, disks, service, network, "logs: 3 errors in the last 15 minutes, against 3 in the same time before"}},
		{"unreadable logs", func(h *Host) { h.LogsUnread = "denied" }, []string{load, disks, service, network}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := healthy("web-01")
			tc.change(&h)
			var got []string
			for _, c := range check(h).Checked {
				got = append(got, c.What+": "+c.Result)
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("got  %q\nwant %q", got, tc.want)
			}
		})
	}
}

func TestQuietRoutesAreRoutineOnceOthersWereCompared(t *testing.T) {
	h := healthy("web-01")
	busy, quiet := traffic{"/a", 50, 0, time.Millisecond}, traffic{"/b", 2, 0, time.Millisecond}
	for _, tc := range []struct {
		recent  []traffic
		routine bool
	}{{[]traffic{busy, quiet}, true}, {[]traffic{quiet}, false}} {
		h.Requests = []requests.Periods{{Service: "web", Recent: tallyOf(tc.recent), Earlier: tallyOf([]traffic{busy})}}
		r := check(h)
		said := slices.ContainsFunc(r.Checked, func(c Checked) bool { return c.What == "web routes" })
		if len(r.Unchecked) != 1 || r.Unchecked[0].Routine != tc.routine || said != tc.routine {
			t.Errorf("%v: unchecked %+v, checked %+v", tc.recent, r.Unchecked, r.Checked)
		}
	}
}
