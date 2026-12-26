package cli

import (
	"context"
	"fmt"
	"io"
	"time"

	"j-mon/internal/query"
	"j-mon/internal/view"
)

// Apps lists everything that sends app metrics.
func Apps(ctx context.Context, src query.Source, out io.Writer) error {
	sources, err := src.MetricSources(ctx)
	if err != nil {
		return err
	}
	return view.Apps(out, sources, displayOptions(out))
}

// App prints one app's HTTP routes and metrics.
func App(ctx context.Context, src query.Source, out io.Writer, name string, window time.Duration) error {
	all, err := src.MetricSources(ctx)
	if err != nil {
		return err
	}
	var sources []query.MetricSource
	for _, s := range all {
		if s.Label() == name {
			sources = append(sources, s)
		}
	}
	if len(sources) == 0 {
		return fmt.Errorf("no app %q has sent metrics to this collector; `j-mon apps` lists those that have", name)
	}
	o := displayOptions(out)
	series, err := query.HTTPSeries(ctx, src, query.SeriesQuery{Source: name, Since: o.Now.Add(-window)})
	if err != nil {
		return err
	}
	return view.App(out, sources, query.Routes(series), window, o)
}

// Metric prints every series of one metric, of one app or of all of them.
func Metric(ctx context.Context, src query.Source, out io.Writer, name, app string, window time.Duration) error {
	o := displayOptions(out)
	series, err := src.Series(ctx, query.SeriesQuery{Metric: name, Source: app, Since: o.Now.Add(-window)})
	if err != nil {
		return err
	}
	if len(series) == 0 {
		of := ""
		if app != "" {
			of = fmt.Sprintf(" from %q", app)
		}
		return fmt.Errorf("no metric %q%s in the last %s; `j-mon apps <name>` lists an app's metrics", name, of, window)
	}
	return view.Metric(out, name, series, window, o)
}
