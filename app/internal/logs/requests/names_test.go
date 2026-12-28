package requests

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"j-mon/internal/logs/logline"
)

func TestNamed(t *testing.T) {
	h, commands := stubHost(t, []line{{src: "shop-web-1", msg: request("/a", 1)}, {src: "caddy"}})
	web := Service{Name: "web", Aliases: []string{"shop-web-1"}}
	known := []Service{web, {Name: "quiet"}}
	ctx := context.Background()

	for name, want := range map[string]Service{
		"web":         web,
		"web.service": web,
		"shop-web-1":  {Name: "shop-web-1"},
		"quiet":       {Name: "quiet"},
		"caddy":       {Name: "caddy"},
	} {
		if got, err := h.Named(ctx, known, []string{name}); err != nil || !reflect.DeepEqual(got, []Service{want}) {
			t.Errorf("%s: %+v, %v", name, got, err)
		}
	}
	if got := commands(); len(got) != 1 {
		t.Errorf("looked for names that are known: %q", got)
	}

	_, err := h.Named(ctx, known, []string{"web", "wbe"})
	if err == nil || !strings.Contains(err.Error(), `"wbe" has logged anything; there is caddy, quiet, web`) {
		t.Errorf("unknown name: %v", err)
	}

	var filedUnder string
	s := NewScanner("", nil)
	s.Found = func(r Request, _ *logline.Entry) { filedUnder = r.Service }
	if err := h.ReadNamed(ctx, []Service{web}, "-1h", s); err != nil || filedUnder != "web" {
		t.Errorf("filed under %q, %v", filedUnder, err)
	}
}
