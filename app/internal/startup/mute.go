package startup

import (
	"context"
	"errors"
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

// muteLength is a duration that also takes days, with 0 for no end.
type muteLength time.Duration

const (
	day             = 24 * time.Hour
	defaultMute     = muteLength(7 * day)
	maxMuteDays     = 3650
	muteForever     = "forever"
	muteLengthUsage = "want a length like 4h, 1d or 7d, up to 3650d, or \"forever\""
)

func (l *muteLength) Set(s string) error {
	if s == muteForever {
		*l = 0
		return nil
	}
	var d time.Duration
	rest := s
	if days, after, ok := strings.Cut(s, "d"); ok {
		n, err := strconv.ParseUint(days, 10, 32)
		if err != nil || n > maxMuteDays {
			return errors.New(muteLengthUsage)
		}
		d, rest = time.Duration(n)*day, after
	}
	if rest != "" {
		more, err := time.ParseDuration(rest)
		if err != nil || more < 0 || more > maxMuteDays*day {
			return errors.New(muteLengthUsage)
		}
		d += more
	}
	if d <= 0 || d > maxMuteDays*day {
		return errors.New(muteLengthUsage)
	}
	*l = muteLength(d)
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
