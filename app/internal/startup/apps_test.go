package startup

import (
	"testing"
	"time"

	jcli "github.com/jackgraver/j-cli"
)

func TestWindow(t *testing.T) {
	if o := parse[appOpts](t, nil, "apps"); time.Duration(o.Window) != DefaultWindow {
		t.Errorf("default window = %s", &o.Window)
	}
	o := parse[metricOpts](t, nil, "metric", "orders", "-window", "24h", "-app", "checkout")
	if time.Duration(o.Window) != 24*time.Hour || o.App != "checkout" {
		t.Errorf("metric = %+v", o)
	}
	for _, bad := range []string{"0", "-1h", "soon"} {
		app, _, _ := testApp(t, nil)
		if code := app.Run([]string{"apps", "-window", bad}); code != jcli.ExitUsage {
			t.Errorf("-window %s: exit %d", bad, code)
		}
	}
}
