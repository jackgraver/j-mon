package problems

import (
	"fmt"
	"time"

	"j-mon/internal/protocol"
)

// Checked is a part of a host that was judged and found to be fine, with the
// figures that show it. A part with any problem, muted or not, has none.
type Checked struct {
	Host   string
	What   string
	Result string
}

// The functions below describe what a rule looked at, for a host in which it
// found no problem. unchecked is what that rule could not judge. They return
// "" if too much of it was.

func loadChecked(h *Host, unchecked []Unchecked) string {
	if len(unchecked) > 0 {
		return ""
	}
	var cpu, memory, swap []reading
	for i := range h.Status.Samples {
		s := &h.Status.Samples[i]
		if s.CPU.Derived {
			cpu = append(cpu, reading{s.At, s.CPU.BusyPct})
		}
		memory = append(memory, reading{s.At, s.MemPct()})
		if s.SwapTotalBytes > 0 {
			swap = append(swap, reading{s.At, s.SwapPct()})
		}
	}
	typical := func(readings []reading) float64 {
		window, _ := recent(readings)
		values := make([]float64, len(window))
		for i, r := range window {
			values[i] = r.value
		}
		return median(values)
	}
	out := fmt.Sprintf("CPU %.0f%%, memory %.0f%%", typical(cpu), typical(memory))
	if len(swap) > 0 {
		out += fmt.Sprintf(", swap %.0f%%", typical(swap))
	}
	return out + fmt.Sprintf(" over the last %s", span(loadWindow))
}

func disksChecked(h *Host, unchecked []Unchecked) string {
	current := h.Status.Latest().Filesystems
	if len(current) == 0 {
		return ""
	}
	fullest := current[0]
	for _, fs := range current {
		if fs.BytesPct() > fullest.BytesPct() {
			fullest = fs
		}
	}
	out := fmt.Sprintf("fullest is %s at %.0f%%", fullest.MountPoint, fullest.BytesPct())
	if len(unchecked) == 0 {
		out += ", none about to fill up"
	}
	return out
}

func servicesChecked(h *Host, _ []Unchecked) string {
	list := h.Status.CurrentServices()
	if list == nil || len(list.Services) == 0 {
		return ""
	}
	running := 0
	for i := range list.Services {
		if list.Services[i].State == protocol.StateRunning {
			running++
		}
	}
	out := fmt.Sprintf("%d of %d running", running, len(list.Services))
	if running == len(list.Services) {
		out = fmt.Sprintf("all %d running", running)
	}
	if h.ServicesUnread != "" {
		return out
	}

	newest := h.Status.Latest().At
	var starts uint64
	covered := time.Duration(0)
	for _, series := range h.Services {
		past := within(series.Readings, newest.Add(-ServiceWindow))
		starts += countRestarts(past).starts
		if len(past) > 0 {
			covered = max(covered, newest.Sub(past[len(past)-1].At))
		}
	}
	if covered < ServiceWindow*9/10 {
		return out // Too new to say anything about the last hour.
	}
	if starts > 0 {
		return out + fmt.Sprintf(", %s in the last hour", counted(starts, "restart"))
	}
	return out + ", no restarts in the last hour"
}

func networkChecked(h *Host, _ []Unchecked) string {
	tallies := h.Status.NetTallies(netWindow)
	if len(tallies) == 0 {
		return ""
	}
	var errors, dropped uint64
	for _, t := range tallies {
		errors += t.Errors
		dropped += t.Dropped
	}
	over := span(coverage(h.Status.Samples, netWindow))
	if errors+dropped == 0 {
		return "no errors or dropped packets in the last " + over
	}
	return fmt.Sprintf("%s and %s in the last %s, too few to matter",
		counted(errors, "error"), counted(dropped, "dropped packet"), over)
}

func logsChecked(h *Host, unchecked []Unchecked) string {
	if h.Logs == nil || len(unchecked) > 0 {
		return ""
	}
	recent, usual := 0, 0.0
	for _, s := range h.Logs.Services {
		recent += s.Recent
		usual += usualErrors(s, h.Logs.Earlier)
	}
	if recent == 0 {
		return "no errors in the last " + span(LogRecent)
	}
	return fmt.Sprintf("%s in the last %s, against %.0f in the same time before", counted(recent, "error"), span(LogRecent), usual)
}

func agentChecked(h *Host, unchecked []Unchecked) string {
	if h.Status.Latest().Agent == nil || len(h.AgentChanges) == 0 || len(unchecked) > 0 {
		return ""
	}
	return "no samples lost in the last " + span(AgentWindow)
}

// requestsChecked describes a service of whose routes some could be compared.
func requestsChecked(now failures, compared, routes int) string {
	out := fmt.Sprintf("%d of %s failed (5xx) in the last %s; ", now.failed, counted(now.of, "request"), span(RequestsRecent))
	if compared == routes {
		return out + fmt.Sprintf("none of its %s got worse", counted(routes, "route"))
	}
	return out + fmt.Sprintf("none of the %s busy enough to compare got worse (%d were too quiet)", counted(compared, "route"), routes-compared)
}

// collectingHasProblem is whether any problem says that samples of host may be
// missing, which its agent does not know of.
func (r *Report) collectingHasProblem(host string) bool {
	for i := range r.Problems {
		if p := &r.Problems[i]; p.Host == host && (p.Kind == KindGap || p.Kind == KindPulls) {
			return true
		}
	}
	return false
}

// SeenHost is a host whose present state is known.
type SeenHost struct {
	ID string
	// At is when its newest sample was received.
	At time.Time
}

func seenHosts(fresh []*Host) []SeenHost {
	out := make([]SeenHost, len(fresh))
	for i, h := range fresh {
		out[i] = SeenHost{h.Status.Host.ID, h.Status.LastSeen}
	}
	return out
}
