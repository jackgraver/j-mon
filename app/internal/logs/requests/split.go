package requests

import "time"

// Split adds up requests by route separately before and from a time on.
type Split struct {
	At            time.Time
	Before, After Tally
	// Undated counts the requests whose log line has no time, which are in
	// neither.
	Undated int
}

func (s *Split) Add(q Request) {
	switch {
	case q.At.IsZero():
		s.Undated++
	case q.At.Before(s.At):
		s.Before.Add(q)
	default:
		s.After.Add(q)
	}
}

// Compared is one route on both sides of a Split. A side with no requests to
// it is nil.
type Compared struct{ Before, After *Route }

// Routes is every route seen on either side, in no particular order.
func (s *Split) Routes() []Compared {
	var out []Compared
	for _, after := range s.After.Routes() {
		out = append(out, Compared{s.Before.Route(after), after})
	}
	for _, before := range s.Before.Routes() {
		if s.After.Route(before) == nil {
			out = append(out, Compared{before, nil})
		}
	}
	return out
}
