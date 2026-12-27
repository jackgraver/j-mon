package view

import (
	"cmp"
	"fmt"
	"io"
	"slices"
	"strconv"
	"time"

	"j-mon/internal/logs/requests"
)

// RequestRoutes renders the routes found in request logs, slowest first.
// Those with fewer than minRequests are only counted: the p95 of a few
// requests is the slowest of them, which says little of the route.
func RequestRoutes(w io.Writer, tally *requests.Tally, minRequests int, o Options) error {
	o = o.normalise()
	p := palette{enabled: o.Color}

	var routes []*requests.Route
	services := map[string]bool{}
	total, few, fewFailing := 0, 0, 0
	for _, r := range tally.Routes() {
		total += r.Requests()
		if r.Requests() < minRequests {
			few++
			if r.ServerErrors > 0 {
				fewFailing++
			}
			continue
		}
		routes = append(routes, r)
		services[r.Service] = true
	}
	slices.SortFunc(routes, func(a, b *requests.Route) int {
		return cmp.Or(cmp.Compare(b.Quantile(0.95), a.Quantile(0.95)), cmp.Compare(b.Requests(), a.Requests()),
			cmp.Compare(a.Service, b.Service), cmp.Compare(a.Path, b.Path), cmp.Compare(a.Method, b.Method))
	})

	const minute = "2006-01-02 15:04"
	if _, err := fmt.Fprintf(w, "%s  %s\n\n", p.bold(plural(total, "HTTP request")),
		p.dim(tally.Oldest.Local().Format(minute)+" to "+tally.Newest.Local().Format(minute))); err != nil {
		return err
	}

	if len(routes) > 0 {
		cols := []col{{"METHOD", alignLeft}, {"ROUTE", alignLeft}, {"REQS", alignRight}, {"P50", alignRight},
			{"P95", alignRight}, {"MAX", alignRight}, {"IN DB", alignRight}, {"4XX", alignRight}, {"5XX", alignRight}}
		if len(services) > 1 {
			cols = slices.Insert(cols, 0, col{"SERVICE", alignLeft})
		}
		t := newTable(2, cols...)
		for _, r := range routes {
			var cells []string
			if len(services) > 1 {
				cells = append(cells, oneLine(r.Service))
			}
			db := p.dim(placeholder)
			if share, ok := r.DBShare(); ok {
				db = humanPct(share * 100)
			}
			failed := countOrDim(p, r.ServerErrors)
			if r.ServerErrors > 0 {
				failed = p.forErrorPct(100*float64(r.ServerErrors)/float64(r.Requests()), failed)
			}
			t.add(append(cells, textOrDash(p, r.Method), oneLine(r.Path), strconv.Itoa(r.Requests()),
				tookCell(r.Quantile(0.5)), tookCell(r.Quantile(0.95)), tookCell(r.Quantile(1)),
				db, countOrDim(p, r.ClientErrors), failed)...)
		}
		if err := t.render(w, p); err != nil {
			return err
		}
	}

	if few == 0 {
		return nil
	}
	left := fmt.Sprintf("Left out %s with fewer than %s", plural(few, "route"), plural(minRequests, "request"))
	if fewFailing > 0 {
		left += fmt.Sprintf(", %d of them with a 5xx", fewFailing)
	}
	if len(routes) > 0 {
		left = "\n" + left
	}
	_, err := fmt.Fprintln(w, p.dim(left+"; -min 1 shows all."))
	return err
}

func countOrDim(p palette, n int) string {
	if n == 0 {
		return p.dim("0")
	}
	return strconv.Itoa(n)
}

func tookCell(d time.Duration) string { return humanSeconds(d.Seconds()) }
