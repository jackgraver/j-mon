package view

import (
	"fmt"
	"io"
	"strings"
	"unicode"

	"j-mon/internal/problems"
)

// Problems renders what is wrong across every host, worst first, and what
// could not be checked. logsRead is whether the hosts' logs were asked for.
func Problems(w io.Writer, r problems.Report, logsRead bool, o Options) error {
	o = o.normalise()
	p := palette{enabled: o.Color}

	if r.Seen+r.Unseen == 0 {
		_, err := fmt.Fprintln(w, "No server has sent samples yet, so nothing was checked.")
		return err
	}

	if len(r.Problems) > 0 {
		t := newTable(2, col{"", alignLeft}, col{"SERVER", alignLeft}, col{"WHAT", alignLeft},
			col{"PROBLEM", alignLeft}, col{"SINCE", alignLeft})
		for i := range r.Problems {
			f := &r.Problems[i]
			t.add(p.forLevel(f.Severity, severityWord(f.Severity)), oneLine(f.Host), truncate(oneLine(f.Subject), 48),
				oneLine(f.Detail), problemSince(p, f, o))
		}
		if err := t.render(w, p); err != nil {
			return err
		}
		if _, err := fmt.Fprintln(w); err != nil {
			return err
		}
	}

	if _, err := fmt.Fprintln(w, verdict(p, &r)); err != nil {
		return err
	}

	if len(r.Unchecked) > 0 {
		if _, err := fmt.Fprintf(w, "\n%s\n", p.header("NOT CHECKED")); err != nil {
			return err
		}
		t := newTable(2, col{"", alignLeft}, col{"", alignLeft}, col{"", alignLeft})
		for _, u := range r.Unchecked {
			what := u.What
			if what == "" {
				what = p.forLevel(levelWarn, "everything")
			}
			t.add(oneLine(u.Host), what, p.dim(oneLine(u.Why)))
		}
		if err := t.render(w, p); err != nil {
			return err
		}
	}
	if !logsRead {
		_, err := fmt.Fprintf(w, "\n%s\n", p.dim("Logs were not read; -logs looks in them for rising errors and slow or failing routes."))
		return err
	}
	return nil
}

func severityWord(l level) string {
	if l == levelCrit {
		return "CRIT"
	}
	return "warn"
}

func problemSince(p palette, f *problems.Problem, o Options) string {
	if f.Since.IsZero() {
		return p.dim(placeholder)
	}
	age := relAge(o.Now.Sub(f.Since)) + " ago"
	if f.OrEarlier {
		return "over " + age
	}
	return age
}

// verdict sums up in one line. It only says that nothing is wrong of hosts
// that were seen, and names any that weren't in the same breath.
func verdict(p palette, r *problems.Report) string {
	unseen := ""
	if r.Unseen > 0 {
		unseen = p.forLevel(levelWarn, plural(r.Unseen, "server")+" could not be checked")
	}
	if len(r.Problems) == 0 {
		switch {
		case r.Unseen == 0:
			return p.forLevel(levelOK, "Nothing wrong") + " on " + plural(r.Seen, "server") + "."
		case r.Seen == 0:
			return "Unknown: " + unseen + ", and no others are known."
		}
		return "Nothing wrong on the " + plural(r.Seen, "server") + " checked, but " + unseen + "."
	}
	var crit, warn int
	for i := range r.Problems {
		if r.Problems[i].Severity == levelCrit {
			crit++
		} else {
			warn++
		}
	}
	parts := []string{plural(len(r.Problems), "problem")}
	if crit > 0 {
		parts = append(parts, p.forLevel(levelCrit, fmt.Sprintf("%d critical", crit)))
	}
	if warn > 0 {
		parts = append(parts, p.forLevel(levelWarn, plural(warn, "warning")))
	}
	parts = append(parts, plural(r.Seen, "server")+" checked")
	if unseen != "" {
		parts = append(parts, unseen)
	}
	return strings.Join(parts, "  ·  ")
}

// oneLine drops control characters from text a host or ssh supplied, which
// could otherwise break the table or drive the terminal.
func oneLine(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
}
