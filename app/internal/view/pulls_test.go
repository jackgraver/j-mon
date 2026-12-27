package view

import (
	"strings"
	"testing"
	"time"

	"j-mon/internal/query"
)

func TestPulls(t *testing.T) {
	o := testOptions()
	at := func(ago time.Duration) *time.Time { v := o.Now.Add(-ago); return &v }
	pulls := []query.Pull{
		{ID: "id-live", Target: "jack@web", HostID: "web-01", Live: true, Started: *at(time.Hour), Updated: *at(10 * time.Second), CaughtUp: at(time.Hour)},
		{ID: "id-lost", Target: "jack@web", Live: true, Started: *at(5 * time.Hour), Updated: *at(4 * time.Hour), CaughtUp: at(5 * time.Hour)},
		{ID: "id-new", Target: "jack@db", Started: *at(2 * time.Second), Updated: *at(2 * time.Second)},
		{ID: "id-done", Target: "local", Started: *at(20 * time.Minute), Updated: *at(0), Ended: at(20*time.Minute - 529*time.Second),
			Result: query.PullOK, Accepted: 42066, ReceivedBytes: 690 << 20, WaitMs: 61000, SaveMs: 400000, AgentVersion: "0.1.0"},
		{ID: "id-fail", Target: "local", Started: *at(time.Hour), Updated: *at(time.Hour), Ended: at(time.Hour), Result: query.PullFailed, Error: "no\x1b[31m route"},
	}
	out := render(t, func(b *strings.Builder) error { return Pulls(b, pulls, o) })
	for id, wants := range map[string][]string{
		"id-live": {"web-01 (jack@web)", "live", "connected", "1h"},
		"id-lost": {"unfinished", "1h"},
		"id-new":  {"on-demand", "receiving", "2s"},
		"id-done": {"ok", "42066", "690M", "8m49s", "61s", "6m40s", "0.1.0"},
		"id-fail": {"failed", "no[31m route"},
	} {
		line := ""
		for _, l := range strings.Split(out, "\n") {
			if strings.Contains(l, id) {
				line = l
			}
		}
		shows(t, line, wants...)
	}
	shows(t, render(t, func(b *strings.Builder) error { return Pulls(b, nil, o) }), "no pulls recorded")
}
