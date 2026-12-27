package problems

import (
	"strings"
	"testing"
	"time"

	"j-mon/internal/grade"
	"j-mon/internal/query"
)

// pull is an on-demand one that went well, ago before now.
func pull(ago time.Duration, change ...func(*query.Pull)) query.Pull {
	started := now.Add(-ago)
	ended := started.Add(5 * time.Second)
	p := query.Pull{
		Target: "jack@web", HostID: "web-01", Started: started, Updated: ended, CaughtUp: &ended, Ended: &ended,
		Result: query.PullOK, Accepted: 8000, Duplicate: 1, ReceivedBytes: 10 << 20,
	}
	for _, c := range change {
		c(&p)
	}
	return p
}

func failed(why string) func(*query.Pull) {
	return func(p *query.Pull) {
		p.Result, p.Error, p.HostID, p.CaughtUp = query.PullFailed, why, "", nil
		p.Accepted, p.Duplicate, p.ReceivedBytes = 0, 0, 0
	}
}

func lasted(d time.Duration) func(*query.Pull) {
	return func(p *query.Pull) { p.Ended = ptr(p.Started.Add(d)) }
}

func brought(accepted, duplicate int) func(*query.Pull) {
	return func(p *query.Pull) { p.Accepted, p.Duplicate = accepted, duplicate }
}

func received(bytes uint64) func(*query.Pull) {
	return func(p *query.Pull) { p.ReceivedBytes = bytes }
}

func TestPullRules(t *testing.T) {
	const refused = "ssh: connect to host web port 22: Connection refused"
	const day = 24 * time.Hour
	with := func(newest ...query.Pull) []query.Pull {
		for i := range 10 {
			newest = append(newest, pull(time.Duration(i+4)*day))
		}
		return newest
	}
	for name, tc := range map[string]struct {
		pulls    []query.Pull
		severity grade.Level
		detail   string // empty: nothing may be reported
	}{
		"none":    {},
		"healthy": {pulls: with(pull(0), pull(day), pull(2*day))},

		"failed once": {pulls: with(pull(0, failed(refused)))},
		"failed for a few minutes": {pulls: with(pull(0, failed(refused)), pull(2*time.Minute, failed(refused)), pull(4*time.Minute, failed(refused)),
			pull(6*time.Minute, failed(refused)))},
		"failing": {pulls: with(pull(0, failed(refused)), pull(time.Hour, failed(refused)), pull(2*time.Hour, failed("other"))),
			severity: grade.Crit, detail: "the last 3 failed: " + refused},
		"failed until it worked": {pulls: with(pull(0), pull(time.Hour, failed(refused)), pull(2*time.Hour, failed(refused)), pull(3*time.Hour, failed(refused)))},
		"this computer offline": {pulls: with(pull(0, failed(refused)), pull(time.Hour, failed("ssh: Could not resolve hostname web: Name or service not known")),
			pull(2*time.Hour, failed("connect to host web port 22: Network is unreachable")))},
		"failing long ago": {pulls: []query.Pull{pull(3*day, failed(refused)), pull(4*day, failed(refused)), pull(5*day, failed(refused))}},
		"live connections that drop": {pulls: with(
			pull(0, func(p *query.Pull) { p.Live, p.Result, p.Error = true, query.PullFailed, "connection closed" }),
			pull(time.Hour, func(p *query.Pull) { p.Live, p.Result = true, query.PullFailed }),
			pull(2*time.Hour, func(p *query.Pull) { p.Live, p.Result = true, query.PullFailed }))},
		"interrupted": {pulls: with(pull(0, failed(""), func(p *query.Pull) { p.Result = query.PullInterrupted }),
			pull(time.Hour, failed(refused)), pull(2*time.Hour, failed(refused)))},

		"slow once":        {pulls: with(pull(0, lasted(time.Minute)), pull(day), pull(2*day))},
		"slow":             {pulls: with(pull(0, lasted(time.Minute)), pull(day, lasted(50*time.Second)), pull(2*day, lasted(time.Minute))), severity: grade.Warn, detail: "1 minute, where one of that size took 5 seconds"},
		"slow but few":     {pulls: with(pull(0, lasted(time.Minute)), pull(day, lasted(time.Minute)), pull(2*day, lasted(time.Minute)))[:10]},
		"slow but more":    {pulls: with(pull(0, lasted(time.Minute), brought(90000, 1)), pull(day, lasted(time.Minute), brought(90000, 1)), pull(2*day, lasted(time.Minute), brought(90000, 1)))},
		"slower but quick": {pulls: with(pull(0, lasted(25*time.Second)), pull(day, lasted(25*time.Second)), pull(2*day, lasted(25*time.Second)))},
		"large":            {pulls: with(pull(0, received(200<<20)), pull(day, received(190<<20)), pull(2*day, received(210<<20))), severity: grade.Warn, detail: "200.0 MB, where as many samples took 10.0 MB"},

		"repeats once": {pulls: with(pull(0), pull(day, brought(0, 9000)), pull(2*day))},
		"repeats": {pulls: with(pull(0, brought(100, 8100)), pull(day, brought(100, 8000)), pull(2*day)), severity: grade.Warn,
			detail: "16101 of the last 24301 samples had been sent before"},
		"nothing new since": {pulls: with(pull(0, brought(0, 1)), pull(time.Minute, brought(0, 1)), pull(2*time.Minute, brought(0, 1)))},

		"a bad line": {pulls: with(pull(0, func(p *query.Pull) { p.Rejected = 1 }))},
		"refused samples": {pulls: with(pull(0, func(p *query.Pull) { p.Accepted, p.Rejected, p.Error = 0, 500, "at is required" })), severity: grade.Warn,
			detail: "500 samples in the last one could not be used"},
		"refused samples before": {pulls: with(pull(0), pull(day, func(p *query.Pull) { p.Rejected = 500 }))},
	} {
		t.Run(name, func(t *testing.T) {
			r := Check(Facts{Now: now, Pulls: tc.pulls})
			kind := KindPulls
			if tc.detail == "" {
				kind = ""
			}
			expect(t, r, kind, tc.severity, tc.detail)
			if len(r.Problems) == 1 && r.Problems[0].Host != "web-01" {
				t.Errorf("host = %q", r.Problems[0].Host)
			}
		})
	}
}

func TestFailingPullsAreReportedOnce(t *testing.T) {
	pulls := []query.Pull{pull(0, failed("x")), pull(time.Hour, failed("x")), pull(2*time.Hour, failed("x")), pull(9 * time.Hour)}
	stale := query.TargetStatus{Target: "jack@web", HostID: "web-01", Failures: 3, LastError: "x"}
	r := Check(Facts{Now: now, Pulls: pulls, Targets: []query.TargetStatus{stale}})
	expect(t, r, KindUnreachable, grade.Crit, "3 failed tries")

	// The same host answers under another name.
	other := pull(time.Minute, func(p *query.Pull) { p.Target = "web.example.com" })
	expect(t, Check(Facts{Now: now, Pulls: append(pulls, other)}), "", 0, "")
}

func TestUnreadPullsAreSaidToBe(t *testing.T) {
	r := Check(Facts{Now: now, PullsUnread: "too old"})
	if len(r.Unchecked) != 1 || !strings.Contains(r.Unchecked[0].Why, "too old") {
		t.Errorf("unchecked = %+v", r.Unchecked)
	}
}
