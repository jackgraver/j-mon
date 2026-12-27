package query

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"
)

type fakeSource struct{ Source }

func services(names ...string) (out []Service) {
	for _, n := range names {
		out = append(out, Service{ServiceIdentity: ServiceIdentity{Name: n}})
	}
	return out
}

func (fakeSource) Host(context.Context, string, int) (*HostStatus, error) {
	return &HostStatus{Services: &ServiceList{Services: services("backend", "do-agent"), Gone: services("droplet-agent", "caddy")}}, nil
}

func (f fakeSource) Overview(ctx context.Context, n int) ([]HostStatus, error) {
	h, _ := f.Host(ctx, "", n)
	return []HostStatus{*h, {}}, nil
}

func (fakeSource) ServiceHistory(context.Context, string, ServiceFilter) ([]ServiceSeries, error) {
	return []ServiceSeries{{ServiceIdentity: ServiceIdentity{Name: "backend"}}, {ServiceIdentity: ServiceIdentity{Name: "do-agent"}}}, nil
}

func TestHideServices(t *testing.T) {
	ctx := context.Background()
	src := HideServices(fakeSource{}, func(name string) bool { return strings.HasSuffix(name, "-agent") })
	check := func(what string, l *ServiceList) {
		t.Helper()
		if len(l.Services) != 1 || l.Services[0].Name != "backend" || len(l.Gone) != 1 || l.Gone[0].Name != "caddy" {
			t.Errorf("%s kept %+v and %+v", what, l.Services, l.Gone)
		}
		if !slices.Equal(l.Hidden, []string{"do-agent", "droplet-agent"}) {
			t.Errorf("%s: Hidden = %v", what, l.Hidden)
		}
	}
	host, _ := src.Host(ctx, "", 1)
	check("Host", host.Services)
	hosts, _ := src.Overview(ctx, 1)
	check("Overview", hosts[0].Services)
	if series, _ := src.ServiceHistory(ctx, "", ServiceFilter{}); len(series) != 1 || series[0].Name != "backend" {
		t.Errorf("history = %+v", series)
	}
}

func TestDropsNeedARateThatLasts(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		name  string
		drops []uint64 // newest first, one sample every 2s
		want  bool
	}{
		{"a card that always drops a little", []uint64{1, 2, 1, 1, 2}, false},
		{"one burst", []uint64{0, 500, 0, 0, 0}, false},
		{"sustained", []uint64{40, 40, 40, 40, 40}, true},
	} {
		h := HostStatus{}
		for i, d := range append(tc.drops, 0) {
			h.Samples = append(h.Samples, Snapshot{At: now.Add(-time.Duration(i) * 2 * time.Second),
				Net: []Iface{{Name: "eth0", Rates: i < len(tc.drops), RxPacketsPerSec: 100, DroppedDelta: d}}})
		}
		if got := h.NetTallies(time.Minute)["eth0"].Dropping(); got != tc.want {
			t.Errorf("%s: Dropping = %v, want %v", tc.name, got, tc.want)
		}
	}
}
