// Package errcount counts the errors each service on a host logged lately,
// from a bounded read of its journal over SSH.
package errcount

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"slices"
	"strings"
	"time"

	"j-mon/internal/logs/load"
	"j-mon/internal/logs/logline"
)

// maxLines bounds a read. The agent sends the newest, so a busier host loses
// the start of the earlier period and not the recent one.
const maxLines = 50_000

const timeout = 45 * time.Second

// Counts is how many errors each service logged in two successive periods.
type Counts struct {
	// Earlier is how much of the earlier period the lines read cover.
	Earlier time.Duration
	// Services lists those that logged an error, by name.
	Services []Service
}

// Service is one service's error counts.
type Service struct {
	Service         string
	Recent, Earlier int
}

// Read counts the errors in target's journal over the recent period ending
// now and the earlier one before it. ssh is the command line to reach a host
// with, or empty to read this machine's.
func Read(ctx context.Context, ssh []string, target string, now time.Time, recent, earlier time.Duration) (*Counts, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	remote := fmt.Sprintf("j-mon-agent logs --since -%ds --lines %d", int((recent + earlier).Seconds()), maxLines)
	command := []string{"sh", "-c", remote}
	if len(ssh) > 0 {
		if strings.HasPrefix(target, "-") {
			return nil, fmt.Errorf("invalid ssh target %q", target)
		}
		command = append(slices.Clone(ssh), "--", target, remote)
	}
	cmd := exec.CommandContext(ctx, command[0], command[1:]...)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	// Killing ssh does not end the read while a child of it holds the pipe.
	defer context.AfterFunc(ctx, func() { stdout.Close() })()
	counts, readErr := Count(stdout, now, recent, earlier)
	if readErr != nil {
		cancel()
	}
	err = cmp.Or(readErr, cmd.Wait())
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return nil, fmt.Errorf("gave up after %s", timeout)
	case err != nil && strings.TrimSpace(stderr.String()) != "":
		return nil, errors.New(strings.TrimSpace(stderr.String()))
	case err != nil:
		return nil, err
	}
	return counts, nil
}

// Count is Read over journal lines already in hand. Health checks and the
// operating system's own lines are left out, as the viewer does by default.
func Count(r io.Reader, now time.Time, recent, earlier time.Duration) (*Counts, error) {
	recentFrom := now.Add(-recent)
	earlierFrom := recentFrom.Add(-earlier)

	set := &load.Set{}
	stream := set.NewStream("journal")
	byName := map[string]*Service{}
	var first time.Time
	tally := func() {
		for i := range set.Entries {
			e := &set.Entries[i]
			if e.Time.IsZero() || e.Time.Before(earlierFrom) {
				continue
			}
			if first.IsZero() || e.Time.Before(first) {
				first = e.Time
			}
			if e.Level < logline.LevelError || e.Continuation || e.Noise || e.System {
				continue
			}
			name := set.Sources[e.Source]
			s := byName[name]
			if s == nil {
				s = &Service{Service: name}
				byName[name] = s
			}
			if e.Time.Before(recentFrom) {
				s.Earlier++
			} else {
				s.Recent++
			}
		}
		set.Entries = set.Entries[:0]
	}
	if err := load.ReadLines(r, func(line string) { stream.Add(line); tally() }); err != nil {
		return nil, err
	}
	stream.Flush()
	tally()

	out := &Counts{}
	if !first.IsZero() && first.Before(recentFrom) {
		out.Earlier = recentFrom.Sub(first)
	}
	for _, s := range byName {
		out.Services = append(out.Services, *s)
	}
	slices.SortFunc(out.Services, func(a, b Service) int { return cmp.Compare(a.Service, b.Service) })
	return out, nil
}
