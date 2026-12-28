package startup

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"strconv"

	jcli "github.com/jackgraver/j-cli"

	"j-mon/internal/cli"
	"j-mon/internal/config"
	"j-mon/internal/logfile"
	"j-mon/internal/query"
)

const DefaultPulls = 20

const pullsDetails = `One line per connection to an offsite agent, whichever command made it. The
server may be a server id or the ssh destination it is pulled from.

HELD samples were in the database already. RECEIVED is the size of what the
offsite agent sent, before ssh compressed it once more. Versions from before the
packed format send about 20 times as much for the same samples.
WAITING is time spent waiting for the offsite agent, including to connect, and
SAVING writing to the database; a live connection mostly waits for the next
sample.
AGENT is the version of j-mon-agent there.

A live connection that dropped has failed, even if it had been open for days.
"unfinished" means the collector was killed, or lost power, while connected.
The ID is on the matching lines of the collector's log (J_MON_LOG_FILE).`

type pullsOpts struct {
	dbOpts
	Remote string    `flag:"remote" env:"J_MON_REMOTE" value:"url" help:"read from the collector (j-mon serve) at this URL instead of -db"`
	Token  string    `flag:"token" env:"J_MON_TOKEN" secret:"true" help:"bearer token for -remote"`
	Limit  pullLimit `flag:"limit" value:"count" help:"how many to list"`
}

type pullLimit int

func (l *pullLimit) Set(s string) error {
	n, err := strconv.Atoi(s)
	if err != nil || n < 1 || n > query.MaxPulls {
		return fmt.Errorf("want a number from 1 to %d", query.MaxPulls)
	}
	*l = pullLimit(n)
	return nil
}

func (l *pullLimit) String() string { return strconv.Itoa(int(*l)) }

func pulls(ctx context.Context, c *jcli.Call, o *pullsOpts) error {
	src, _, closeSrc, err := openSource(ctx, &displayOpts{dbOpts: o.dbOpts, Remote: o.Remote, Token: o.Token})
	if err != nil {
		return err
	}
	defer closeSrc()
	f := query.PullFilter{Limit: int(o.Limit)}
	if len(c.Args) > 0 {
		f.Server = c.Args[0]
	}
	return cli.Pulls(ctx, src, c.Stdout, f)
}

// openLog opens the collector's log file. Without one there is still a pull to
// do, so a file that can't be opened is only reported.
func (o *logFileOpts) openLog(stderr io.Writer) (slog.Handler, func()) {
	if o.LogFile == config.LogOff {
		return slog.DiscardHandler, func() {}
	}
	file, err := logfile.Open(o.LogFile, logfile.MaxBytes)
	if err != nil {
		fmt.Fprintf(stderr, "%v; continuing without one (-log-file off silences this)\n", err)
		return slog.DiscardHandler, func() {}
	}
	return file.Handler(), func() { file.Close() }
}
