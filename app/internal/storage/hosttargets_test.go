package storage

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
)

func pulledFrom(t *testing.T, s *Store, hostID string) string {
	t.Helper()
	h, err := s.Host(context.Background(), hostID, 1)
	if err != nil {
		t.Fatal(err)
	}
	return h.PulledFrom
}

func saveTarget(t *testing.T, s *Store, hostID, target string) {
	t.Helper()
	if err := s.SaveHostTarget(context.Background(), hostID, target, base); err != nil {
		t.Fatal(err)
	}
}

func TestOldDatabaseGainsHostTargets(t *testing.T) {
	path := filepath.Join(t.TempDir(), "j-mon.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	save(t, s, report("web-01", 0, 1))
	s.Close()

	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`DROP TABLE host_targets`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	if s, err = Open(path); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	h, err := s.Host(context.Background(), "web-01", 10)
	if err != nil || len(h.Samples) != 2 {
		t.Fatalf("history after upgrade: %+v, %v", h, err)
	}
	if h.PulledFrom != "" {
		t.Errorf("PulledFrom = %q before any pull", h.PulledFrom)
	}
	saveTarget(t, s, "web-01", "jack@web")
	if got := pulledFrom(t, s, "web-01"); got != "jack@web" {
		t.Errorf("PulledFrom = %q", got)
	}
}

func TestHostTargetFollowsTheLatestPull(t *testing.T) {
	s := testStore(t)
	save(t, s, report("web-01", 0))
	save(t, s, report("web-02", 0))

	saveTarget(t, s, "web-01", "old-alias")
	saveTarget(t, s, "web-01", "web")
	if got := pulledFrom(t, s, "web-01"); got != "web" {
		t.Errorf("after moving target: %q", got)
	}

	saveTarget(t, s, "web-02", "web")
	if got := pulledFrom(t, s, "web-01"); got != "" {
		t.Errorf("web-01 = %q, but another host answers there now", got)
	}
	if got := pulledFrom(t, s, "web-02"); got != "web" {
		t.Errorf("web-02 = %q", got)
	}
}
