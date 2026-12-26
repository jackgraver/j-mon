package storage

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"j-mon/internal/protocol"
	"j-mon/internal/query"
)

func ptr[T any](v T) *T { return &v }

// container is a running container that started an hour before base.
func container(id, service, name string, cpuSecs float64) protocol.Service {
	return protocol.Service{
		Kind: protocol.KindContainer, ID: id, Name: service, Container: name, Project: "shop",
		State: protocol.StateRunning, StartedAt: ptr(base.Add(-time.Hour)),
		Restarts: ptr(uint64(0)), OOMKills: ptr(uint64(0)), CPUSecs: &cpuSecs, MemBytes: ptr(uint64(1 << 20)),
	}
}

func unit(name string, cpuSecs float64) protocol.Service {
	return protocol.Service{
		Kind: protocol.KindSystemd, ID: name + ".service", Name: name,
		State: protocol.StateRunning, StartedAt: ptr(base.Add(-2 * time.Hour)), CPUSecs: &cpuSecs,
	}
}

// saveServicesAt stores one sample, at the given step, with these services.
func saveServicesAt(t *testing.T, s *Store, step uint64, services ...protocol.Service) {
	t.Helper()
	r := report("web-01", step)
	r.Samples[0].Services = append([]protocol.Service{}, services...)
	save(t, s, r)
}

func list(t *testing.T, s *Store) *query.ServiceList {
	t.Helper()
	h, err := s.Host(context.Background(), "web-01", 30)
	if err != nil {
		t.Fatal(err)
	}
	return h.Services
}

