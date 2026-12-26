package view

import (
	"fmt"
	"io"
	"strings"

	"j-mon/internal/protocol"
	"j-mon/internal/query"
)

// maxServiceFlags is how many troubled services the overview names before
// it only counts them.
const maxServiceFlags = 3

// currentServices is the host's service list if it describes the latest
// sample. An older one is what the host used to run, not a finding.
func currentServices(h *query.HostStatus) *query.ServiceList {
	latest := h.Latest()
	if h.Services == nil || latest == nil || h.Services.At.Before(latest.At) {
		return nil
	}
	return h.Services
}

type serviceFinding struct {
	level level
	text  string
}

// serviceFindings is what is wrong with a host's services, worst first.
func serviceFindings(h *query.HostStatus) []serviceFinding {
	list := currentServices(h)
	if list == nil {
		return nil
	}
	label := serviceLabels(list)
	var crit, warn []serviceFinding
	for i := range list.Gone {
		crit = append(crit, serviceFinding{levelCrit, label(&list.Gone[i]) + " down"})
	}
	for i := range list.Services {
		s := &list.Services[i]
		if problem := s.Problem(); problem != query.ServiceOK {
			crit = append(crit, serviceFinding{levelCrit, label(s) + " " + string(problem)})
			continue
		}
		if n := list.RecentRestarts[s.Key]; n > 0 {
			text := label(s) + " restarted"
			if n > 1 {
				text += fmt.Sprintf(" x%d", n)
			}
			warn = append(warn, serviceFinding{levelWarn, text})
		}
		if s.OOMKillsDelta != nil && *s.OOMKillsDelta > 0 {
			warn = append(warn, serviceFinding{levelWarn, label(s) + " out of memory"})
		}
	}
	return append(crit, warn...)
}

func serviceLevel(h *query.HostStatus) level {
	out := levelOK
	for _, f := range serviceFindings(h) {
		out = worst(out, f.level)
	}
	return out
}

func serviceFlags(p palette, h *query.HostStatus) []string {
	var out []string
	findings := serviceFindings(h)
	for i, f := range findings {
		if i == maxServiceFlags {
			out = append(out, p.forLevel(f.level, fmt.Sprintf("+%d more", len(findings)-i)))
			break
		}
		out = append(out, p.forLevel(f.level, f.text))
	}
	return out
}

// serviceLabels names services as the logs do, adding the container's own
// name where that is shared.
func serviceLabels(list *query.ServiceList) func(*query.Service) string {
	uses := map[string]int{}
	for _, group := range [][]query.Service{list.Services, list.Gone} {
		for i := range group {
			uses[group[i].Name]++
		}
	}
	return func(s *query.Service) string {
		if uses[s.Name] > 1 && s.Container != "" && s.Container != s.Name {
			return s.Name + " (" + s.Container + ")"
		}
		return s.Name
	}
}

func detailServices(w io.Writer, h *query.HostStatus, o Options, p palette) error {
	list := h.Services
	if list == nil {
		return nil
	}
	head := "containers and systemd services"
	if currentServices(h) == nil {
		head = fmt.Sprintf("as of %s ago: newer samples do not say", relAge(o.Now.Sub(list.At)))
	}
	if _, err := fmt.Fprintf(w, "\n%s %s\n", p.header("SERVICES"), p.dim(head)); err != nil {
		return err
	}
	if len(list.Services)+len(list.Gone) == 0 {
		_, err := fmt.Fprintf(w, "%s\n", p.dim("  none running"))
		return err
	}

	t := newTable(2,
		col{"SERVICE", alignLeft},
		col{"STATE", alignLeft},
		col{"SINCE", alignRight},
		col{"CPU%", alignRight},
		col{"MEM", alignRight},
		col{"LIMIT", alignRight},
		col{"RESTARTS", alignRight},
		col{"KIND", alignLeft},
	)
	label := serviceLabels(list)
	for i := range list.Gone {
		s := &list.Gone[i]
		t.add(truncate(label(s), 48), p.forLevel(levelCrit, "gone"), relAge(o.Now.Sub(s.At)),
			p.dim(placeholder), p.dim(placeholder), p.dim(placeholder), p.dim(placeholder), p.dim(string(s.Kind)))
	}
	for i := range list.Services {
		s := &list.Services[i]
		t.add(
			truncate(label(s), 48),
			serviceState(p, s),
			serviceSince(p, s, o),
			orDash(p, s.CPUPct, func(v float64) string { return fmt.Sprintf("%.1f", v) }),
			orDash(p, s.MemBytes, humanBytes),
			serviceLimit(p, s),
			serviceRestarts(p, s, list.RecentRestarts[s.Key]),
			p.dim(string(s.Kind)),
		)
	}
	if err := t.render(w, p); err != nil {
		return err
	}
	_, err := fmt.Fprintf(w, "%s\n", p.dim("CPU% is a share of one core. — is unknown; for LIMIT it is also none, and systemd's restart count cannot be read."))
	return err
}

func orDash[T any](p palette, v *T, format func(T) string) string {
	if v == nil {
		return p.dim(placeholder)
	}
	return format(*v)
}

func serviceState(p palette, s *query.Service) string {
	if s.State == protocol.StateUnknown {
		return p.dim("unknown")
	}
	text := string(s.State)
	var notes []string
	if s.ExitCode != nil {
		notes = append(notes, fmt.Sprintf("%d", *s.ExitCode))
	}
	if s.StoppedByUser {
		notes = append(notes, "stopped by hand")
	}
	if len(notes) > 0 {
		text += " (" + strings.Join(notes, ", ") + ")"
	}
	switch {
	case s.Problem() != query.ServiceOK:
		return p.forLevel(levelCrit, text)
	case s.State == protocol.StateRunning:
		return p.forLevel(levelOK, text)
	default:
		return p.dim(text)
	}
}

// serviceSince is how long ago the service entered its state.
func serviceSince(p palette, s *query.Service, o Options) string {
	since := s.StartedAt
	if s.FinishedAt != nil {
		since = s.FinishedAt
	}
	if since == nil {
		return p.dim(placeholder)
	}
	return relAge(o.Now.Sub(*since))
}

func serviceLimit(p palette, s *query.Service) string {
	if s.MemLimitBytes == nil {
		return p.dim(placeholder)
	}
	text := humanBytes(*s.MemLimitBytes)
	if s.MemBytes == nil || *s.MemLimitBytes == 0 {
		return text
	}
	pct := float64(*s.MemBytes) / float64(*s.MemLimitBytes) * 100
	return p.forLevel(levelFor(pct), humanPct(pct)) + p.dim(" of "+text)
}

func serviceRestarts(p palette, s *query.Service, recent uint64) string {
	switch {
	case s.Restarts == nil && recent == 0:
		return p.dim(placeholder)
	case s.Restarts == nil:
		return p.forLevel(levelWarn, fmt.Sprintf("(+%d)", recent))
	default:
		return counterCell(p, *s.Restarts, recent)
	}
}
