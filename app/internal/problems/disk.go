package problems

import (
	"fmt"
	"math"
	"slices"
	"time"

	"j-mon/internal/grade"
	"j-mon/internal/query"
)

const (
	// DiskWindow is the history a trend is read from. Two weeks, because log
	// rotation is often weekly: one week of it looks like steady growth.
	DiskWindow = 14 * 24 * time.Hour

	// DiskPoints is one reading every two hours of DiskWindow.
	DiskPoints = 14 * 12

	// A disk this close to full at its present rate is a problem.
	fullWarn = 7 * 24 * time.Hour
	fullCrit = 2 * 24 * time.Hour

	minTrendSpan   = 3 * 24 * time.Hour
	minTrendPoints = 24

	// minTrendSignal is how many times its own scatter usage must have grown.
	minTrendSignal = 3

	// A filesystem whose size moved by more than this was resized, and its
	// usage before then says nothing about now.
	resizeShare = 0.05
)

// diskLimit is one of the two things a filesystem can run out of.
type diskLimit struct {
	kind Kind
	noun string
	pct  func(query.Filesystem) float64
	used func(query.Filesystem) uint64
	left func(query.Filesystem) uint64
	size func(query.Filesystem) uint64
}

var diskLimits = []diskLimit{
	{
		KindDiskBytes, "space",
		query.Filesystem.BytesPct,
		func(f query.Filesystem) uint64 { return f.UsedBytes },
		func(f query.Filesystem) uint64 {
			if f.AvailableBytes > 0 {
				return f.AvailableBytes
			}
			return f.TotalBytes - min(f.UsedBytes, f.TotalBytes)
		},
		func(f query.Filesystem) uint64 { return f.TotalBytes },
	},
	{
		KindDiskInodes, "inodes",
		query.Filesystem.InodesPct,
		func(f query.Filesystem) uint64 { return f.InodesUsed },
		func(f query.Filesystem) uint64 { return f.InodesTotal - min(f.InodesUsed, f.InodesTotal) },
		func(f query.Filesystem) uint64 { return f.InodesTotal },
	},
}

// disks finds filesystems that are nearly full, or will be soon.
func disks(h *Host) (found []Problem, unchecked []Unchecked) {
	id := h.Status.Host.ID
	history := map[string][]query.FilesystemReading{}
	for _, series := range h.Disks {
		history[series.MountPoint] = series.Readings
	}
	current := h.Status.Latest().Filesystems
	if len(current) == 0 {
		return nil, []Unchecked{{id, "disks", "its newest sample has no filesystems"}}
	}

	tooShort := false
	for _, fs := range current {
		past := history[fs.MountPoint]
		for _, limit := range diskLimits {
			if limit.size(fs) == 0 {
				continue
			}
			pct := limit.pct(fs)
			level := grade.Utilisation(pct)
			detail := fmt.Sprintf("%.0f%% of %s used", pct, limit.noun)

			untilFull, growing, enough := limit.trend(past, fs)
			tooShort = tooShort || !enough
			if growing && untilFull <= fullWarn {
				level = max(level, grade.Warn)
				if untilFull <= fullCrit {
					level = grade.Crit
				}
				detail += fmt.Sprintf(", full in about %s at this rate", span(untilFull))
			}
			if level == grade.OK {
				continue
			}

			p := newProblem(limit.kind, level, id, fs.MountPoint, "disk "+fs.MountPoint, detail)
			if grade.Utilisation(pct) != grade.OK && len(past) > 0 {
				readings := make([]reading, len(past))
				for i, r := range past {
					readings[i] = reading{r.At, limit.pct(r.Filesystem)}
				}
				p.Since, p.OrEarlier = began(readings, func(v float64) bool { return grade.Utilisation(v) != grade.OK })
			}
			found = append(found, p)
		}
	}

	switch {
	case h.DisksUnread != "":
		unchecked = append(unchecked, Unchecked{id, "disk growth", h.DisksUnread})
	case tooShort:
		unchecked = append(unchecked, Unchecked{id, "disk growth",
			fmt.Sprintf("needs %s of history since the disk was added or resized", span(minTrendSpan))})
	}
	return found, unchecked
}

// trend predicts how long until the limit is reached. growing is false when
// there is no steady growth to extrapolate; enough is false when there is
// too little history to say.
//
// The rate is a median of slopes, so that one odd reading can't set it, and
// both halves of the history have to be growing too: a single large file
// arriving is a step, not a trend. It never predicts further ahead than the
// history reaches back.
func (l diskLimit) trend(past []query.FilesystemReading, now query.Filesystem) (untilFull time.Duration, growing, enough bool) {
	var points []reading
	for _, r := range past {
		size := float64(l.size(r.Filesystem))
		if math.Abs(size-float64(l.size(now))) > resizeShare*float64(l.size(now)) {
			break
		}
		points = append(points, reading{r.At, float64(l.used(r.Filesystem))})
	}
	if len(points) < minTrendPoints {
		return 0, false, false
	}
	newest, oldest := points[0].at, points[len(points)-1].at
	covered := newest.Sub(oldest)
	if covered < minTrendSpan {
		return 0, false, false
	}

	middle := slices.IndexFunc(points, func(r reading) bool { return r.at.Before(newest.Add(-covered / 2)) })
	perSec := slope(points)
	if perSec <= 0 || slope(points[:middle]) <= 0 || slope(points[middle:]) <= 0 {
		return 0, false, true
	}
	if perSec*covered.Seconds() < minTrendSignal*scatter(points, perSec) {
		return 0, false, true
	}
	secs := float64(l.left(now)) / perSec
	if secs > covered.Seconds() {
		return 0, false, true
	}
	return time.Duration(secs * float64(time.Second)), true, true
}

// slope is the Theil-Sen estimate of change per second: the median slope
// over every pair of readings. It is 0 for fewer than two.
func slope(points []reading) float64 {
	slopes := make([]float64, 0, len(points)*(len(points)-1)/2)
	for i := range points {
		for j := i + 1; j < len(points); j++ {
			if secs := points[i].at.Sub(points[j].at).Seconds(); secs > 0 {
				slopes = append(slopes, (points[i].value-points[j].value)/secs)
			}
		}
	}
	return median(slopes)
}

// scatter is the typical distance of the readings from a line of that
// slope: the median absolute deviation, scaled to match a standard deviation
// where the scatter is ordinary noise.
func scatter(points []reading, perSec float64) float64 {
	const toStdDev = 1.4826
	residuals := make([]float64, len(points))
	for i, p := range points {
		residuals[i] = p.value - perSec*p.at.Sub(points[0].at).Seconds()
	}
	middle := median(slices.Clone(residuals))
	for i := range residuals {
		residuals[i] = math.Abs(residuals[i] - middle)
	}
	return toStdDev * median(residuals)
}

// median sorts values.
func median(values []float64) float64 {
	if len(values) == 0 {
		return 0
	}
	slices.Sort(values)
	return values[len(values)/2]
}
