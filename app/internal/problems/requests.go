package problems

import (
	"fmt"
	"strings"
	"time"

	"j-mon/internal/grade"
	"j-mon/internal/logs/requests"
)

const (
	// RequestsRecent is compared with the RequestsEarlier before it. They are
	// long because a small app may get only a few hundred requests a day.
	RequestsRecent  = 24 * time.Hour
	RequestsEarlier = 7 * 24 * time.Hour

	// Fewer requests than this in either period say nothing about a route.
	minRecentRequests  = 10
	minEarlierRequests = 30

	// A route is slow when half its requests take longer than all but a few
	// did before, and by enough to notice.
	minSlowGrowth = 2
	minSlowdown   = 200 * time.Millisecond

	// Failures have jumped when there are enough to be more than bad luck, at
	// several times the share before.
	minServerErrors    = 5
	minServerErrorPct  = 5
	minServerErrGrowth = 3
)

// checkRequests judges each service whose logs have requests. asOf says how old
// the logs are, if that needs saying.
func (r *Report) checkRequests(h *Host, asOf string) {
	id := h.Status.Host.ID
	for i := range h.Requests {
		s := &h.Requests[i]
		what := s.Service + " routes"
		if s.Unread != "" {
			r.Unchecked = append(r.Unchecked, Unchecked{Host: id, What: what, Why: s.Unread})
			continue
		}
		routes := s.Recent.Routes()
		if len(routes) == 0 {
			r.Unchecked = append(r.Unchecked, Unchecked{Host: id, What: what,
				Why: fmt.Sprintf("no requests in the last %s", span(RequestsRecent))})
			continue
		}

		var found []Problem
		var recent, earlier failures
		tooFew, failing := 0, false
		for _, now := range routes {
			recent.add(now)
			before := s.Earlier.Route(now)
			if before == nil || now.Requests() < minRecentRequests || before.Requests() < minEarlierRequests {
				tooFew++
				continue
			}
			key := strings.TrimSpace(now.Method + " " + now.Path)
			subject := s.Service + " " + key
			if slower(now, before) {
				found = append(found, newProblem(KindSlowRoute, grade.Warn, id, subject, subject,
					fmt.Sprintf("usually takes %s over the last %s (%d requests), against %s in the %s before",
						took(now.Quantile(0.5)), span(RequestsRecent), now.Requests(), took(before.Quantile(0.5)), span(RequestsEarlier))))
			}
			var a, b failures
			a.add(now)
			b.add(before)
			if a.jumpedFrom(b) {
				failing = true
				found = append(found, routeErrors(id, subject, a, b))
			}
		}
		for _, route := range s.Earlier.Routes() {
			earlier.add(route)
		}
		// Failures spread thinly over many routes are only seen together.
		if !failing && recent.jumpedFrom(earlier) {
			found = append(found, routeErrors(id, s.Service, recent, earlier))
		}
		for i := range found {
			found[i].Detail += asOf
		}
		r.Problems = append(r.Problems, found...)
		compared := len(routes) - tooFew
		fine := len(found) == 0 && compared > 0
		if fine {
			r.Checked = append(r.Checked, Checked{id, what, requestsChecked(recent, compared, len(routes)) + asOf})
		}
		if tooFew > 0 {
			r.Unchecked = append(r.Unchecked, Unchecked{Host: id, What: what, Routine: fine, Why: fmt.Sprintf("%d of the %d used in the last %s had too few requests to compare with the %s before",
				tooFew, len(routes), span(RequestsRecent), span(RequestsEarlier))})
		}
	}
}

func slower(now, before *requests.Route) bool {
	median, usual := now.Quantile(0.5), before.Quantile(0.5)
	return median > before.Quantile(0.95) && median >= minSlowGrowth*usual && median-usual >= minSlowdown
}

type failures struct{ failed, of int }

func (f *failures) add(r *requests.Route) {
	f.failed += r.ServerErrors
	f.of += r.Requests()
}

func (f failures) pct() float64 { return 100 * float64(f.failed) / float64(f.of) }

func (f failures) jumpedFrom(before failures) bool {
	return f.failed >= minServerErrors && f.pct() >= minServerErrorPct &&
		f.of >= minRecentRequests && before.of >= minEarlierRequests &&
		f.pct() >= minServerErrGrowth*before.pct()
}

func routeErrors(host, subject string, now, before failures) Problem {
	return newProblem(KindRouteErrors, grade.Warn, host, subject, subject,
		fmt.Sprintf("%d of %d requests failed (5xx) in the last %s, against %d of %d in the %s before",
			now.failed, now.of, span(RequestsRecent), before.failed, before.of, span(RequestsEarlier)))
}

func took(d time.Duration) string {
	if d >= time.Second {
		return fmt.Sprintf("%.1fs", d.Seconds())
	}
	return fmt.Sprintf("%dms", d.Milliseconds())
}
