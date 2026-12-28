package mute

import (
	"os"
	"path/filepath"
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

func TestMuteCovers(t *testing.T) {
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
			if err := Remember(report(id, tc.muted), now); err != nil {
				t.Fatal(err)
			}
			if _, err := Add(now, tc.until, problems.Handle(id)); err != nil {
				t.Fatal(err)
			}
			mutes, err := Load(tc.at)
			if err != nil {
				t.Fatal(err)
			}
			r := report(tc.id, tc.is)
			Apply(r, mutes)
			if got := len(r.Muted) == 1; got != tc.want || len(r.Muted)+len(r.Problems) != 1 {
				t.Errorf("muted %v, want %v: %+v", got, tc.want, r)
			}
		})
	}
}

// Muting what has escalated has to cover it at its new severity.
func TestMutingAgainReplaces(t *testing.T) {
	setup(t)
	for _, severity := range []grade.Level{grade.Warn, grade.Crit} {
		if err := Remember(report("cpu/web/", severity), now); err != nil {
			t.Fatal(err)
		}
		if _, err := Add(now, time.Time{}, "cpu/web/", "cpu/web/"); err != nil {
			t.Fatal(err)
		}
	}
	if mutes, err := Load(now); err != nil || len(mutes) != 1 || !mutes[0].Critical {
		t.Errorf("got %+v, %v", mutes, err)
	}
}

func TestNames(t *testing.T) {
	setup(t)
	if _, err := Add(now, time.Time{}, "3fa9c"); err == nil {
		t.Error("muted what was never shown")
	}
	if err := Remember(report("cpu/web/", grade.Warn), now); err != nil {
		t.Fatal(err)
	}
	// A later run that did not look for it leaves it known.
	if err := Remember(report("swap/web/", grade.Warn), now); err != nil {
		t.Fatal(err)
	}
	if _, err := Add(now, time.Time{}, "cpu/web/", "nope"); err == nil {
		t.Error("no error for an unknown name")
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
	if err := Remove(now, problems.Handle("cpu/web/")); err != nil {
		t.Error(err)
	}
	if mutes, _ := Load(now); len(mutes) != 0 {
		t.Errorf("still muted: %+v", mutes)
	}
}

func TestAmbiguousHandle(t *testing.T) {
	a := Shown{ID: "cpu/web/"}
	b := a
	if _, err := find([]Shown{a, b}, a.Handle()); err == nil {
		t.Error("picked one of two")
	}
}

func TestDamagedFiles(t *testing.T) {
	setup(t)
	for _, path := range []func() (string, error){Path, shownPath} {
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
	if err := Remember(report("cpu/web/", grade.Warn), now); err != nil {
		t.Errorf("a damaged cache was not replaced: %v", err)
	}
}
