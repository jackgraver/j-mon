// Package logcheck reads what the problem rules need from a server's logs, in a
// form small enough to keep: error counts and requests, not the lines.
package logcheck

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/gob"
	"fmt"
	"time"

	"j-mon/internal/logs/errcount"
	"j-mon/internal/logs/requests"
)

// Windows is how far back to look: for errors, two successive periods, and for
// requests one.
type Windows struct {
	ErrorsRecent, ErrorsEarlier time.Duration
	Requests                    time.Duration
}

// Snapshot is what a server's logs said at one time.
type Snapshot struct {
	At       time.Time
	Errors   *errcount.Counts
	Requests []requests.History
	// Unread is why the logs have never been read, though that was tried.
	Unread string
}

// Read brings prior, which may be nil, up to date. progress is as for
// requests.Collector.
func Read(ctx context.Context, h requests.Host, now time.Time, w Windows, known []requests.Service, prior *Snapshot, progress func(done, total int)) (*Snapshot, error) {
	var histories []requests.History
	if prior != nil {
		histories = prior.Requests
	}
	seen := requests.NewCollector(now.Add(-w.Requests), known, histories)
	seen.Progress = progress
	errs, err := errcount.Read(ctx, h.SSH, h.Target, now, w.ErrorsRecent, w.ErrorsEarlier, seen.See)
	if err != nil {
		return nil, err
	}
	s := &Snapshot{At: now, Errors: errs, Requests: seen.ReadBefore(ctx, h)}
	return s, ctx.Err()
}

// stored is a Snapshot with the requests as columns and each route written once,
// which is a few bytes a request.
type stored struct {
	At       time.Time
	Errors   *errcount.Counts
	Unread   string
	Services []storedService
}

type storedService struct {
	Name, Unread string
	Through      time.Time
	Routes       []route
	Route        []int
	// AtMs is the time since the request before it.
	AtMs   []int64
	Took   []time.Duration
	Status []int
}

type route struct{ Method, Route string }

func (s *Snapshot) MarshalBinary() ([]byte, error) {
	out := stored{At: s.At, Errors: s.Errors, Unread: s.Unread}
	for _, h := range s.Requests {
		service := storedService{Name: h.Service, Unread: h.Unread, Through: h.Through}
		index := map[route]int{}
		last := int64(0)
		for _, r := range h.Requests {
			key := route{r.Method, r.Route}
			i, ok := index[key]
			if !ok {
				i = len(service.Routes)
				index[key] = i
				service.Routes = append(service.Routes, key)
			}
			at := r.At.UnixMilli()
			service.Route = append(service.Route, i)
			service.AtMs = append(service.AtMs, at-last)
			service.Took = append(service.Took, r.Took)
			service.Status = append(service.Status, r.Status)
			last = at
		}
		out.Services = append(out.Services, service)
	}
	var b bytes.Buffer
	z := gzip.NewWriter(&b)
	if err := gob.NewEncoder(z).Encode(out); err != nil {
		return nil, err
	}
	if err := z.Close(); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

func (s *Snapshot) UnmarshalBinary(data []byte) error {
	z, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return err
	}
	var in stored
	if err := gob.NewDecoder(z).Decode(&in); err != nil {
		return err
	}
	*s = Snapshot{At: in.At, Errors: in.Errors, Unread: in.Unread}
	for _, service := range in.Services {
		h := requests.History{Service: service.Name, Unread: service.Unread, Through: service.Through}
		n := len(service.Route)
		if len(service.AtMs) != n || len(service.Took) != n || len(service.Status) != n {
			return fmt.Errorf("the requests of %s are damaged", service.Name)
		}
		at := int64(0)
		for i, r := range service.Route {
			if r < 0 || r >= len(service.Routes) {
				return fmt.Errorf("the requests of %s are damaged", service.Name)
			}
			at += service.AtMs[i]
			h.Requests = append(h.Requests, requests.Request{
				Service: service.Name, Method: service.Routes[r].Method, Route: service.Routes[r].Route,
				At: time.UnixMilli(at), Took: service.Took[i], Status: service.Status[i],
			})
		}
		s.Requests = append(s.Requests, h)
	}
	return nil
}
