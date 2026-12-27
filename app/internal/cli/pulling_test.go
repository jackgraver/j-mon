package cli

import (
	"context"
	"fmt"
	"log/slog"
	"regexp"
	"testing"
	"time"

	"j-mon/internal/progress"
	"j-mon/internal/pull"
)

func TestAPullSaysHowItIsGoing(t *testing.T) {
	store := openStore(t)
	script := fmt.Sprintf(`case $T in
slow) echo '{"hello":{"format":1,"backlog":"b","first":1,"last":4}}'; echo '%s'; sleep 1.5; echo '%s'; cat >/dev/null;;
bad) echo no route >&2; exit 255;;
esac; :`, frame(t, 1, time.Now()), caughtUp)

	var out syncBuffer
	p := progress.Start(&out)
	for _, target := range []string{"slow", "bad"} {
		_, _ = PullEach(context.Background(), store, []string{target}, pull.Options{
			SSH: []string{"sh", "-c", `T=$1; eval "$2"`}, AgentCommand: script,
		}, slog.New(slog.DiscardHandler), p, &out)
	}
	p.End()
	want := regexp.MustCompile(`^slow: connecting, 0s
slow: about 4 samples to fetch, .* received
pulled web-01 from slow: 1 new, 0 already held in \d\.\ds
bad: connecting, 0s
pull bad failed: (?s:.*no route.*)$`)
	if !want.MatchString(out.String()) {
		t.Errorf("said:\n%s", &out)
	}
}

func TestPullingText(t *testing.T) {
	at := time.Date(2026, 12, 27, 11, 32, 0, 0, time.Local)
	for _, tc := range []struct {
		name, want string
		last       pull.Result
	}{
		{"connecting", "web: connecting, 0s", pull.Result{}},
		{"offered", "web: about 20 samples to fetch, 0B received", pull.Result{From: 80, To: 100}},
		{"part way", "web: 5 samples (25%), 0B received, up to Dec 27 11:32",
			pull.Result{From: 80, To: 100, HostID: "web-01", Accepted: 4, Duplicate: 1, Cursor: 85, Newest: at}},
		{"more than offered", "web: 25 samples (100%), 0B received", pull.Result{From: 80, To: 100, Accepted: 25, Cursor: 105}},
		{"plain format", "web: 5 samples, 0B received", pull.Result{HostID: "web-01", Accepted: 5, Cursor: 85}},
		{"nothing new", "web: 0 samples, 0B received", pull.Result{From: 100, To: 100, CaughtUp: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &pulling{target: "web", started: time.Now(), meter: &pull.Meter{}, last: tc.last}
			if got := p.text(); got != tc.want {
				t.Errorf("text = %q, want %q", got, tc.want)
			}
		})
	}
	if got := givingUp(time.Now().Add(-20*time.Second), pull.DefaultStall); got != " (gives up after 2m0s)" {
		t.Errorf("givingUp = %q", got)
	}
	if got := givingUp(time.Now(), pull.DefaultStall); got != "" {
		t.Errorf("givingUp = %q", got)
	}
}
