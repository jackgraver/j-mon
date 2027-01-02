package startup

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// splitTime is a time in the past, given as such or as how long ago it was.
type splitTime struct{ time.Time }

var errSplitTime = errors.New(`want a time like "2026-12-30 14:05", 14:05 (today) or 2026-12-30T14:05:00Z, or how long ago, like -2h or -3d`)

func (t *splitTime) Set(s string) error {
	now := time.Now()
	at, ok := parseSplitTime(s, now)
	if !ok {
		return errSplitTime
	}
	if at.After(now) {
		return fmt.Errorf("%s is in the future", at.Format("2006-01-02 15:04"))
	}
	t.Time = at
	return nil
}

func (t *splitTime) String() string {
	if t.IsZero() {
		return ""
	}
	return t.Format(time.RFC3339)
}

func parseSplitTime(s string, now time.Time) (time.Time, bool) {
	if ago, ok := strings.CutPrefix(s, "-"); ok {
		var length muteLength
		if ago == muteForever || length.Set(ago) != nil {
			return time.Time{}, false
		}
		return now.Add(-time.Duration(length)), true
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, true
	}
	for _, layout := range []string{"2006-01-02 15:04:05", "2006-01-02 15:04", "2006-01-02T15:04:05", "2006-01-02T15:04", time.DateOnly} {
		if t, err := time.ParseInLocation(layout, s, now.Location()); err == nil {
			return t, true
		}
	}
	for _, layout := range []string{"15:04:05", "15:04"} {
		if t, err := time.Parse(layout, s); err == nil {
			return time.Date(now.Year(), now.Month(), now.Day(), t.Hour(), t.Minute(), t.Second(), 0, now.Location()), true
		}
	}
	return time.Time{}, false
}
