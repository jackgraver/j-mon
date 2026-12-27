package storage

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	"j-mon/internal/protocol"
)

func backlogSeq(t *testing.T, s *Store, backlog string) uint64 {
	t.Helper()
	p, err := s.BacklogPosition(context.Background(), backlog)
	if err != nil {
		t.Fatal(err)
	}
	if p == nil {
		return 0
	}
	return p.Seq
}

func TestABacklogPositionIsSavedWithItsSamplesOrNotAtAll(t *testing.T) {
	ctx := context.Background()
	s := testStore(t)
	r := report("web-01", 0, 1)
	r.Position = &protocol.BacklogPosition{Backlog: "b", Seq: 7, AtMs: 70}
	if _, err := s.SaveReport(ctx, r, base); err != nil {
		t.Fatal(err)
	}
	if got := backlogSeq(t, s, "b"); got != 7 {
		t.Fatalf("seq = %d", got)
	}
	if got := backlogSeq(t, s, "other"); got != 0 {
		t.Fatalf("another backlog's seq = %d", got)
	}

	if _, err := s.db.Exec(`CREATE TRIGGER fail BEFORE INSERT ON backlog_positions WHEN NEW.seq = 9 BEGIN SELECT RAISE(ABORT, 'no'); END`); err != nil {
		t.Fatal(err)
	}
	r = report("web-01", 2, 1)
	r.Position = &protocol.BacklogPosition{Backlog: "b", Seq: 9}
	if _, err := s.SaveReport(ctx, r, base); err == nil {
		t.Fatal("saved")
	}
	h, err := s.Host(ctx, "web-01", 10)
	if err != nil || backlogSeq(t, s, "b") != 7 {
		t.Fatalf("seq = %d, %v", backlogSeq(t, s, "b"), err)
	}
	for _, smp := range h.Samples {
		if smp.At.Equal(r.Samples[0].At) {
			t.Fatal("the sample was kept without its position")
		}
	}

	// Numbers start over on a server restored from a snapshot.
	if err := s.SaveBacklogPosition(ctx, &protocol.BacklogPosition{Backlog: "b", Seq: 3}, base); err != nil || backlogSeq(t, s, "b") != 3 {
		t.Fatalf("seq = %d, %v", backlogSeq(t, s, "b"), err)
	}
}

func TestOldDatabaseGainsBacklogPositions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "j-mon.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	save(t, s, report("web-01", 0, 1))
	s.Close()
	conn, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(`DROP TABLE backlog_positions`); err != nil {
		t.Fatal(err)
	}
	conn.Close()

	if s, err = Open(path); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if h, err := s.Host(context.Background(), "web-01", 10); err != nil || len(h.Samples) == 0 {
		t.Fatalf("history after upgrade: %+v, %v", h, err)
	}
	if got := backlogSeq(t, s, "b"); got != 0 {
		t.Fatalf("seq = %d", got)
	}
}
