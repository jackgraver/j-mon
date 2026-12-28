package startup

import (
	"context"
	"errors"
	"time"

	jcli "github.com/jackgraver/j-cli"

	"j-mon/internal/cli"
	"j-mon/internal/query"
)

// DefaultWindow is long enough to smooth over OpenTelemetry's default 60s
// exports and short enough to be about now.
const DefaultWindow = time.Hour

const appsDetails = `Apps send their own metrics with OpenTelemetry (OTLP/HTTP) to a running
"j-mon serve"; pulling from servers does not bring them.`

// appOpts leaves out displayOpts' -pull, which only fetches host metrics.
type appOpts struct {
	dbOpts
	Remote string     `flag:"remote" env:"J_MON_REMOTE" value:"url" help:"read from the collector (j-mon serve) at this URL instead of -db"`
	Token  string     `flag:"token" env:"J_MON_TOKEN" secret:"true" help:"bearer token for -remote"`
	Window timeWindow `flag:"window" value:"duration" help:"how far back rates and latencies look"`
}

type metricOpts struct {
	appOpts
	App string `flag:"app" value:"name" help:"only this app's series"`
}

// timeWindow is a duration that must be positive, or there is nothing in it.
type timeWindow time.Duration

func (w *timeWindow) Set(s string) error {
	d, err := time.ParseDuration(s)
	if err != nil || d <= 0 {
		return errors.New("want a duration like 30m or 24h")
	}
	*w = timeWindow(d)
	return nil
}

func (w *timeWindow) String() string { return time.Duration(*w).String() }

func (o *appOpts) source(ctx context.Context) (query.Source, func(), error) {
	src, _, closeSrc, err := openSource(ctx, &displayOpts{dbOpts: o.dbOpts, Remote: o.Remote, Token: o.Token})
	return src, closeSrc, err
}

func apps(ctx context.Context, c *jcli.Call, o *appOpts) error {
	src, closeSrc, err := o.source(ctx)
	if err != nil {
		return err
	}
	defer closeSrc()
	if len(c.Args) == 0 {
		return cli.Apps(ctx, src, c.Stdout)
	}
	return cli.App(ctx, src, c.Stdout, c.Args[0], time.Duration(o.Window))
}

func metric(ctx context.Context, c *jcli.Call, o *metricOpts) error {
	src, closeSrc, err := o.source(ctx)
	if err != nil {
		return err
	}
	defer closeSrc()
	return cli.Metric(ctx, src, c.Stdout, c.Args[0], o.App, time.Duration(o.Window))
}
