package api_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"j-mon/internal/client"
	"j-mon/internal/protocol"
	"j-mon/internal/query"
	"j-mon/internal/storage"
)

var servicesFrom = time.Date(2026, 11, 14, 13, 0, 0, 0, time.UTC)

// seedServices adds three samples to web-01 whose services have a value,
// and an unknown, in every field a reader might lose.
func seedServices(t *testing.T, store *storage.Store) {
	t.Helper()
	r := protocol.Report{Host: protocol.Host{ID: "web-01"}}
	for i := range 3 {
		started, cpu, n, code := servicesFrom, float64(i), uint64(i), 137
		services := []protocol.Service{
			{
				Kind: protocol.KindContainer, ID: "abc", Name: "backend", Container: "shop backend/1&x=y", Project: "shop",
				State: protocol.StateRestarting, StartedAt: &started, FinishedAt: &started, ExitCode: &code,
				Restarts: &n, OOMKills: &n, CPUSecs: &cpu, MemBytes: &n, MemLimitBytes: &n,
			},
			{Kind: protocol.KindContainer, ID: "def", Name: "def"},
		}
		if i == 0 {
			long := servicesFrom.Add(-2 * query.LongRunning)
			services = append(services, protocol.Service{Kind: protocol.KindSystemd, ID: "caddy.service", Name: "caddy", State: protocol.StateRunning, StartedAt: &long})
		}
		r.Samples = append(r.Samples, protocol.Sample{At: servicesFrom.Add(time.Duration(i) * 10 * time.Second), Services: services})
	}
	if _, err := store.SaveReport(context.Background(), &r, servicesFrom); err != nil {
		t.Fatal(err)
	}
	h, err := store.Host(context.Background(), "web-01", 10)
	if err != nil {
		t.Fatal(err)
	}
	if l := h.Services; len(l.Services) != 2 || len(l.Gone) != 1 || len(l.RecentRestarts) != 1 {
		t.Fatalf("seed does not cover ServiceList: %+v", l)
	}
}

func TestServicesEndpoint(t *testing.T) {
	srv, store := newServer(t, testToken)
	seedServices(t, store)

	if code, _ := get(t, srv, "", "/v1/hosts/web-01/services"); code != http.StatusUnauthorized {
		t.Errorf("without a token: %d", code)
	}
	if code, body := get(t, srv, testToken, "/v1/hosts/web-01/services?name=nothing"); code != http.StatusOK || strings.TrimSpace(body) != `{"services":[]}` {
		t.Errorf("no match: %d %s", code, body)
	}
	for _, q := range []string{"from=yesterday", "to=1", "limit=many"} {
		if code, _ := get(t, srv, testToken, "/v1/hosts/web-01/services?"+q); code != http.StatusBadRequest {
			t.Errorf("%s: %d, want 400", q, code)
		}
	}

	remote, err := client.New(srv.URL, testToken)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := remote.ServiceHistory(context.Background(), "nope", query.ServiceFilter{}); !errors.Is(err, query.ErrNoHost) {
		t.Errorf("unknown host: %v", err)
	}
}
