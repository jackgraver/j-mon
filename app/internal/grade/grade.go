// Package grade holds the scales a reading is judged on, so that the views
// and the problem rules cannot disagree about what is alarming.
package grade

import "time"

// Level is how alarming a reading is.
type Level int

const (
	OK Level = iota
	Warn
	Crit
	Unknown // no data: a host that has never reported, or has gone quiet
)

// Thresholds for ordinary utilisation: CPU, memory, swap, filesystems.
const (
	WarnPct = 75.0
	CritPct = 90.0
)

// Steal thresholds are far lower than the general ones. A host losing 5% of
// its CPU to other tenants is a real finding — it is capacity you are
// paying for and not receiving — where 5% ordinary CPU use is nothing.
const (
	StealWarnPct = 5.0
	StealCritPct = 15.0
)

// Iowait is a share of every core's time, and one stuck process holds up
// only one core: 25% on a four-core host is a core doing nothing but wait.
const (
	IowaitWarnPct = 20.0
	IowaitCritPct = 40.0
)

// StaleAfter is how long a host can go unheard-from before its readings stop
// describing the present. It is a few times a typical sampling interval:
// long enough not to flag a host for one missed report, short enough to
// notice.
const StaleAfter = 2 * time.Minute

// Utilisation grades a percentage of something that can run out.
func Utilisation(pct float64) Level { return scale(pct, WarnPct, CritPct) }

// Steal grades stolen CPU time.
func Steal(pct float64) Level { return scale(pct, StealWarnPct, StealCritPct) }

// Iowait grades CPU time spent waiting for storage.
func Iowait(pct float64) Level { return scale(pct, IowaitWarnPct, IowaitCritPct) }

func scale(pct, warn, crit float64) Level {
	switch {
	case pct >= crit:
		return Crit
	case pct >= warn:
		return Warn
	}
	return OK
}
