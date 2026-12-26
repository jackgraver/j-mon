package protocol

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestDecodesAgentServices(t *testing.T) {
	at := func(ms int64) *time.Time { return ptr(time.UnixMilli(ms).UTC()) }
	want := []Service{
		{
			Kind: KindContainer, ID: strings.Repeat("67b9730434e8", 6)[:64],
			Name: "backend", Container: "shop-backend-1", Project: "shop",
			State: StateRunning, StartedAt: at(1_794_700_000_412),
			Restarts: ptr(uint64(2)), OOMKills: ptr(uint64(1)), CPUSecs: ptr(12.5),
			MemBytes: ptr(uint64(48 << 20)), MemLimitBytes: ptr(uint64(256 << 20)),
		},
		{
			// Restarts need D-Bus: nil, not zero.
			Kind: KindSystemd, ID: "caddy.service", Name: "caddy",
			State: StateRunning, StartedAt: at(1_794_689_835_738),
			OOMKills: ptr(uint64(0)), CPUSecs: ptr(19.806472), MemBytes: ptr(uint64(15_953_920)),
		},
		{
			Kind: KindContainer, ID: strings.Repeat("c51fb5c706f1", 6)[:64],
			Name: "worker", Container: "worker",
			State: StateExited, StartedAt: at(1_794_700_000_000), FinishedAt: at(1_794_703_600_250),
			ExitCode: ptr(137), StoppedByUser: true, Restarts: ptr(uint64(0)),
		},
	}
	got := decodeGolden(t).Samples[0].Services
	if !reflect.DeepEqual(got, want) {
		t.Errorf("services =\n%s\nwant\n%s", dump(got), dump(want))
	}
}

func dump(services []Service) string {
	raw, err := MarshalJSON(Encode(&Report{Host: Host{ID: "x"}, Samples: []Sample{{Services: services}}}))
	if err != nil {
		return err.Error()
	}
	return string(raw)
}

func TestNoServicesIsNotUnknownServices(t *testing.T) {
	for _, services := range [][]Service{nil, {}} {
		r := Report{Host: Host{ID: "a"}, Samples: []Sample{{At: time.UnixMilli(1000).UTC(), UptimeSecs: 1, Services: services}}}
		got, _ := Decode(Encode(&r))
		if (got[0].Samples[0].Services == nil) != (services == nil) {
			t.Errorf("%#v decoded as %#v", services, got[0].Samples[0].Services)
		}
	}
}

// Another exporter may run in a container and describe the host from there.
func TestHostMetricsFromAContainerAreTheHosts(t *testing.T) {
	r := decodeGolden(t)
	r.Samples[0].Services, r.Samples[0].Processes = nil, nil
	r.Samples[0].ElapsedSecs = 0
	req := Encode(&r)
	res := req.ResourceMetrics[0].Resource
	res.Attributes = append(res.Attributes, strAttr(AttrContainerID, "abc"))
	got, _ := Decode(req)
	if !reflect.DeepEqual(got[0], r) {
		t.Errorf("got %+v\nwant %+v", got[0], r)
	}
}

func TestServiceValidation(t *testing.T) {
	ok := Service{Kind: KindSystemd, ID: "caddy.service", Name: "caddy"}
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*Service){
		"kind":    func(s *Service) { s.Kind = "vm" },
		"id":      func(s *Service) { s.ID = "" },
		"name":    func(s *Service) { s.Name = "" },
		"escape":  func(s *Service) { s.Project = "\x1b[2J" },
		"length":  func(s *Service) { s.Container = strings.Repeat("x", MaxServiceNameLen+1) },
		"counter": func(s *Service) { s.CPUSecs = ptr(-1.0) },
	} {
		s := ok
		change(&s)
		if s.Validate() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
