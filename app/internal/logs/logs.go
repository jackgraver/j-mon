// Package logs is the log half of j-mon: it loads log files, stdin or a
// VPS's journal and hands them to the interactive viewer — or, when output
// is not a terminal, prints the matching lines so the same filters work in a
// pipeline.
package logs

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync/atomic"
	"time"

	cli "github.com/jackgraver/j-cli"

	"j-mon/internal/config"
	"j-mon/internal/logs/filter"
	"j-mon/internal/logs/load"
	"j-mon/internal/logs/logline"
	"j-mon/internal/logs/requests"
	"j-mon/internal/logs/tui"
	"j-mon/internal/progress"
)

func view(ctx context.Context, c *cli.Call, o *options, version string, stdin *os.File, lookUp LookUp) error {
	f := filter.Filter{Query: o.Query, ShowNoise: o.Health, ShowSystem: o.System}
	if o.Level != "" {
		f.MinLevel = logline.ParseLevel(o.Level)
		if f.MinLevel == logline.LevelUnknown {
			return fmt.Errorf("unknown level %q (want debug, info, warn or error)", o.Level)
		}
	}

	rules, err := config.LoadHide()
	if err != nil {
		return err
	}

	out, isFile := c.Stdout.(*os.File)
	printing := o.Print || !isFile || !isTerminal(out)

	if o.Host != "" {
		if len(c.Args) > 0 {
			return errors.New("-ssh reads the server's journal; it takes no paths")
		}
		target, services := lookUp(ctx, o.Collector, o.Host)
		var sources []string
		if len(o.Sources) > 0 {
			host := requests.Host{SSH: []string{"ssh"}, Target: target}
			named, err := host.Named(ctx, services, o.Sources)
			if err != nil {
				return fmt.Errorf("reading logs from %s: %w", target, err)
			}
			sources = requests.SourceNames(named)
		}
		follow := o.Follow && (!printing || c.IsSet("follow"))
		var p *progress.Progress
		if printing && !follow {
			p = progress.Start(c.Stderr)
		}
		return viewRemote(target, version, remoteArgs(o.Since, sources, follow), printing, o.Raw, f, rules.Except(sources...), p, c.Stdout, c.Stderr)
	}

	quiet := rules.Except(o.Sources...)
	paths := c.Args
	if len(paths) == 0 {
		if isTerminal(stdin) {
			return errors.New("nothing to read: name a server with -ssh, give log paths, or pipe logs in (`j-mon logs -h` has examples)")
		}
		paths = []string{load.StdinName}
	}
	readsStdin := false
	for _, p := range paths {
		readsStdin = readsStdin || p == load.StdinName
	}
	// Stdin alone is read as it arrives rather than to the end first: it may
	// be `j-mon-agent logs --follow`, which never ends.
	if len(paths) == 1 && readsStdin {
		if printing {
			return printLive(stdin, c.Stdout, f, quiet, o.Raw, nil)
		}
		return tui.Run(tui.Options{
			Set: &load.Set{Quiet: quiet}, Filter: f, Version: version,
			Live: lines(stdin, nil), LiveName: "stdin",
		})
	}

	p := progress.Start(c.Stderr)
	p.Reading(strings.Join(paths, ", "))
	set, err := load.Load(paths, stdin, quiet)
	p.End()
	if err != nil {
		return err
	}
	if printing {
		return printMatches(c.Stdout, set, f, o.Raw)
	}
	return tui.Run(tui.Options{Set: set, Filter: f, Version: version})
}

