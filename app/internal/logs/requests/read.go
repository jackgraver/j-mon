package requests

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"j-mon/internal/logs/journal"
	"j-mon/internal/logs/logline"
)

// Host is where to read a journal; the fields are as for journal.Read.
type Host struct {
	SSH    []string
	Target string
}

// Scanner finds the requests in the lines of one input.
type Scanner struct {
	// Found is called for each request, with the entry that describes it.
	Found func(Request, *logline.Entry)
	// Seen, if set, is called for each line.
	Seen func(at time.Time)

	parser logline.Parser
	name   string
	found  bool
}

// NewScanner scans an input called name, which is the service of any line
// that doesn't name its own.
func NewScanner(name string, found func(Request, *logline.Entry)) *Scanner {
	return &Scanner{Found: found, name: name, parser: logline.Parser{Now: time.Now()}}
}

// Add reads one line.
func (s *Scanner) Add(line string) {
	if e, ok := s.parser.Next(line); ok {
		s.entry(&e)
	}
}

func (s *Scanner) entry(e *logline.Entry) {
	if s.Seen != nil {
		s.Seen(e.Time)
	}
	name := e.Origin
	if name == "" {
		name = s.name
	}
	if r, ok := Parse(name, e); ok {
		s.found = true
		s.Found(r, e)
	}
}

// Service is one service in a journal.
type Service struct {
	Name string
	// Aliases are other names its lines can be filed under: a container's
	// carry its compose service, or its own name if it was made before Docker
	// copied the labels.
	Aliases []string
}

func (s Service) names() []string { return append([]string{s.Name}, s.Aliases...) }

// find returns the index of the service that lines filed under name are from,
// or -1.
func find(services []Service, name string) int {
	return slices.IndexFunc(services, func(s Service) bool { return slices.Contains(s.names(), name) })
}

// Services adds to known what else logged anything on the host in the last
// hour, other than its operating system. Reading everything for longer than
// that is slow: most of a small server's journal is ssh logins and blocked
// packets.
func (h Host) Services(ctx context.Context, known []Service) ([]Service, error) {
	services := slices.Clone(known)
	err := journal.Read(ctx, h.SSH, h.Target, journal.Query{Since: "-1h"}, func(line string) error {
		var l struct {
			Src string `json:"src"`
			Sys bool   `json:"sys"`
		}
		if json.Unmarshal([]byte(line), &l) == nil && l.Src != "" && !l.Sys && find(services, l.Src) < 0 {
			services = append(services, Service{Name: l.Src})
		}
		return nil
	})
	return services, err
}

// ReadNamed reads everything the named services logged since a time that
// journalctl understands.
func (h Host) ReadNamed(ctx context.Context, services []Service, since string, s *Scanner) error {
	found := s.Found
	defer func() { s.Found = found }()
	s.Found = func(r Request, e *logline.Entry) {
		if i := find(services, r.Service); i >= 0 {
			r.Service = services[i].Name
		}
		found(r, e)
	}
	return journal.Read(ctx, h.SSH, h.Target, journal.Query{Since: since, Sources: SourceNames(services)}, func(line string) error {
		s.Add(line)
		return nil
	})
}

// trialLines is how much of a service is read to see whether it logs requests
// at all. Most don't, and can have a great many lines.
const trialLines = 5000

var errUntil = errors.New("reached the end of the period")

// ReadTrial is ReadNamed for a service that may not log requests: if there are
// none in its newest lines, and s has not found any before, it reads no
// further and returns false. It ignores what was logged from until on, if set.
func (h Host) ReadTrial(ctx context.Context, service Service, since string, until time.Time, s *Scanner) (whole bool, err error) {
	found := s.Found
	defer func() { s.Found = found }()
	// Asking for a source also matches units and containers whose lines are
	// filed under another name. Those are read in their own turn.
	s.Found = func(r Request, e *logline.Entry) {
		if slices.Contains(service.names(), r.Service) {
			r.Service = service.Name
			found(r, e)
		}
	}
	// read returns how many lines there were, and when the first was logged.
	read := func(newest int, until time.Time) (lines int, first time.Time, err error) {
		q := journal.Query{Since: since, Lines: newest, Sources: service.names()}
		err = journal.Read(ctx, h.SSH, h.Target, q, func(line string) error {
			var l struct {
				T int64 `json:"t"`
			}
			if json.Unmarshal([]byte(line), &l) == nil && l.T > 0 {
				at := time.UnixMicro(l.T)
				if first.IsZero() {
					first = at
				}
				if !until.IsZero() && !at.Before(until) {
					if newest == 0 {
						return errUntil
					}
					// Still counted, to tell whether these are all there are.
					lines++
					return nil
				}
			}
			lines++
			s.Add(line)
			return nil
		})
		if errors.Is(err, errUntil) {
			err = nil
		}
		return lines, first, err
	}

	lines, first, err := read(trialLines, until)
	// The agent joins the pieces of long lines, so fewer than were asked for
	// can still be all that were allowed.
	if err != nil || lines < trialLines/2 {
		return true, err
	}
	if !s.found {
		return false, nil
	}
	_, _, err = read(0, first)
	return true, err
}
