package mute

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"j-mon/internal/grade"
	"j-mon/internal/problems"
)

var now = time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)

func setup(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
}

func report(id string, severity grade.Level) *problems.Report {
	return &problems.Report{Problems: []problems.Problem{{ID: id, Severity: severity, Host: "web"}}}
}

func TestFilter(t *testing.T) {
	const id = "disk-bytes/web/%2F"
	for _, tc := range []struct {
		name      string
		muted, is grade.Level
		until, at time.Time
		id        string
		want      bool
	}{
		{"warning", grade.Warn, grade.Warn, now.Add(time.Hour), now, id, true},
		{"turned critical", grade.Warn, grade.Crit, now.Add(time.Hour), now, id, false},
		{"critical", grade.Crit, grade.Crit, now.Add(time.Hour), now, id, true},
		{"eased", grade.Crit, grade.Warn, now.Add(time.Hour), now, id, true},
		{"ended", grade.Warn, grade.Warn, now.Add(time.Hour), now.Add(time.Hour), id, false},
		{"forever", grade.Warn, grade.Warn, time.Time{}, now.AddDate(5, 0, 0), id, true},
		{"another problem", grade.Warn, grade.Warn, now.Add(time.Hour), now, "disk-bytes/web/%2Fdata", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setup(t)
			if err := SaveShown(report(id, tc.muted), now); err != nil {
				t.Fatal(err)
			}
			if _, err := Add(now, tc.until, problems.ShortID(id)); err != nil {
				t.Fatal(err)
			}
			mutes, err := Load(tc.at)
			if err != nil {
				t.Fatal(err)
			}
			r := report(tc.id, tc.is)
			mutes.Filter(r)
			if got := len(r.Muted) == 1; got != tc.want || len(r.Muted)+len(r.Problems) != 1 {
				t.Errorf("muted %v, want %v: %+v", got, tc.want, r)
			}
		})
	}
}

func TestBurstsCanBeMuted(t *testing.T) {
	setup(t)
	const id = "error-burst/web/caddy"
	r := &problems.Report{Bursts: []problems.Problem{{ID: id, Severity: grade.Warn, Host: "web"}}}
	if err := SaveShown(r, now); err != nil {
		t.Fatal(err)
	}
	mutes, err := Add(now, time.Time{}, problems.ShortID(id))
	if err != nil {
		t.Fatal(err)
	}
	if mutes.Filter(r); len(r.Bursts) != 0 || len(r.Muted) != 1 {
		t.Errorf("got %+v", r)
	}
}

// Muting what has escalated has to cover it at its new severity.
func TestMutingAgainReplaces(t *testing.T) {
	setup(t)
	for _, severity := range []grade.Level{grade.Warn, grade.Crit} {
		if err := SaveShown(report("cpu/web/", severity), now); err != nil {
			t.Fatal(err)
		}
		if _, err := Add(now, time.Time{}, "cpu/web/", "cpu/web/"); err != nil {
			t.Fatal(err)
		}
	}
	if mutes, err := Load(now); err != nil || len(mutes) != 1 || !mutes["cpu/web/"].Critical {
		t.Errorf("got %+v, %v", mutes, err)
	}
}

func TestFindingByID(t *testing.T) {
	setup(t)
	if _, err := Add(now, time.Time{}, "3fa9c"); err == nil {
		t.Error("muted what was never shown")
	}
	if err := SaveShown(report("cpu/web/", grade.Warn), now); err != nil {
		t.Fatal(err)
	}
	// A later run that did not look for it leaves it known.
	if err := SaveShown(report("swap/web/", grade.Warn), now); err != nil {
		t.Fatal(err)
	}
	if _, err := Add(now, time.Time{}, "cpu/web/", "nope"); err == nil {
		t.Error("no error for an unknown ID")
	}
	if mutes, _ := Load(now); len(mutes) != 0 {
		t.Errorf("a failed mute left %+v", mutes)
	}
	if _, err := Add(now, time.Time{}, "cpu/web/"); err != nil {
		t.Error(err)
	}
	if err := Remove(now, "swap/web/"); err == nil {
		t.Error("unmuted what was not muted")
	}
	if err := Remove(now, problems.ShortID("cpu/web/")); err != nil {
		t.Error(err)
	}
	if mutes, _ := Load(now); len(mutes) != 0 {
		t.Errorf("still muted: %+v", mutes)
	}
}

func TestAmbiguousShortID(t *testing.T) {
	saved := savedProblems{}
	byShort := map[string]string{}
	for i := 0; ; i++ {
		id := fmt.Sprintf("cpu/web-%d/", i)
		saved[id] = SavedProblem{ID: id}
		short := problems.ShortID(id)
		other, taken := byShort[short]
		byShort[short] = id
		if !taken {
			continue
		}
		if _, err := saved.findAll([]string{short}, ""); err == nil || !strings.Contains(err.Error(), other) {
			t.Errorf("want an error naming %s, got %v", other, err)
		}
		if found, err := saved.findAll([]string{other}, ""); err != nil || found[0].ID != other {
			t.Errorf("full ID: got %v, %v", found, err)
		}
		return
	}
}

func TestSoonestToEnd(t *testing.T) {
	mutes := Mutes{}
	for id, until := range map[string]time.Time{"c": {}, "b": now.Add(time.Hour), "a": now.Add(2 * time.Hour)} {
		mutes[id] = Mute{SavedProblem: SavedProblem{ID: id}, Until: until}
	}
	order := ""
	for _, m := range mutes.SoonestToEnd() {
		order += m.ID
	}
	if order != "bac" {
		t.Errorf("got %s", order)
	}
}

func TestDamagedFiles(t *testing.T) {
	setup(t)
	for _, path := range []func() (string, error){mutesPath, recentlyShownPath} {
		file, err := path()
		if err != nil {
			t.Fatal(err)
		}
		os.MkdirAll(filepath.Dir(file), 0o755)
		os.WriteFile(file, []byte("{"), 0o644)
	}
	if _, err := Load(now); err == nil {
		t.Error("read a damaged file of mutes as none")
	}
	if err := SaveShown(report("cpu/web/", grade.Warn), now); err != nil {
		t.Errorf("a damaged cache was not replaced: %v", err)
	}
}
