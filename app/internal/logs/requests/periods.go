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

func (p *Periods) empty() bool { return p.Recent.Newest.IsZero() && p.Earlier.Newest.IsZero() }

// Collector fills in Periods for every service on a host, in two steps so
// that no line is read twice: See takes what was read for another purpose,
// and ReadBefore reads what came before it.
type Collector struct {
	// Progress, if set, is told how many services ReadBefore has read, one
	// call at a time.
	Progress func(done, total int)

	recentFrom, earlierFrom time.Time

	services []Service
	periods  []*Periods // by index into services
	// start is when the first line given to See was logged.
	start time.Time
}

// NewCollector starts with the services known to run on the host. Any others
// that See is given are added.
func NewCollector(now time.Time, recent, earlier time.Duration, known []Service) *Collector {
	recentFrom := now.Add(-recent)
	c := &Collector{recentFrom: recentFrom, earlierFrom: recentFrom.Add(-earlier)}
	for _, s := range known {
		c.addService(s)
	}
	return c
}

func (c *Collector) addService(s Service) (index int) {
	c.services = append(c.services, s)
	c.periods = append(c.periods, &Periods{Service: s.Name})
	return len(c.services) - 1
}

// See takes a journal line that service logged.
func (c *Collector) See(service string, e *logline.Entry) {
	if c.start.IsZero() {
		c.start = e.Received
	}
	if e.System {
		return
	}
	i := find(c.services, service)
	if i < 0 {
		i = c.addService(Service{Name: service})
	}
	if r, ok := Parse(c.services[i].Name, e); ok {
		c.add(c.periods[i], r)
	}
}

func (c *Collector) add(p *Periods, r Request) {
	switch {
	case !r.At.Before(c.recentFrom):
		p.Recent.Add(r)
	case !r.At.Before(c.earlierFrom):
		p.Earlier.Add(r)
	}
}

const readTimeout = time.Minute

// maxReads is how many services are read at once. Connecting is most of the
// time a read takes. By default sshd starts refusing connections when 10 are
// still logging in, and strangers' attempts count towards that.
const maxReads = 6

// ReadBefore reads the rest of both periods for every service that is not
// hidden, and returns those that log requests.
func (c *Collector) ReadBefore(ctx context.Context, h Host, now time.Time, hidden func(string) bool) []Periods {
	ctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	since := fmt.Sprintf("-%ds", int(now.Sub(c.earlierFrom).Seconds()))

	var shown []int
	for i, service := range c.services {
		if hidden == nil || !hidden(service.Name) {
			shown = append(shown, i)
		}
	}

	var mu sync.Mutex
	done := 0
	progress := func(n int) {
		mu.Lock()
		defer mu.Unlock()
		done += n
		if c.Progress != nil {
			c.Progress(done, len(shown))
		}
	}
	progress(0)

	slots := make(chan struct{}, maxReads)
	var wg sync.WaitGroup
	for _, i := range shown {
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			c.readService(ctx, h, c.services[i], since, c.periods[i])
			progress(1)
		})
	}
	wg.Wait()

	var out []Periods
	for _, i := range shown {
		if p := c.periods[i]; p.Unread != "" || !p.empty() {
			out = append(out, *p)
		}
	}
	slices.SortFunc(out, func(a, b Periods) int { return cmp.Compare(a.Service, b.Service) })
	return out
}

func (c *Collector) readService(ctx context.Context, h Host, service Service, since string, p *Periods) {
	s := NewScanner(service.Name, func(r Request, _ *logline.Entry) { c.add(p, r) })
	s.found = !p.empty()
	_, err := h.ReadTrial(ctx, service, since, c.start, s)
	if errors.Is(err, context.DeadlineExceeded) {
		p.Unread = fmt.Sprintf("gave up after %s", readTimeout)
	} else if err != nil {
		p.Unread = strings.Join(strings.Fields(err.Error()), " ")
	}
}
