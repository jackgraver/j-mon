package query

import "time"

const (
	// Drops are ordinary: a healthy card on a home network drops one a second
	// for years (broadcasts the kernel has no use for), which can be a quarter
	// of an idle host's traffic. So they need a rate as well as a share.
	minDropsPerSec = 5
	minDropShare   = 0.001
)

// NetTally is what one interface's error counters did over several samples.
type NetTally struct {
	Errors, Dropped uint64
	// Moved is how many samples had either counter move, the first of them
	// at Since.
	Moved int
	Since time.Time

	packets, secs float64
}

// Dropping is whether enough packets were lost, for long enough, to matter.
func (t *NetTally) Dropping() bool {
	return t.Moved > 1 && float64(t.Dropped) >= max(minDropsPerSec*t.secs, minDropShare*t.packets)
}

// NetTallies adds up each interface's counters over the window before the
// newest sample, or as much of it as is held.
func (h *HostStatus) NetTallies(window time.Duration) map[string]*NetTally {
	out := map[string]*NetTally{}
	samples := h.Samples
	for i := 0; i+1 < len(samples) && samples[0].At.Sub(samples[i].At) <= window; i++ {
		elapsed := samples[i].At.Sub(samples[i+1].At).Seconds()
		for _, n := range samples[i].Net {
			if !n.Rates {
				continue
			}
			t := out[n.Name]
			if t == nil {
				t = &NetTally{}
				out[n.Name] = t
			}
			t.Errors += n.ErrorsDelta
			t.Dropped += n.DroppedDelta
			t.secs += elapsed
			t.packets += (n.RxPacketsPerSec + n.TxPacketsPerSec) * elapsed
			if n.ErrorsDelta+n.DroppedDelta > 0 {
				t.Moved++
				t.Since = samples[i].At
			}
		}
	}
	return out
}
