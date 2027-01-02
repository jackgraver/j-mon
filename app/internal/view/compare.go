package view

import (
	"cmp"
	"fmt"
	"io"
	"math"
	"slices"
	"strconv"
	"time"

	"j-mon/internal/logs/requests"
)

// routeChange is a row of ComparedRoutes.
type routeChange struct {
	requests.Compared
	// route is whichever side there is, for its names.
	route *requests.Route
	// enough is whether both sides have the requests to be compared.
	enough bool
}

// p95 is how much longer the slowest requests take than before.
func (c *routeChange) p95() time.Duration {
	return c.After.Quantile(0.95) - c.Before.Quantile(0.95)
}

// ComparedRoutes renders each route before and after a time, those whose p95
// changed most first. A route with fewer than minRequests on one side is
// listed without a change, and with fewer on both is only counted.
func ComparedRoutes(w io.Writer, split *requests.Split, minRequests int, o Options) error {
	o = o.normalise()
	p := palette{enabled: o.Color}

	var rows []routeChange
	services := map[string]bool{}
	few, fewFailing := 0, 0
	for _, c := range split.Routes() {
		before, after := requestsTo(c.Before), requestsTo(c.After)
		if max(before, after) < minRequests {
			few++
			if serverErrors(c.Before)+serverErrors(c.After) > 0 {
				fewFailing++
			}
			continue
		}
		row := routeChange{c, cmp.Or(c.After, c.Before), min(before, after) >= max(1, minRequests)}
		rows = append(rows, row)
		services[row.route.Service] = true
	}
	slices.SortFunc(rows, func(a, b routeChange) int {
		if a.enough != b.enough {
			if a.enough {
				return -1
			}
			return 1
		}
		byChange := 0
		if a.enough {
			byChange = cmp.Compare(b.p95().Abs(), a.p95().Abs())
		}
		return cmp.Or(byChange, cmp.Compare(a.route.Service, b.route.Service),
			cmp.Compare(a.route.Path, b.route.Path), cmp.Compare(a.route.Method, b.route.Method))
	})

	const minute = "2006-01-02 15:04"
	for _, side := range []struct {
		name  string
		tally *requests.Tally
	}{{"Before", &split.Before}, {"After", &split.After}} {
		total := 0
		for _, r := range side.tally.Routes() {
			total += r.Requests()
		}
		if _, err := fmt.Fprintf(w, "%s  %s  %s\n", padTo(side.name, len("Before"), alignLeft), p.bold(plural(total, "HTTP request")),
			p.dim(side.tally.Oldest.Local().Format(minute)+" to "+side.tally.Newest.Local().Format(minute))); err != nil {
			return err
		}
	}
	if _, err := fmt.Fprintln(w); err != nil {
		return err
	}

	if len(rows) > 0 {
		cols := []col{{"METHOD", alignLeft}, {"ROUTE", alignLeft}, {"REQS", alignRight},
			{"P50", alignRight}, {"CHANGE", alignRight}, {"P95", alignRight}, {"CHANGE", alignRight}, {"5XX", alignRight}}
		if len(services) > 1 {
			cols = slices.Insert(cols, 0, col{"SERVICE", alignLeft})
		}
		t := newTable(2, cols...)
		for i := range rows {
			c := &rows[i]
			var cells []string
			if len(services) > 1 {
				cells = append(cells, oneLine(c.route.Service))
			}
			cells = append(cells, textOrDash(p, c.route.Method), oneLine(c.route.Path),
				strconv.Itoa(requestsTo(c.Before))+" → "+strconv.Itoa(requestsTo(c.After)))
			for _, q := range []float64{0.5, 0.95} {
				cells = append(cells, sideCell(p, c.Before, q, minRequests)+" → "+sideCell(p, c.After, q, minRequests))
				if c.enough {
					cells = append(cells, changeCell(p, c.Before.Quantile(q), c.After.Quantile(q)))
				} else {
					cells = append(cells, p.dim("too few"))
				}
			}
			t.add(append(cells, failedCell(p, c.Before)+" → "+failedCell(p, c.After))...)
		}
		if err := t.render(w, p); err != nil {
			return err
		}
	}

	if few == 0 {
		return nil
	}
	left := fmt.Sprintf("Left out %s with fewer than %s on both sides", plural(few, "route"), plural(minRequests, "request"))
	if fewFailing > 0 {
		left += fmt.Sprintf(", %d of them with a 5xx", fewFailing)
	}
	if len(rows) > 0 {
		left = "\n" + left
	}
	_, err := fmt.Fprintln(w, p.dim(left+"; -min 1 shows all."))
	return err
}

func requestsTo(r *requests.Route) int {
	if r == nil {
		return 0
	}
	return r.Requests()
}

func serverErrors(r *requests.Route) int {
	if r == nil {
		return 0
	}
	return r.ServerErrors
}

// failedCell is coloured by the share that failed, since the two sides rarely
// have as many requests.
func failedCell(p palette, r *requests.Route) string {
	n := serverErrors(r)
	if n == 0 {
		return p.dim("0")
	}
	return p.forErrorPct(100*float64(n)/float64(r.Requests()), strconv.Itoa(n))
}

func sideCell(p palette, r *requests.Route, q float64, minRequests int) string {
	if n := requestsTo(r); n == 0 || n < minRequests {
		return p.dim(placeholder)
	}
	return tookCell(r.Quantile(q))
}

func changeCell(p palette, before, after time.Duration) string {
	if before == 0 {
		return p.dim(placeholder)
	}
	pct := math.Round(100 * (after.Seconds()/before.Seconds() - 1))
	if pct == 0 {
		return p.dim("0%")
	}
	return fmt.Sprintf("%+.0f%%", pct)
}
