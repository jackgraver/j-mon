package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"j-mon/internal/logs"
	"j-mon/internal/logs/load"
	"j-mon/internal/logs/logline"
	"j-mon/internal/logs/requests"
	"j-mon/internal/progress"
	"j-mon/internal/pull"
	"j-mon/internal/query"
	"j-mon/internal/view"
)

// RouteReader reads request logs, from a host's journal if Host is set and
// from Paths otherwise.
type RouteReader struct {
	Host string
	// Services to read, or none for all that are not hidden: those in Known,
	// and any others that logged something lately.
	Services []string
	Known    []requests.Service
	Since    string
	Hidden   func(service string) bool

	Paths []string
	Stdin io.Reader

	Stderr io.Writer
}

// Routes prints a table of the routes found.
func Routes(ctx context.Context, r RouteReader, minRequests int, by view.RouteOrder, out io.Writer) error {
	var tally requests.Tally
	if err := r.read(ctx, func(q requests.Request, _ *logline.Entry) { tally.Add(q) }); err != nil {
		return err
	}
	if tally.Newest.IsZero() && len(tally.Routes()) == 0 {
		return errNoRequests
	}
	return view.RequestRoutes(out, &tally, minRequests, by, displayOptions(out))
}

// CompareRoutes prints a table of the routes found, before and after a time.
func CompareRoutes(ctx context.Context, r RouteReader, at time.Time, minRequests int, out io.Writer) error {
	split := requests.Split{At: at}
	if err := r.read(ctx, func(q requests.Request, _ *logline.Entry) { split.Add(q) }); err != nil {
		return err
	}
	const second = "2006-01-02 15:04:05"
	before, after := &split.Before, &split.After
	switch {
	case before.Newest.IsZero() && after.Newest.IsZero():
		if split.Undated > 0 {
			return errors.New("the request lines found have no time, so they can't be compared")
		}
		return errNoRequests
	case before.Newest.IsZero():
		return fmt.Errorf("no requests from before %s to compare with; the first one read is from %s",
			at.Local().Format(second), after.Oldest.Local().Format(second))
	case after.Newest.IsZero():
		return fmt.Errorf("no requests since %s to compare; the last one read is from %s",
			at.Local().Format(second), before.Newest.Local().Format(second))
	}
	if split.Undated > 0 {
		fmt.Fprintf(r.Stderr, "Requests left out because their log lines have no time: %d.\n", split.Undated)
	}
	return view.ComparedRoutes(out, &split, minRequests, displayOptions(out))
}

var errNoRequests = errors.New(`no request lines found. They are JSON lines with a method, a route or path, a status, ` +
	`and a duration in a field that names its unit, such as latency_ms`)

// RouteLines shows the log lines of the slowest requests to one route, and of
// the newest that failed: in the viewer, or printed if printing.
func RouteLines(ctx context.Context, r RouteReader, route, version string, printing bool, out io.Writer) error {
	method, path := requests.ParseRoute(route)
	slowest := requests.Slowest{Method: method, Path: path}
	found := false
	err := r.read(ctx, func(q requests.Request, e *logline.Entry) {
		found = true
		slowest.Add(q, e)
	})
	switch {
	case err != nil:
		return err
	case !found:
		return errNoRequests
	case slowest.Matched == 0:
		return fmt.Errorf("no requests to %q were logged; without -route, the routes that had some are listed", route)
	}
	if f, ok := out.(*os.File); !ok || !IsTerminal(f) {
		printing = true
	}
	// The viewer starts on the last line.
	set := slowest.Lines(!printing)
	if n := len(set.Entries); n < slowest.Matched {
		fmt.Fprintf(r.Stderr, "Showing %d of %d requests: the slowest, and the newest that failed.\n", n, slowest.Matched)
	}
	return logs.ShowEntries(set, version, printing, out)
}

func (r *RouteReader) read(ctx context.Context, found func(requests.Request, *logline.Entry)) error {
	p := progress.Start(r.Stderr)
	notes, err := r.readAll(ctx, p.Reading("logs"), found)
	p.End()
	for _, note := range notes {
		fmt.Fprintln(r.Stderr, note)
	}
	return err
}

func (r *RouteReader) readAll(ctx context.Context, p *progress.Reading, found func(requests.Request, *logline.Entry)) (notes []string, err error) {
	scanner := func(name string) *requests.Scanner {
		s := requests.NewScanner(name, found)
		s.Seen = p.Line
		return s
	}
	if r.Host == "" {
		_, err := load.Each(r.Paths, r.Stdin, func(name string, in io.Reader) error {
			p.Begin(name)
			return load.ReadLines(in, scanner(load.Unrotated(name)).Add)
		})
		return nil, err
	}

	host := requests.Host{SSH: pull.DefaultSSH, Target: r.Host}
	if r.Host == pull.Local {
		host.SSH = nil
	}
	failed := func(err error) error { return fmt.Errorf("reading logs from %s: %w", r.Host, err) }

	if len(r.Services) > 0 {
		p.Begin(strings.Join(r.Services, ", ") + " on " + r.Host)
		services, err := host.Named(ctx, r.Known, r.Services)
		if err != nil {
			return nil, failed(err)
		}
		if err := host.ReadNamed(ctx, services, r.Since, scanner("")); err != nil {
			return nil, failed(err)
		}
		return nil, nil
	}

	p.Begin("the last hour on " + r.Host + ", to see what logs there")
	services, err := host.Services(ctx, r.Known)
	if err != nil {
		return nil, failed(err)
	}
	var skipped []string
	for _, service := range services {
		if r.Hidden != nil && r.Hidden(service.Name) {
			continue
		}
		p.Begin(service.Name + " on " + r.Host)
		whole, err := host.ReadTrial(ctx, service, r.Since, time.Time{}, scanner(service.Name))
		if err != nil {
			return nil, failed(err)
		}
		if !whole {
			skipped = append(skipped, service.Name)
		}
	}
	if len(r.Known) == 0 {
		notes = append(notes, fmt.Sprintf("Only services that logged something on %s in the last hour were read, since what runs there is not known. Name any others.", r.Host))
	}
	if len(skipped) > 0 {
		notes = append(notes, fmt.Sprintf("No requests in the newest lines of %s, so the rest was not read. Name it to read it all.", strings.Join(skipped, ", ")))
	}
	return notes, nil
}

// KnownServices is what the host pulled from target runs, as far as src knows.
func KnownServices(hosts []query.HostStatus, target string) []requests.Service {
	for i := range hosts {
		if hosts[i].PulledFrom == target {
			return ServicesOf(&hosts[i])
		}
	}
	return nil
}

// ServicesOf is what was running on h when it last reported.
func ServicesOf(h *query.HostStatus) (out []requests.Service) {
	if h.Services == nil {
		return nil
	}
	index := map[string]int{}
	for _, s := range h.Services.Services {
		i, ok := index[s.Name]
		if !ok {
			i = len(out)
			index[s.Name] = i
			out = append(out, requests.Service{Name: s.Name})
		}
		if s.Container != "" && s.Container != s.Name {
			out[i].Aliases = append(out[i].Aliases, s.Container)
		}
	}
	return out
}
