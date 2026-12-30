package view

import (
	"fmt"
	"io"
	"slices"
	"strings"
	"unicode"

	"j-mon/internal/grade"
	"j-mon/internal/problems"
)

type ProblemOptions struct {
	// CanPull is whether the samples come from this computer's database, which
	// -pull brings up to date.
	CanPull bool
	// ShowMuted lists the muted problems rather than only counting them.
	ShowMuted bool
	// Server is the one the check was limited to, if any.
	Server string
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

	unchecked := notRoutine(r.Unchecked)
	summary := show.Server == "" && r.Seen+r.Unseen > 1
	if summary {
		if err := renderServers(w, p, &r, unchecked, o); err != nil {
			return err
		}
		// The rest are named in the summary.
		unchecked = slices.DeleteFunc(unchecked, func(u problems.Unchecked) bool { return u.What != "" && isSeen(&r, u.Host) })
	} else if err := renderChecked(w, p, r.Checked); err != nil {
		return err
	}
	if err := renderUnchecked(w, p, unchecked); err != nil {
		return err
	}

	command := "j-mon problems"
	if show.Server != "" {
		command += " " + oneLine(show.Server)
	}
	var hints []string
	if summary {
		hints = append(hints, "For the figures of one server: "+command+" <server>")
	}
	switch {
	case r.Old > 0 && show.CanPull:
		hints = append(hints, "To bring this up to date: "+command+" -pull")
	case r.Seen+r.Old > 0 && r.LogsAt.IsZero():
		hints = append(hints, "Logs were not read. To check them for errors and slow or failing routes: "+command+" -logs")
	case !r.LogsAt.IsZero() && o.Now.Sub(r.LogsAt) > grade.StaleAfter:
		hints = append(hints, "Logs were last read "+relAge(o.Now.Sub(r.LogsAt))+" ago. To read them again: "+command+" -logs")
	}
	if len(hints) == 0 {
		return nil
	}
	_, err := fmt.Fprintf(w, "\n%s\n", p.dim(strings.Join(hints, "\n")))
	return err
}

// renderChecked lists what is fine on one server, with the figures.
func renderChecked(w io.Writer, p palette, checked []problems.Checked) error {
	if len(checked) == 0 {
		return nil
	}
	if _, err := fmt.Fprintf(w, "\n%s\n", p.header("CHECKED, NO PROBLEMS")); err != nil {
		return err
	}
	t := newTable(2, col{"", alignLeft}, col{"", alignLeft})
	for _, c := range checked {
		t.add(oneLine(c.What), oneLine(c.Result))
	}
	return t.render(w, p)
}

// renderServers sums up each server that was seen in a line, so that many of
// them don't push the problems off the screen.
func renderServers(w io.Writer, p palette, r *problems.Report, unchecked []problems.Unchecked, o Options) error {
	if len(r.SeenHosts) == 0 {
		return nil
	}
	if _, err := fmt.Fprintln(w); err != nil {
		return err
	}
	t := newTable(2, col{"SERVER", alignLeft}, col{"FOUND", alignLeft}, col{"AS OF", alignLeft}, col{"FINE", alignLeft}, col{"NOT CHECKED", alignLeft})
	for _, h := range r.SeenHosts {
		worst, count := levelOK, 0
		for i := range r.Problems {
			if r.Problems[i].Host == h.ID {
				worst, count = max(worst, r.Problems[i].Severity), count+1
			}
		}
		found := "no problems"
		if count > 0 {
			found = plural(count, "problem")
		}
		var fine, not []string
		for _, c := range r.Checked {
			if c.Host == h.ID {
				fine = append(fine, oneLine(c.What))
			}
		}
		for _, u := range unchecked {
			if u.Host == h.ID {
				not = append(not, oneLine(u.What))
			}
		}
		t.add(oneLine(h.ID), p.forLevel(worst, found), relAge(o.Now.Sub(h.At))+" ago",
			textOrDash(p, strings.Join(fine, ", ")), textOrDash(p, strings.Join(not, ", ")))
	}
	return t.render(w, p)
}

func isSeen(r *problems.Report, host string) bool {
	return slices.ContainsFunc(r.SeenHosts, func(h problems.SeenHost) bool { return h.ID == host })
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
	if n := r.Unseen - r.Old; n > 0 {
		unseen = p.forLevel(levelWarn, plural(n, "server")+" could not be checked")
	}
	if len(r.Problems) == 0 {
		nothing := "No problems"
		if len(r.Muted) > 0 {
			nothing = "No other problems"
		}
		switch {
		case unseen == "" && r.Old > 0:
			return nothing + " on " + seenNames(r) + dataAge(r, o) + "."
		case unseen == "":
			return p.forLevel(levelOK, nothing+" on "+seenNames(r)) + dataAge(r, o) + "."
		case r.Seen+r.Old == 0:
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
	parts = append(parts, plural(r.Seen+r.Old, "server")+" checked"+dataAge(r, o))
	if unseen != "" {
		parts = append(parts, unseen)
	}
	return strings.Join(parts, "  ·  ")
}

// maxNamed is how many servers the verdict names rather than counts.
const maxNamed = 3

// seenNames is the servers whose state is known: by name if there are few.
func seenNames(r *problems.Report) string {
	if len(r.SeenHosts) == 0 || len(r.SeenHosts) > maxNamed {
		return plural(r.Seen+r.Old, "server")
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
