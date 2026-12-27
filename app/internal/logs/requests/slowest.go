package requests

import (
	"cmp"
	"slices"
	"strings"

	"j-mon/internal/logs/load"
	"j-mon/internal/logs/logline"
)

// maxKept bounds the slowest requests and the failed ones each, since every
// one is kept with its whole log line.
const maxKept = 200

// Slowest keeps the log lines of a route's slowest requests, and of the
// newest that failed.
type Slowest struct {
	// Method is empty for any.
	Method, Path string
	// Matched counts every request to the route.
	Matched int

	slowest, failed []kept
}

type kept struct {
	Request
	entry logline.Entry
}

// ParseRoute reads a route as the table shows it, "GET /orders/:id", or a
// path alone.
func ParseRoute(s string) (method, path string) {
	s = strings.TrimSpace(s)
	if method, path, ok := strings.Cut(s, " "); ok && reMethod.MatchString(strings.ToUpper(method)) {
		return strings.ToUpper(method), strings.TrimSpace(path)
	}
	return "", s
}

func (s *Slowest) Add(r Request, e *logline.Entry) {
	if r.Route != s.Path || s.Method != "" && r.Method != s.Method {
		return
	}
	s.Matched++
	k := kept{r, *e}
	if r.ServerError() {
		s.failed = keep(s.failed, k, func(a, b kept) int { return b.At.Compare(a.At) })
	} else {
		s.slowest = keep(s.slowest, k, bySlowest)
	}
}

func bySlowest(a, b kept) int { return cmp.Compare(b.Took, a.Took) }

// keep adds k to list, dropping the last in order once there are too many.
func keep(list []kept, k kept, order func(a, b kept) int) []kept {
	list = append(list, k)
	if len(list) >= 2*maxKept {
		slices.SortStableFunc(list, order)
		clear(list[maxKept:])
		list = list[:maxKept]
	}
	return list
}

// Lines returns the lines kept, slowest first, or last if slowestLast.
func (s *Slowest) Lines(slowestLast bool) *load.Set {
	slices.SortStableFunc(s.slowest, bySlowest)
	slices.SortStableFunc(s.failed, func(a, b kept) int { return b.At.Compare(a.At) })
	all := slices.Concat(s.slowest[:min(maxKept, len(s.slowest))], s.failed[:min(maxKept, len(s.failed))])
	slices.SortStableFunc(all, bySlowest)
	if slowestLast {
		slices.Reverse(all)
	}
	set := &load.Set{}
	for _, k := range all {
		i := slices.Index(set.Sources, k.Service)
		if i < 0 {
			i = len(set.Sources)
			set.Sources = append(set.Sources, k.Service)
		}
		k.entry.Source = i
		set.Entries = append(set.Entries, k.entry)
	}
	return set
}
