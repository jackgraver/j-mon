package problems

import (
	"fmt"
	"slices"
	"time"

	"j-mon/internal/grade"
	"j-mon/internal/query"
)

const (
	// loadWindow is how long a load must last to be a problem. A build or a
	// backup is shorter than this, or is worth knowing about.
	loadWindow = 10 * time.Minute

	// loadShare is how much of loadWindow has to be over the threshold, so
	// that a dip does not hide a saturated host nor a few spikes condemn an
	// idle one.
	loadShare = 0.8

	minLoadReadings = 5
)

// reading is one value at one moment. Slices of them are newest first.
type reading struct {
	at    time.Time
	value float64
}

// recent returns the readings within loadWindow of the newest, and whether
// they cover enough of it to judge.
func recent(readings []reading) ([]reading, bool) {
	if len(readings) == 0 {
		return nil, false
	}
	from := readings[0].at.Add(-loadWindow)
	n := 0
	for n < len(readings) && !readings[n].at.Before(from) {
		n++
	}
	window := readings[:n]
	covered := window[0].at.Sub(window[n-1].at)
	return window, n >= minLoadReadings && covered.Seconds() >= loadShare*loadWindow.Seconds()
}

// sustained grades the level a value held for loadShare of the window. The
// figure is the window's median, which is never below that level's
// threshold. It is grade.OK if there are too few readings.
func sustained(readings []reading, scale func(float64) grade.Level) (level grade.Level, figure float64, since time.Time, orEarlier bool) {
	window, enough := recent(readings)
	if !enough {
		return grade.OK, 0, time.Time{}, false
	}
	values := make([]float64, len(window))
	for i, r := range window {
		values[i] = r.value
	}
	slices.Sort(values)
	level = scale(values[int(float64(len(values))*(1-loadShare))])
	if level == grade.OK {
		return level, 0, time.Time{}, false
	}
	since, orEarlier = began(readings, func(v float64) bool { return scale(v) != grade.OK })
	return level, values[len(values)/2], since, orEarlier
}

// began finds when the current run of bad readings started, looking past
// single good ones, and whether it reaches back to the oldest reading.
func began(readings []reading, bad func(float64) bool) (since time.Time, orEarlier bool) {
	good := 0
	for _, r := range readings {
		if bad(r.value) {
			since, good = r.at, 0
			continue
		}
		if good++; good > 1 {
			return since, false
		}
	}
	return since, true
}

// load finds sustained pressure on the host's CPU, memory and swap.
func load(h *Host) (found []Problem, unchecked []Unchecked) {
	id := h.Status.Host.ID
	var busy, steal, iowait, memory, swap []reading
	for i := range h.Status.Samples {
		s := &h.Status.Samples[i]
		if s.CPU.Derived {
			busy = append(busy, reading{s.At, s.CPU.BusyPct})
			steal = append(steal, reading{s.At, s.CPU.StealPct})
			iowait = append(iowait, reading{s.At, s.CPU.IowaitPct})
		}
		if s.MemTotalBytes > 0 {
			memory = append(memory, reading{s.At, s.MemPct()})
		}
		if s.SwapTotalBytes > 0 {
			swap = append(swap, reading{s.At, s.SwapPct()})
		}
	}

	for _, signal := range []struct {
		kind     Kind
		subject  string
		detail   string
		readings []reading
		scale    func(float64) grade.Level
	}{
		{KindCPU, "CPU", "%.0f%% busy", busy, grade.Utilisation},
		{KindSteal, "CPU", "%.0f%% stolen by the hypervisor for other guests", steal, grade.Steal},
		{KindIowait, "CPU", "%.0f%% waiting for storage", iowait, grade.Iowait},
		{KindMemory, "memory", "%.0f%% used", memory, grade.Utilisation},
		{KindSwap, "swap", "%.0f%% used", swap, grade.Utilisation},
	} {
		level, figure, since, orEarlier := sustained(signal.readings, signal.scale)
		if level == grade.OK {
			continue
		}
		p := newProblem(signal.kind, level, id, "", signal.subject, fmt.Sprintf(signal.detail, figure))
		p.Since, p.OrEarlier = since, orEarlier
		found = append(found, p)
	}

	for _, needed := range []struct {
		what     string
		readings []reading
	}{{"CPU", busy}, {"memory", memory}} {
		if _, enough := recent(needed.readings); !enough {
			unchecked = append(unchecked, Unchecked{id, needed.what,
				fmt.Sprintf("needs readings over the last %s", span(loadWindow))})
		}
	}
	return found, unchecked
}

const (
	netWindow = 15 * time.Minute

	// Errors only need to be more than a blip. Drops are ordinary: a healthy
	// card on a home network drops one a second for years (broadcasts the
	// kernel has no use for), which can be a quarter of an idle host's
	// traffic. So they need a rate as well as a share.
	minNetErrors   = 10
	minDropsPerSec = 5
	minDropShare   = 0.001
)

// network finds interfaces whose error counters keep moving.
func network(h *Host) (found []Problem, _ []Unchecked) {
	type tally struct {
		errors, dropped uint64
		packets, secs   float64
		moved           int
		since           time.Time
	}
	ifaces := map[string]*tally{}
	samples := h.Status.Samples
	for i := 0; i+1 < len(samples) && samples[0].At.Sub(samples[i].At) <= netWindow; i++ {
		elapsed := samples[i].At.Sub(samples[i+1].At).Seconds()
		for _, n := range samples[i].Net {
			if !n.Rates {
				continue
			}
			t := ifaces[n.Name]
			if t == nil {
				t = &tally{}
				ifaces[n.Name] = t
			}
			t.errors += n.ErrorsDelta
			t.dropped += n.DroppedDelta
			t.secs += elapsed
			t.packets += (n.RxPacketsPerSec + n.TxPacketsPerSec) * elapsed
			if n.ErrorsDelta+n.DroppedDelta > 0 {
				t.moved++
				t.since = samples[i].At
			}
		}
	}
	for name, t := range ifaces {
		erring := t.errors >= minNetErrors
		dropping := float64(t.dropped) >= max(minDropsPerSec*t.secs, minDropShare*t.packets)
		if t.moved < 2 || !erring && !dropping {
			continue
		}
		p := newProblem(KindNet, grade.Warn, h.Status.Host.ID, name, "network "+name,
			fmt.Sprintf("%d errors and %d dropped packets in the last %s", t.errors, t.dropped, span(coverage(samples, netWindow))))
		p.firstSeen(t.since, samples[0].At.Add(-netWindow), netWindow)
		found = append(found, p)
	}
	return found, nil
}

// coverage is how much of the window before the newest sample is held.
func coverage(samples []query.Snapshot, window time.Duration) time.Duration {
	return min(window, samples[0].At.Sub(samples[len(samples)-1].At))
}
