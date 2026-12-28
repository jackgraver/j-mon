package startup

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	jcli "github.com/jackgraver/j-cli"

	"j-mon/internal/cli"
	"j-mon/internal/mute"
)

const muteDetails = `With no problem named, lists what is muted and until when. Problems are named by
the ID that "j-mon problems" shows beside each:

    j-mon mute 3fa9c
    j-mon mute -for 1d 3fa9c 07be1
    j-mon mute -for forever 3fa9c

A muted problem is left out of problems and of its -exit-code, even if it goes
away and comes back, until the mute ends. A warning that turns critical is shown
again regardless. Muting it once more covers that too, and sets a new end.
"j-mon problems -all" shows what is muted. The other commands are not affected.`

type muteOpts struct {
	For muteLength `flag:"for" value:"duration" help:"how long to mute for: 1h, 4h, 1d, 7d or any other length, or \"forever\""`
}

// muteLength is a duration that can be given in days. Zero is forever.
type muteLength time.Duration

const (
	day         = 24 * time.Hour
	defaultMute = muteLength(7 * day)
	maxMuteDays = 3650
	muteForever = "forever"
)

var errMuteLength = fmt.Errorf("want a length like 4h, 1d or 7d, up to %dd, or %q", maxMuteDays, muteForever)

func (l *muteLength) Set(s string) error {
	if s == muteForever {
		*l = 0
		return nil
	}
	var total time.Duration
	rest := s
	if number, afterDays, ok := strings.Cut(s, "d"); ok {
		days, err := strconv.ParseUint(number, 10, 32)
		if err != nil || days > maxMuteDays {
			return errMuteLength
		}
		total, rest = time.Duration(days)*day, afterDays
	}
	if rest != "" {
		hours, err := time.ParseDuration(rest)
		if err != nil || hours < 0 || hours > maxMuteDays*day {
			return errMuteLength
		}
		total += hours
	}
	if total <= 0 || total > maxMuteDays*day {
		return errMuteLength
	}
	*l = muteLength(total)
	return nil
}

func (l *muteLength) String() string {
	d := time.Duration(*l)
	switch {
	case d == 0:
		return muteForever
	case d%day == 0:
		return fmt.Sprintf("%dd", d/day)
	}
	return d.String()
}

func muteCommand(_ context.Context, c *jcli.Call, o *muteOpts) error {
	now := time.Now()
	if len(c.Args) == 0 {
		mutes, err := mute.Load(now)
		if err != nil {
			return err
		}
		if len(mutes) == 0 {
			fmt.Fprintln(c.Stderr, "Nothing is muted.")
			return nil
		}
		return cli.Mutes(c.Stdout, mutes)
	}
	var until time.Time
	if o.For != 0 {
		until = now.Add(time.Duration(o.For))
	}
	added, err := mute.Add(now, until, c.Args...)
	if err != nil {
		return err
	}
	return cli.Mutes(c.Stdout, added)
}

func unmute(_ context.Context, c *jcli.Call, _ *struct{}) error {
	return mute.Remove(time.Now(), c.Args...)
}