func history(t *testing.T, s *Store, f query.ServiceFilter) []query.ServiceSeries {
	t.Helper()
	got, err := s.ServiceHistory(context.Background(), "web-01", f)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestOldDatabaseGainsServices(t *testing.T) {
	path := filepath.Join(t.TempDir(), "j-mon.db")
	old, err := os.ReadFile("testdata/before-services.sql")
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(string(old)); err != nil {
		t.Fatal(err)
	}
	db.Close()

	s, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close()
	h, err := s.Host(context.Background(), "web-01", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(h.Samples) != 2 || h.Samples[0].CPU.BusyPct != 25 || h.Samples[0].Net[0].RxPerSec != 100 || h.Host.Hostname != "web-01.example.com" {
		t.Errorf("history changed: %+v", h)
	}
	if h.Services != nil {
		t.Errorf("Services = %+v, want nil before the agent has reported any", h.Services)
	}

	saveServicesAt(t, s, 10_000, unit("caddy", 1))
	if got := list(t, s); got == nil || len(got.Services) != 1 {
		t.Errorf("services after upgrade = %+v", got)
	}
}

func TestServiceRatesComeFromTheCounters(t *testing.T) {
	s := testStore(t)
	saveServicesAt(t, s, 0, container("a", "backend", "shop-backend-1", 10), unit("caddy", 5))
	saveServicesAt(t, s, 1, container("a", "backend", "shop-backend-1", 25), unit("caddy", 5))

	got := list(t, s)
	if len(got.Services) != 2 || !got.At.Equal(base.Add(10*time.Second)) {
		t.Fatalf("list = %+v", got)
	}
	backend, caddy := got.Services[0], got.Services[1]
	// 15 CPU seconds in 10: a core and a half.
	if backend.CPUPct == nil || *backend.CPUPct != 150 || *backend.RestartsDelta != 0 {
		t.Errorf("backend = %+v", backend)
	}
	if backend.Key != "container/shop-backend-1" || backend.Name != "backend" || backend.Project != "shop" {
		t.Errorf("identity = %+v", backend.ServiceIdentity)
	}
	if caddy.CPUPct == nil || *caddy.CPUPct != 0 {
		t.Errorf("caddy CPU = %v, want a measured zero", caddy.CPUPct)
	}
	if caddy.Restarts != nil || caddy.RestartsDelta != nil || caddy.MemBytes != nil {
		t.Errorf("unknown became a value: %+v", caddy)
	}
}

func TestACounterResetIsUnknownNotASpike(t *testing.T) {
	again := func(s protocol.Service) protocol.Service {
		s.StartedAt = ptr(base.Add(15 * time.Second))
		return s
	}
	first := container("a", "backend", "shop-backend-1", 10)
	restarted := again(container("a", "backend", "shop-backend-1", 90))
	restarted.Restarts = ptr(uint64(2))
	noStart := container("a", "backend", "shop-backend-1", 3)
	noStart.StartedAt = nil

	for _, tc := range []struct {
		name          string
		next          protocol.Service
		wantRestarted bool
		wantDelta     *uint64
	}{
		// Its counter passed the old value, so only the start time tells.
		{"restarted", restarted, true, ptr(uint64(2))},
		{"recreated", container("b", "backend", "shop-backend-1", 90), false, nil},
		{"went backwards, start unknown", noStart, false, ptr(uint64(0))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := testStore(t)
			saveServicesAt(t, s, 0, first)
			saveServicesAt(t, s, 2, tc.next)

			series := history(t, s, query.ServiceFilter{Key: "container/shop-backend-1"})
			if len(series) != 1 || len(series[0].Readings) != 2 {
				t.Fatalf("history = %+v, want one series across instances", series)
			}
			got := series[0].Readings[0]
			if got.CPUPct != nil {
				t.Errorf("CPUPct = %v, want unknown", *got.CPUPct)
			}
			if got.Restarted != tc.wantRestarted {
				t.Errorf("Restarted = %v", got.Restarted)
			}
			if (got.RestartsDelta == nil) != (tc.wantDelta == nil) || (tc.wantDelta != nil && *got.RestartsDelta != *tc.wantDelta) {
				t.Errorf("RestartsDelta = %v, want %v", got.RestartsDelta, tc.wantDelta)
			}
		})
	}
}

func TestServicesSharingANameStayApart(t *testing.T) {
	s := testStore(t)
	for step := range uint64(2) {
		saveServicesAt(t, s, step,
			container("a", "backend", "shop-backend-1", 10+10*float64(step)),
			container("b", "backend", "blog-backend-1", 10+1*float64(step)))
	}
	got := list(t, s).Services
	if len(got) != 2 || *got[0].CPUPct != 10 || *got[1].CPUPct != 100 {
		t.Fatalf("services = %+v", got)
	}
	if n := len(history(t, s, query.ServiceFilter{Name: "backend"})); n != 2 {
		t.Errorf("by log name: %d series, want both", n)
	}
	if n := len(history(t, s, query.ServiceFilter{Key: got[0].Key})); n != 1 {
		t.Errorf("by key: %d series, want one", n)
	}
}

func TestServiceHistoryBounds(t *testing.T) {
	s := testStore(t)
	for step := range uint64(6) {
		saveServicesAt(t, s, step, unit("caddy", float64(step)))
	}
	at := func(step int) time.Time { return base.Add(time.Duration(step) * 10 * time.Second) }

	got := history(t, s, query.ServiceFilter{From: at(2), To: at(4)})[0].Readings
	if len(got) != 3 || !got[0].At.Equal(at(4)) || !got[2].At.Equal(at(2)) {
		t.Fatalf("window = %+v", got)
	}
	if got[2].CPUPct == nil || *got[2].CPUPct != 10 {
		t.Error("the oldest reading was not diffed against the one before the window")
	}
	got = history(t, s, query.ServiceFilter{Limit: 2})[0].Readings
	if len(got) != 2 || !got[0].At.Equal(at(5)) || got[1].CPUPct == nil {
		t.Errorf("limited = %+v, want the newest two, both with rates", got)
	}
	if n := len(history(t, s, query.ServiceFilter{From: at(9)})); n != 0 {
		t.Errorf("%d series with nothing in the window", n)
	}
	if _, err := s.ServiceHistory(context.Background(), "nope", query.ServiceFilter{}); !errors.Is(err, query.ErrNoHost) {
		t.Errorf("unknown host: %v", err)
	}
}

func TestAVanishedUnitIsGone(t *testing.T) {
	s := testStore(t)
	job := unit("backup", 1)
	job.StartedAt = ptr(base.Add(-time.Minute))
	saveServicesAt(t, s, 0, unit("caddy", 1), job, container("a", "backend", "shop-backend-1", 1))
	saveServicesAt(t, s, 1)

	got := list(t, s)
	if len(got.Services) != 0 {
		t.Errorf("services = %+v", got.Services)
	}
	// Not the short job, nor the removed container.
	if len(got.Gone) != 1 || got.Gone[0].Name != "caddy" || !got.Gone[0].At.Equal(base) {
		t.Errorf("gone = %+v, want caddy", got.Gone)
	}

	saveServicesAt(t, s, uint64(query.GoneFor/(10*time.Second))+2)
	if got := list(t, s); len(got.Gone) != 0 {
		t.Errorf("still gone after GoneFor: %+v", got.Gone)
	}
}

func TestRecentRestartsCoverTheWindow(t *testing.T) {
	s := testStore(t)
	crash := container("a", "backend", "shop-backend-1", 1)
	saveServicesAt(t, s, 0, crash, unit("caddy", 1))
	crash.Restarts, crash.StartedAt = ptr(uint64(3)), ptr(base.Add(5*time.Second))
	caddy := unit("caddy", 1)
	caddy.StartedAt = ptr(base.Add(5 * time.Second))
	saveServicesAt(t, s, 1, crash, caddy)
	saveServicesAt(t, s, 2, crash, caddy)

	got := list(t, s).RecentRestarts
	if got["container/shop-backend-1"] != 3 || got["systemd/caddy.service"] != 1 {
		t.Errorf("RecentRestarts = %v", got)
	}
}

func TestSamplesWithoutServicesDoNotClearThem(t *testing.T) {
	s := testStore(t)
	saveServicesAt(t, s, 0, unit("caddy", 1))
	save(t, s, report("web-01", 1))
	if got := list(t, s); len(got.Services) != 1 || len(got.Gone) != 0 || !got.At.Equal(base) {
		t.Errorf("list = %+v, want the last one, dated", got)
	}
}

func TestADegradedReadingKeepsTheKnownName(t *testing.T) {
	s := testStore(t)
	saveServicesAt(t, s, 0, container("abc", "backend", "shop-backend-1", 1))
	saveServicesAt(t, s, 1, protocol.Service{Kind: protocol.KindContainer, ID: "abc", Name: "abc", CPUSecs: ptr(2.0)})
	got := list(t, s).Services[0]
	if got.Name != "backend" || got.Container != "shop-backend-1" || got.Project != "shop" || got.State != protocol.StateUnknown {
		t.Errorf("service = %+v", got)
	}
}

func TestPruneRemovesServices(t *testing.T) {
	s := testStore(t)
	saveServicesAt(t, s, 0, unit("old", 1), unit("caddy", 1))
	saveServicesAt(t, s, 10, unit("caddy", 2))
	if _, err := s.Prune(context.Background(), base.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if got := history(t, s, query.ServiceFilter{}); len(got) != 1 || got[0].Name != "caddy" || len(got[0].Readings) != 1 {
		t.Errorf("after prune: %+v", got)
	}
	if _, err := s.Prune(context.Background(), base.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got := list(t, s); got != nil {
		t.Errorf("Services = %+v, want unknown once everything has aged out", got)
	}
}

func TestProblem(t *testing.T) {
	ran := func(d time.Duration, code int) query.ServiceReading {
		return query.ServiceReading{State: protocol.StateExited, StartedAt: &base, FinishedAt: ptr(base.Add(d)), ExitCode: &code}
	}
	byHand := ran(5*time.Hour, 137)
	byHand.StoppedByUser = true
	for _, tc := range []struct {
		name string
		r    query.ServiceReading
		want query.ServiceProblem
	}{
		{"running", query.ServiceReading{State: protocol.StateRunning}, query.ServiceOK},
		{"unknown", query.ServiceReading{}, query.ServiceOK},
		{"restarting", query.ServiceReading{State: protocol.StateRestarting}, query.ServiceRestarting},
		{"dead", query.ServiceReading{State: protocol.StateDead}, query.ServiceDown},
		{"migration finished", ran(time.Second, 0), query.ServiceOK},
		{"migration failed", ran(time.Second, 1), query.ServiceDown},
		{"server ended cleanly", ran(5*time.Hour, 0), query.ServiceDown},
		{"docker stop", byHand, query.ServiceOK},
	} {
		if got := tc.r.Problem(); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}
