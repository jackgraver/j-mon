// Package cli implements the collector's commands: serving the API, and the
// terminal views over the data it collects.
package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"j-mon/internal/query"
	"j-mon/internal/view"
)

// Status prints the fleet overview once and returns.
func Status(ctx context.Context, src query.Source, out io.Writer, history int) error {
	hosts, err := src.Overview(ctx, history)
	if err != nil {
		return err
	}
	return view.Overview(out, hosts, displayOptions(out))
}

// StatusJSON is Status for programs. remote says that src is a collector on
// another computer, whose own trouble pulling is then included.
func StatusJSON(ctx context.Context, src query.Source, out io.Writer, history int, remote bool) error {
	hosts, err := src.Overview(ctx, history)
	if err != nil {
		return err
	}
	var collectorProblems []string
	if remote {
		targets, err := src.Targets(ctx)
		if err != nil {
			return err
		}
		collectorProblems = append([]string{}, view.TargetProblems(targets, time.Now())...)
	}
	return view.OverviewJSON(out, hosts, collectorProblems, displayOptions(out))
}

func noServer(name string) error {
	return fmt.Errorf("no server %q in the database (`j-mon status` lists those there are)", name)
}

// Host prints everything known about one host, as JSON if asJSON.
func Host(ctx context.Context, src query.Source, out io.Writer, id string, history int, asJSON bool) error {
	host, err := src.Host(ctx, id, history)
	if err != nil {
		if errors.Is(err, query.ErrNoHost) {
			return noServer(id)
		}
		return err
	}
	if asJSON {
		return view.DetailJSON(out, host, displayOptions(out))
	}
	return view.Detail(out, host, displayOptions(out))
}

// Watch redraws the overview on an interval until the context is cancelled.
// header, if non-nil, supplies an extra status line drawn above the table
// each frame (the state of live pull sessions, for one).
//
// This is the cheapest useful version of a live display, and deliberately
// the shape a TUI would take: the renderer is already a pure function of the
// data, so moving to a full TUI framework replaces this loop and keeps
// everything below it.
func Watch(ctx context.Context, src query.Source, out io.Writer, history int, interval time.Duration, header func() string) error {
	return redraw(ctx, out, interval, header, func(w io.Writer, o view.Options) error {
		hosts, err := src.Overview(ctx, history)
		if err != nil {
			return err
		}
		return view.Overview(w, hosts, o)
	})
}

func redraw(ctx context.Context, out io.Writer, interval time.Duration, header func() string, draw func(io.Writer, view.Options) error) error {
	if interval <= 0 {
		return errors.New("watch interval must be positive")
	}

	// Redraw into a buffer and write once per frame: two writes (clear, then
	// draw) let the terminal present a blank screen in between, which reads
	// as a flicker.
	frame := func() error {
		o := displayOptions(out)
		var buf bytes.Buffer
		if o.Color {
			// Home the cursor and clear from there down, rather than
			// clearing the whole screen, so unchanged rows are overwritten
			// in place instead of blanked first.
			buf.WriteString("\x1b[H\x1b[J")
		}
		fmt.Fprintf(&buf, "%s  ·  refreshing every %s  ·  ctrl-c to exit\n",
			o.Now.Format(time.TimeOnly), interval)
		if header != nil {
			// Erase to end of line: the header changes length between
			// frames and is overwritten in place, not cleared first.
			buf.WriteString(header())
			if o.Color {
				buf.WriteString("\x1b[K")
			}
			buf.WriteString("\n")
		}
		buf.WriteString("\n")
		if err := draw(&buf, o); err != nil {
			if ctx.Err() != nil {
				return nil // interrupted halfway through reading
			}
			return err
		}
		_, err := out.Write(buf.Bytes())
		return err
	}

	if err := frame(); err != nil {
		return err
	}

	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			// A cancelled watch is how the command is meant to end.
			return nil
		case <-ticker.C:
			if err := frame(); err != nil {
				return err
			}
		}
	}
}

// displayOptions derives rendering options from the output destination.
func displayOptions(out io.Writer) view.Options {
	o := view.Default()
	if f, ok := out.(*os.File); ok {
		o.Color = useColor(f)
	}
	return o
}
