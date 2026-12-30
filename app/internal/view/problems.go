package view

import (
	"fmt"
	"io"
	"strings"
	"unicode"

	"j-mon/internal/problems"
)

type ProblemOptions struct {
	// LogsRead is whether the hosts' logs were asked for.
	LogsRead bool
	// ShowMuted lists the muted problems rather than only counting them.
	ShowMuted bool
}

// Problems renders what is wrong across every host, worst first, short bursts
// of errors, what is muted, and what could not be checked.
func Problems(w io.Writer, r problems.Report, show ProblemOptions, o Options) error {
	o = o.normalise()
	p := palette{enabled: o.Color}

	if r.Seen+r.Unseen == 0 {
		_, err := fmt.Fprintln(w, "No server has sent samples yet, so nothing was checked.")
		return err
	}

	if len(r.Problems) > 0 {
		if err := problemTable(p, r.Problems, o).render(w, p); err != nil {
			return err
		}
		if _, err := fmt.Fprintln(w); err != nil {
			return err
		}
	}

	if _, err := fmt.Fprintln(w, verdict(p, &r, o)); err != nil {
		return err
	}

	if err := renderBursts(w, p, r.Bursts, o); err != nil {
		return err
	}

	if err := renderMuted(w, p, r.Muted, show.ShowMuted, o); err != nil {
		return err
	}

	if err := renderChecked(w, p, &r); err != nil {
		return err
	}
	if err := renderUnchecked(w, p, notRoutine(r.Unchecked)); err != nil {
		return err
	}
	if !show.LogsRead {
		_, err := fmt.Fprintf(w, "\n%s\n", p.dim("Logs were not read. To check them for errors and slow or failing routes: j-mon problems -logs"))
		return err
	}
	return nil
}

// maxDetailed is how many servers can be checked before what is fine on each is
// only named: the figures would push the problems off the screen.
const maxDetailed = 3

// renderChecked lists what is fine.
func renderChecked(w io.Writer, p palette, r *problems.Report) error {
	if len(r.Checked) == 0 {
		return nil
	}
	if _, err := fmt.Fprintf(w, "\n%s\n", p.header("CHECKED, NO PROBLEMS")); err != nil {
		return err
	}
	if r.Seen > maxDetailed {
		t := newTable(2, col{"", alignLeft}, col{"", alignLeft})
		for _, h := range r.SeenHosts {
			var fine []string
			for _, c := range r.Checked {
				if c.Host == h.ID {
					fine = append(fine, oneLine(c.What))
				}
			}
			if len(fine) > 0 {
				t.add(oneLine(h.ID), strings.Join(fine, ", "))
			}
		}
		return t.render(w, p)
	}
	cols := []col{{"", alignLeft}, {"", alignLeft}}
	if r.Seen > 1 {
		cols = append(cols, col{"", alignLeft})
	}
	t := newTable(2, cols...)
	for _, c := range r.Checked {
		cells := []string{oneLine(c.What), oneLine(c.Result)}
		if r.Seen > 1 {
			cells = append([]string{oneLine(c.Host)}, cells...)
		}
		t.add(cells...)
	}
	return t.render(w, p)
}

func notRoutine(unchecked []problems.Unchecked) (out []problems.Unchecked) {
	for _, u := range unchecked {
		if !u.Routine {
			out = append(out, u)
		}
	}
	return out
}

func renderUnchecked(w io.Writer, p palette, unchecked []problems.Unchecked) error {
	if len(unchecked) == 0 {
		return nil
	}
	if _, err := fmt.Fprintf(w, "\n%s\n", p.header("NOT CHECKED")); err != nil {
		return err
	}
	t := newTable(2, col{"", alignLeft}, col{"", alignLeft}, col{"", alignLeft})
	for _, u := range unchecked {
		what := u.What
		if what == "" {
			what = p.forLevel(levelWarn, "everything")
		}
		t.add(oneLine(u.Host), what, p.dim(oneLine(u.Why)))
	}
	return t.render(w, p)
}

func problemTable(p palette, found []problems.Problem, o Options) *table {
	t := newTable(2, col{"", alignLeft}, col{"SERVER", alignLeft}, col{"WHAT", alignLeft},
		col{"PROBLEM", alignLeft}, col{"SINCE", alignLeft}, col{"ID", alignLeft})
	for i := range found {
		f := &found[i]
		t.add(p.forLevel(f.Severity, severityWord(f.Severity)), oneLine(f.Host), truncate(oneLine(f.Subject), 48),
			oneLine(f.Detail), problemSince(p, f, o), p.dim(problems.ShortID(f.ID)))
	}
	return t
}

func renderBursts(w io.Writer, p palette, bursts []problems.Problem, o Options) error {
	if len(bursts) == 0 {
		return nil
	}
	if _, err := fmt.Fprintf(w, "\n%s\n", p.header("RECENT BURSTS OF ERRORS")); err != nil {
		return err
	}
	t := newTable(2, col{"", alignLeft}, col{"", alignLeft}, col{"", alignLeft}, col{"", alignLeft}, col{"", alignLeft})
	for i := range bursts {
		b := &bursts[i]
		t.add(oneLine(b.Host), truncate(oneLine(b.Subject), 48), oneLine(b.Detail),
			p.dim("began ")+problemSince(p, b, o), p.dim(problems.ShortID(b.ID)))
	}
	return t.render(w, p)
}

func renderMuted(w io.Writer, p palette, muted []problems.Problem, list bool, o Options) error {
	if len(muted) == 0 {
		return nil
	}
	if !list {
		_, err := fmt.Fprintln(w, p.dim(fmt.Sprintf("%d muted; -all shows them.", len(muted))))
		return err
	}
	if _, err := fmt.Fprintf(w, "\n%s\n", p.header("MUTED")); err != nil {
		return err
	}
	return problemTable(p, muted, o).render(w, p)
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
func verdict(p palette, r *problems.Report, o Options) string {
	unseen := ""
	if r.Unseen > 0 {
		unseen = p.forLevel(levelWarn, plural(r.Unseen, "server")+" could not be checked")
	}
	if len(r.Problems) == 0 {
		nothing := "No problems"
		if len(r.Muted) > 0 {
			nothing = "No other problems"
		}
		switch {
		case r.Unseen == 0:
			return p.forLevel(levelOK, nothing+" on "+seenNames(r)) + dataAge(r, o) + "."
		case r.Seen == 0:
			return "Unknown: " + unseen + ", and no others are known."
		}
		return nothing + " on " + seenNames(r) + dataAge(r, o) + ", but " + unseen + "."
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

// seenNames is the servers whose state is known: by name if there are few.
func seenNames(r *problems.Report) string {
	if len(r.SeenHosts) == 0 || len(r.SeenHosts) > maxDetailed {
		return plural(r.Seen, "server")
	}
	names := make([]string, len(r.SeenHosts))
	for i, h := range r.SeenHosts {
		names[i] = oneLine(h.ID)
	}
	return strings.Join(names, ", ")
}

// dataAge is how old the readings behind the verdict are, going by the server
// heard from least recently.
func dataAge(r *problems.Report, o Options) string {
	if len(r.SeenHosts) == 0 {
		return ""
	}
	oldest := r.SeenHosts[0].At
	for _, h := range r.SeenHosts {
		if h.At.Before(oldest) {
			oldest = h.At
		}
	}
	return " as of " + relAge(o.Now.Sub(oldest)) + " ago"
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
