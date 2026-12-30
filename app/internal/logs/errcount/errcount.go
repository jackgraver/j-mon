// Package errcount counts the errors each service on a host logged lately,
// from a bounded read of its journal over SSH.
package errcount

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"time"

	"j-mon/internal/logs/journal"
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

type Service struct {
	Service         string
	Recent, Earlier int
	// Times is when each of them was logged, oldest first.
	Times []time.Time
}

// Read counts the errors in target's journal over the recent period ending
// now and the earlier one before it. ssh is as for journal.Read. each, if set,
// is also given every line read, whichever period it is in.
func Read(ctx context.Context, ssh []string, target string, now time.Time, recent, earlier time.Duration, each Each) (*Counts, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	c := newCounter(now, recent, earlier, each)
	lines, err := newest(ctx, ssh, target, fmt.Sprintf("-%ds", int((recent+earlier).Seconds())))
	if errors.Is(err, context.DeadlineExceeded) {
		return nil, fmt.Errorf("gave up after %s", timeout)
	}
	if err != nil {
		return nil, err
	}
	for _, line := range lines {
		c.add(line)
	}
	return c.finish(), nil
}

var errTooMany = errors.New("more than maxLines")

// newest reads the newest maxLines since a time. It only asks journalctl for
// that limit once there turn out to be more: given one, journalctl steps back
// over that many entries however few are recent enough, which takes a small
// server several seconds.
func newest(ctx context.Context, ssh []string, target, since string) (lines []string, err error) {
	err = journal.Read(ctx, ssh, target, journal.Query{Since: since}, func(line string) error {
		if len(lines) == maxLines {
			return errTooMany
		}
		lines = append(lines, line)
		return nil
	})
	if !errors.Is(err, errTooMany) {
		return lines, err
	}
	lines = lines[:0]
	err = journal.Read(ctx, ssh, target, journal.Query{Since: since, Lines: maxLines}, func(line string) error {
		lines = append(lines, line)
		return nil
	})
	return lines, err
}

// Each is given a line and the service that logged it. The entry is only
// valid during the call.
type Each func(service string, e *logline.Entry)

// Count is Read over journal lines already in hand. Health checks and the
// operating system's own lines are left out, as the viewer does by default.
func Count(r io.Reader, now time.Time, recent, earlier time.Duration) (*Counts, error) {
	c := newCounter(now, recent, earlier, nil)
	if err := load.ReadLines(r, c.add); err != nil {
		return nil, err
	}
	return c.finish(), nil
}

type counter struct {
	recentFrom, earlierFrom time.Time

	set    *load.Set
	stream *load.Stream
	each   Each
	byName map[string]*Service
	first  time.Time
}

func newCounter(now time.Time, recent, earlier time.Duration, each Each) *counter {
	set := &load.Set{}
	recentFrom := now.Add(-recent)
	return &counter{
		recentFrom: recentFrom, earlierFrom: recentFrom.Add(-earlier),
		set: set, stream: set.NewStream("journal"), each: each, byName: map[string]*Service{},
	}
}

func (c *counter) add(line string) {
	c.stream.Add(line)
	c.tally()
}

func (c *counter) tally() {
	for i := range c.set.Entries {
		e := &c.set.Entries[i]
		name := c.set.Sources[e.Source]
		if c.each != nil {
			c.each(name, e)
		}
		if e.Time.IsZero() || e.Time.Before(c.earlierFrom) {
			continue
		}
		if c.first.IsZero() || e.Time.Before(c.first) {
			c.first = e.Time
		}
		if e.Level < logline.LevelError || e.Continuation || e.Noise || e.System {
			continue
		}
		s := c.byName[name]
		if s == nil {
			s = &Service{Service: name}
			c.byName[name] = s
		}
		s.Times = append(s.Times, e.Time)
		if e.Time.Before(c.recentFrom) {
			s.Earlier++
		} else {
			s.Recent++
		}
	}
	c.set.Entries = c.set.Entries[:0]
}

func (c *counter) finish() *Counts {
	c.stream.Flush()
	c.tally()

	out := &Counts{}
	if !c.first.IsZero() && c.first.Before(c.recentFrom) {
		out.Earlier = c.recentFrom.Sub(c.first)
	}
	for _, s := range c.byName {
		slices.SortFunc(s.Times, time.Time.Compare)
		out.Services = append(out.Services, *s)
	}
	slices.SortFunc(out.Services, func(a, b Service) int { return cmp.Compare(a.Service, b.Service) })
	return out
}
