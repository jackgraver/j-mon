package storage

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"j-mon/internal/protocol"
	"j-mon/internal/query"
)

func TestDatabaseFromBeforeTargetsGainsThemAndKeepsItsHistory(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "j-mon.db")
	at := time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC)

	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	core, err := schemaFiles.ReadFile("sql/schema/core.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(string(core) + `
		PRAGMA user_version = 4;
		INSERT INTO hosts (id, first_seen_ms, last_seen_ms) VALUES ('web-01', 1794657600000, 1794657600000);
		INSERT INTO samples (host_id, at_ms, received_ms, load1) VALUES ('web-01', 1794657600000, 1794657600000, 1.5);`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	store, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	host, err := store.Host(ctx, "web-01", 10)
	if err != nil || len(host.Samples) != 1 || host.Samples[0].Load1 != 1.5 {
		t.Fatalf("history after opening: %+v, %v", host, err)
	}
	if err := errors.Join(store.SetTargets(ctx, []string{"web"}), store.PullSucceeded(ctx, "web", "web-01", 7, at)); err != nil {
		t.Fatal(err)
	}
	if got, err := store.Targets(ctx); err != nil || len(got) != 1 || got[0].HostID != "web-01" {
		t.Fatalf("targets = %+v, %v", got, err)
	}
}

func TestTargetLifecycle(t *testing.T) {
	ctx := context.Background()
	store, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	at := time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC)

	get := func() query.TargetStatus {
		t.Helper()
		all, err := store.Targets(ctx)
		if err != nil || len(all) != 1 {
			t.Fatalf("targets = %+v, %v", all, err)
		}
		return all[0]
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}

	must(store.SetTargets(ctx, []string{"a", "b"}))
	must(store.SetTargets(ctx, []string{"a"}))
	if got := get(); got.LastAttempt != nil || got.LastSuccess != nil || got.State(at) != query.TargetPending {
		t.Errorf("new target = %+v", got)
	}

	must(store.PullStarted(ctx, "a", at))
	must(store.PullFailed(ctx, "a", "refused", at))
	must(store.PullFailed(ctx, "a", "refused", at))
	if got := get(); got.Failures != 2 || got.LastError != "refused" || got.State(at) != query.TargetFailing {
		t.Errorf("after failing = %+v", got)
	}

	must(store.PullSucceeded(ctx, "a", "web-01", 9, at))
	must(store.SetTargets(ctx, []string{"a"})) // a restart
	got := get()
	if got.Failures != 0 || got.LastError != "refused" || got.State(at) != query.TargetLive {
		t.Errorf("after recovering = %+v", got)
	}
	if s := got.State(at.Add(time.Hour)); s != query.TargetStopped {
		t.Errorf("an hour of nothing = %s, want stopped", s)
	}

	_, err = store.SaveReport(ctx, &protocol.Report{Host: protocol.Host{ID: "web-01"}, Samples: []protocol.Sample{{At: at}}}, at)
	must(err)
	if cursor, newest, err := store.PullPosition(ctx, "a", "web-01"); err != nil || cursor != 9 || !newest.Equal(at) {
		t.Errorf("position = %d, %s, %v", cursor, newest, err)
	}
	// Another host answering at the same target has its own numbering.
	if cursor, newest, err := store.PullPosition(ctx, "a", "web-02"); err != nil || cursor != 0 || !newest.IsZero() {
		t.Errorf("position for a new host = %d, %s, %v", cursor, newest, err)
	}
}
