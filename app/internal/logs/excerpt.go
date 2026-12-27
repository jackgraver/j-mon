package logs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strings"
	"time"

	"j-mon/internal/logs/journal"
	"j-mon/internal/logs/load"
	"j-mon/internal/logs/tui"
	"j-mon/internal/pull"
)

// Excerpt is a bounded read of one service's lines in a host's journal.
type Excerpt struct {
	// Target is where j-mon-agent runs: an ssh destination, or pull.Local.
	Target string
	// Names are the src values to keep. A container's lines can carry either
	// its compose service or its own name: see docs/logs.md.
	Names []string
	// From and To bound when journald received a line, inclusive.
	From, To time.Time
}

// errPastEnd stops the read. The agent has no --until, so the read ends at
// the first line after To rather than running on to the present.
var errPastEnd = errors.New("past the end of the excerpt")

// Start begins reading. Cancelling ctx ends it like Close does.
func (e Excerpt) Start(ctx context.Context) (tui.Feed, error) {
	ctx, cancel := context.WithCancel(ctx)
	cmd, err := e.command(ctx)
	if err != nil {
		cancel()
		return nil, err
	}
	stderr := &syncBuffer{}
	cmd.Stderr = stderr
	cmd.WaitDelay = 2 * time.Second
	stdout, err := cmd.StdoutPipe()
	if err == nil {
		err = cmd.Start()
	}
	if err != nil {
		cancel()
		return nil, fmt.Errorf("reading logs from %s: %w", e.Target, err)
	}

	r := &reading{lines: make(chan string, 1024), done: make(chan struct{}), cancel: cancel}
	go func() {
		// Closed last to first: whoever sees lines end finds the result ready.
		defer close(r.lines)
		defer close(r.done)
		defer cancel()
		scanErr := load.ScanLines(stdout, func(line string) error {
			keep, past := e.selects(line)
			if past {
				return errPastEnd
			}
			if !keep {
				return nil
			}
			select {
			case r.lines <- line:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
		stopped := scanErr != nil || ctx.Err() != nil
		if stopped {
			cancel()
		}
		if waitErr := cmd.Wait(); waitErr != nil && !stopped {
			r.err = fmt.Errorf("reading logs from %s: %s", e.Target, failure(stderr.String(), waitErr))
		}
	}()
	return r, nil
}

func (e Excerpt) command(ctx context.Context) (*exec.Cmd, error) {
	// Seconds since the epoch, so neither end's timezone matters.
	since := fmt.Sprintf("@%d.%06d", e.From.Unix(), e.From.Nanosecond()/1000)
	args := remoteArgs(since, e.Names, false)
	if e.Target == pull.Local {
		return exec.CommandContext(ctx, args[0], args[1:]...), nil
	}
	if e.Target == "" || strings.HasPrefix(e.Target, "-") {
		return nil, fmt.Errorf("invalid ssh destination %q", e.Target)
	}
	quoted := make([]string, len(args))
	for i, a := range args {
		quoted[i] = journal.ShellQuote(a)
	}
	ssh := append(slices.Clone(pull.DefaultSSH), "--", e.Target, strings.Join(quoted, " "))
	return exec.CommandContext(ctx, ssh[0], ssh[1:]...), nil
}

// selects reports whether a journal line belongs to the excerpt, and whether
// it is past the end of it. The agent's --source also matches the syslog
// identifier and container name behind another src, so src is checked here.
func (e Excerpt) selects(line string) (keep, past bool) {
	var l struct {
		T   int64  `json:"t"`
		Src string `json:"src"`
	}
	if json.Unmarshal([]byte(line), &l) != nil {
		return false, false
	}
	if l.T > e.To.UnixMicro() {
		return false, true
	}
	return slices.Contains(e.Names, l.Src), false
}

func failure(stderr string, err error) string {
	if lines := strings.Fields(stderr); len(lines) > 0 {
		return strings.Join(lines, " ")
	}
	return err.Error()
}

type reading struct {
	lines  chan string
	done   chan struct{}
	cancel context.CancelFunc
	err    error // set before done is closed
}

func (r *reading) Lines() <-chan string { return r.lines }

func (r *reading) Close() error {
	r.cancel()
	<-r.done
	return r.err
}
