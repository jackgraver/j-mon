package cli

import (
	"context"
	"strings"
	"testing"
	"time"

	"j-mon/internal/problems"
	"j-mon/internal/protocol"
	"j-mon/internal/pull"
	"j-mon/internal/query"
)

func TestLogsAreReadFromWhereAOneShotPullFoundTheHost(t *testing.T) {
	store := openStore(t)
	ctx, now := context.Background(), time.Now()
	r := &protocol.Report{Host: protocol.Host{ID: "web-01"}, Samples: []protocol.Sample{{At: now}}}
	if _, err := store.SaveReport(ctx, r, now); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveHostTarget(ctx, "web-01", "jack@web", now); err != nil {
		t.Fatal(err)
	}
	targets, err := store.Targets(ctx)
	if err != nil {
		t.Fatal(err)
	}
	h, err := store.Host(ctx, "web-01", 1)
	if err != nil {
		t.Fatal(err)
	}
	if got, known := sshTarget(h, now, targets); !known || got != "jack@web" {
		t.Errorf("target = %q, known %v; want jack@web", got, known)
	}
}

func TestSSHTargetPrefersALiveTarget(t *testing.T) {
	now := time.Now()
	h := &query.HostStatus{Host: protocol.Host{ID: "web-01"}, PulledFrom: "last"}
	failing := query.TargetStatus{Target: "failing", HostID: "web-01", LastErrorAt: &now, Failures: 3}
	live := query.TargetStatus{Target: "live", HostID: "web-01", LastSuccess: &now}
	other := query.TargetStatus{Target: "other", HostID: "db-01", LastSuccess: &now}
	for _, tc := range []struct {
		targets []query.TargetStatus
		want    string
	}{
		{[]query.TargetStatus{failing, live, other}, "live"},
		{[]query.TargetStatus{failing, other}, "failing"},
		{[]query.TargetStatus{other}, "last"},
	} {
		if got, known := sshTarget(h, now, tc.targets); !known || got != tc.want {
			t.Errorf("target = %q, known %v; want %q", got, known, tc.want)
		}
	}

	h.PulledFrom = ""
	if got, known := sshTarget(h, now, []query.TargetStatus{other}); known {
		t.Errorf("target = %q for a host that was never pulled", got)
	}
}

func TestARemoteCollectorsOwnLogsAreNotReadHere(t *testing.T) {
	now := time.Now()
	h := problems.Host{Status: query.HostStatus{
		Host: protocol.Host{ID: "web-01"}, PulledFrom: pull.Local, Samples: []query.Snapshot{{At: now}},
	}}
	r := ProblemReader{Source: &fakeSource{}, Logs: true, Remote: true}
	if err := r.readHost(context.Background(), &h, now, nil, nil); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(h.LogsUnread, "the collector runs on") {
		t.Errorf("LogsUnread = %q", h.LogsUnread)
	}
}
