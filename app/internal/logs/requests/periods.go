package requests

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"j-mon/internal/logs/logline"
)

// Periods is one service's requests in two successive periods.
type Periods struct {
	Service         string
	Recent, Earlier Tally
	// Unread is why they could not all be read, or empty.
	Unread string
}

// History is one service's requests, and how far its logs have been read, so
// that a later read need only fetch what is newer.
type History struct {
	Service  string
	Requests []Request
	// Through is when the newest line taken into account was received. It is
	// zero if the service has yet to be read.
	Through time.Time
	// Unread is why the last read failed, or empty. The rest is then as it was
	// before that.
	Unread string
}

// Periods splits the history into the recent period ending at a time and the
// earlier one before it.
func (h *History) Periods(at time.Time, recent, earlier time.Duration) Periods {
	p := Periods{Service: h.Service, Unread: h.Unread}
	recentFrom := at.Add(-recent)
	earlierFrom := recentFrom.Add(-earlier)
	for _, r := range h.Requests {
		switch {
		case !r.At.Before(recentFrom):
			p.Recent.Add(r)
		case !r.At.Before(earlierFrom):
			p.Earlier.Add(r)
		}
	}
	return p
}

// Empty is whether the service logged no requests, and nothing failed.
func (p *Periods) Empty() bool {
	return p.Unread == "" && p.Recent.Newest.IsZero() && p.Earlier.Newest.IsZero()
}

// Collector brings the History of every service on a host up to date, in two
// steps so that no line is read twice: See takes what was read for another
// purpose, and ReadBefore reads what came before it.
type Collector struct {
	// Progress, if set, is told how many services ReadBefore has read, one
	// call at a time.
	Progress func(done, total int)

	from     time.Time
	prior    []History
	services []Service
	seen     [][]Request // by index into services
	// start and newest are when the first and last lines given to See were
	// received.
	start, newest time.Time
}

// NewCollector keeps requests made from a time on. It starts with the services
// known to run on the host, and any others that See is given are added. prior is
// what an earlier Collector returned, if any.
func NewCollector(from time.Time, known []Service, prior []History) *Collector {
	c := &Collector{from: from, prior: prior}
	for _, s := range known {
		c.addService(s)
	}
	return c
}

func (c *Collector) addService(s Service) (index int) {
	c.services = append(c.services, s)
	c.seen = append(c.seen, nil)
	return len(c.services) - 1
}

func (c *Collector) priorOf(service string) History {
	for _, h := range c.prior {
		if h.Service == service {
			return h
		}
	}
	return History{Service: service}
}

// See takes a journal line that service logged.
func (c *Collector) See(service string, e *logline.Entry) {
	if c.start.IsZero() {
		c.start = e.Received
	}
	if e.Received.After(c.newest) {
		c.newest = e.Received
	}
	if e.System {
		return
	}
	i := find(c.services, service)
	if i < 0 {
		i = c.addService(Service{Name: service})
	}
	if r, ok := Parse(c.services[i].Name, e); ok && e.Received.After(c.priorOf(c.services[i].Name).Through) {
		c.seen[i] = append(c.seen[i], r)
	}
}

const readTimeout = time.Minute

// maxReads is how many services are read at once. Connecting is most of the
// time a read takes. By default sshd starts refusing connections when 10 are
// still logging in, and strangers' attempts count towards that.
const maxReads = 6

// ReadBefore reads what is missing between the prior histories and what See was
// given, and returns the history of every service, by name.
func (c *Collector) ReadBefore(ctx context.Context, h Host) []History {
	ctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()

	out := make([]History, len(c.services))
	var missing []int
	for i, service := range c.services {
		out[i] = c.priorOf(service.Name)
		if out[i].Through.IsZero() || c.start.IsZero() || out[i].Through.Before(c.start) {
			missing = append(missing, i)
			continue
		}
		c.finish(&out[i], c.seen[i], c.newest)
	}

	var mu sync.Mutex
	done := 0
	progress := func(n int) {
		mu.Lock()
		defer mu.Unlock()
		done += n
		if c.Progress != nil {
			c.Progress(done, len(missing))
		}
	}
	progress(0)

	slots := make(chan struct{}, maxReads)
	var wg sync.WaitGroup
	for _, i := range missing {
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			c.readService(ctx, h, c.services[i], c.seen[i], &out[i])
			progress(1)
		})
	}
	wg.Wait()
	slices.SortFunc(out, func(a, b History) int { return cmp.Compare(a.Service, b.Service) })
	return out
}

func (c *Collector) readService(ctx context.Context, h Host, service Service, seen []Request, into *History) {
	since := c.from
	if into.Through.After(since) {
		since = into.Through
	}
	through, newest := into.Through, c.newest
	s := NewScanner(service.Name, func(r Request, e *logline.Entry) {
		if !e.Received.After(through) {
			return
		}
		seen = append(seen, r)
		if e.Received.After(newest) {
			newest = e.Received
		}
	})
	s.found = len(seen)+len(into.Requests) > 0
	_, err := h.ReadTrial(ctx, service, fmt.Sprintf("@%d", since.Unix()), c.start, s)
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		into.Unread = fmt.Sprintf("gave up after %s", readTimeout)
	case err != nil:
		into.Unread = strings.Join(strings.Fields(err.Error()), " ")
	default:
		c.finish(into, seen, newest)
	}
}

func (c *Collector) finish(h *History, added []Request, through time.Time) {
	all := slices.Concat(h.Requests, added)
	h.Requests = slices.DeleteFunc(all, func(r Request) bool { return r.At.Before(c.from) })
	h.Unread = ""
	if through.After(h.Through) {
		h.Through = through
	}
}
