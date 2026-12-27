package storage

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"j-mon/internal/query"
)

func TestDatabaseFromBeforePullsGainsThemAndKeepsItsHistory(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "j-mon.db")
	store, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetTargets(ctx, []string{"web"}); err != nil {
		t.Fatal(err)
	}
	store.Close()
	old, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := old.Exec(`DROP TABLE pulls`); err != nil {
		t.Fatal(err)
	}
	old.Close()

	store, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if targets, err := store.Targets(ctx); err != nil || len(targets) != 1 {
		t.Errorf("targets = %+v, %v", targets, err)
	}
	if err := store.SavePull(ctx, query.Pull{ID: "a", Target: "web", Started: base, Updated: base}); err != nil {
		t.Error(err)
	}
}

func TestPullsAreUpdatedFilteredAndPruned(t *testing.T) {
	ctx := context.Background()
	store, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	days := func(n int) time.Time { return base.AddDate(0, 0, n) }
	ended := days(1)
	if err := errors.Join(
		store.SavePull(ctx, query.Pull{ID: "old", Target: "jack@web", Started: days(0), Updated: days(0)}),
		store.SavePull(ctx, query.Pull{ID: "long", Target: "jack@web", Live: true, Started: days(0), Updated: days(0)}),
		store.SavePull(ctx, query.Pull{ID: "db", Target: "jack@db", HostID: "db-01", Started: days(8), Updated: days(8)}),
		store.SavePull(ctx, query.Pull{ID: "long", Target: "jack@web", HostID: "web-01", Live: true, Started: days(0), Updated: days(9), Accepted: 7}),
		store.SavePull(ctx, query.Pull{ID: "old", Target: "jack@web", Started: days(0), Updated: ended, Ended: &ended, Result: query.PullFailed}),
	); err != nil {
		t.Fatal(err)
	}
	ids := func(server string, limit int) (out string) {
		t.Helper()
		pulls, err := store.Pulls(ctx, query.PullFilter{Server: server, Limit: limit})
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range pulls {
			out += p.ID + " "
		}
		return out
	}
	for _, tc := range []struct {
		server string
		limit  int
		want   string
	}{{"", 10, "db long old "}, {"", 1, "db "}, {"jack@web", 10, "long old "}, {"web-01", 10, "long "}, {"nope", 10, ""}} {
		if got := ids(tc.server, tc.limit); got != tc.want {
			t.Errorf("%q limit %d = %q, want %q", tc.server, tc.limit, got, tc.want)
		}
	}

	if _, err := store.Prune(ctx, days(5)); err != nil {
		t.Fatal(err)
	}
	if got := ids("", 10); got != "db long " {
		t.Errorf("after pruning: %q; a connection still open must stay", got)
	}
}