// viewRemote shows (or prints) a host's journal, read over ssh. It ends p, on
// which it shows how printing is going.
func viewRemote(host, version string, args []string, printing, raw bool, f filter.Filter, quiet func(string) bool, p *progress.Progress, stdout, stderr io.Writer) error {
	r, err := startRemote(host, args)
	if err != nil {
		p.End()
		return fmt.Errorf("running ssh: %w", err)
	}
	var ended atomic.Bool
	if printing {
		// printLive returns nil only once ssh's output is exhausted.
		err = printLive(r.stdout, p.Around(stdout), f, quiet, raw, p.Reading("logs on "+host))
		p.End()
		ended.Store(err == nil)
	} else {
		err = tui.Run(tui.Options{
			Set: &load.Set{Quiet: quiet}, Filter: f, Version: version,
			Live: lines(r.stdout, &ended), LiveName: host,
		})
	}
	msg, failed := r.stop(ended.Load())
	if err != nil {
		return err
	}
	if failed {
		if msg == "" {
			msg = "exited with an error"
		}
		return fmt.Errorf("ssh %s: %s", host, msg)
	}
	if msg != "" {
		fmt.Fprintf(stderr, "ssh %s: %s\n", host, msg)
	}
	return nil
}

// lines reads r in the background and delivers its lines on the returned
// channel, closing it at the end of r. A read error ends it the same way:
// the viewer shows what arrived, marked as ended.
func lines(r io.Reader, ended *atomic.Bool) <-chan string {
	ch := make(chan string, 1024)
	go func() {
		defer close(ch)
		if ended != nil {
			defer ended.Store(true)
		}
		_ = load.ReadLines(r, func(line string) { ch <- line })
	}()
	return ch
}

// printLive filters stdin as it arrives and prints each match at once, so
// `-print` over a following pipe behaves like grep --line-buffered.
func printLive(r io.Reader, w io.Writer, f filter.Filter, quiet func(string) bool, raw bool, reading *progress.Reading) error {
	set := &load.Set{Quiet: quiet}
	st := set.NewStream("stdin")
	emit := func(from int) error {
		matches := f.ApplyFrom(set.Entries, set.Sources, from, nil)
		reading.Matched(len(matches))
		for _, i := range matches {
			if err := writeEntry(w, set, &set.Entries[i], raw); err != nil {
				return err
			}
		}
		return nil
	}
	// A failed write (the reader of our output went away) stops the read,
	// or a following pipe would be read forever with nowhere to print.
	if err := load.ScanLines(r, func(line string) error {
		n := len(set.Entries)
		st.Add(line)
		var at time.Time
		if len(set.Entries) > n {
			at = set.Entries[n].Time
		}
		reading.Line(at)
		return emit(n)
	}); err != nil {
		return err
	}
	n := len(set.Entries)
	st.Flush()
	return emit(n)
}

// writeEntry prints one entry, prefixed with its source when there is
// more than one, as grep does — or when the line named its own service, so
// a live stream does not change format once a second service appears.
func writeEntry(w io.Writer, set *load.Set, e *logline.Entry, raw bool) error {
	var err error
	text := e.Printable()
	if raw {
		text = e.Text
	}
	if len(set.Sources) > 1 || e.Origin != "" {
		_, err = fmt.Fprintf(w, "%s:%s\n", set.Sources[e.Source], text)
	} else {
		_, err = fmt.Fprintln(w, text)
	}
	return err
}

// printMatches writes the matching lines, prefixed with their source when
// there is more than one, as grep does.
func printMatches(w io.Writer, set *load.Set, f filter.Filter, raw bool) error {
	for _, i := range f.Apply(set.Entries, set.Sources) {
		if err := writeEntry(w, set, &set.Entries[i], raw); err != nil {
			return err
		}
	}
	return nil
}

// ShowEntries opens the viewer on the last of the entries in set, or prints
// them all if printing. Nothing is left out as a health check or the like.
func ShowEntries(set *load.Set, version string, printing bool, w io.Writer) error {
	f := filter.Filter{ShowNoise: true, ShowSystem: true}
	if printing {
		return printMatches(w, set, f, false)
	}
	return tui.Run(tui.Options{Set: set, Filter: f, Version: version})
}

func isTerminal(f *os.File) bool {
	if f == nil {
		return false
	}
	info, err := f.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}
