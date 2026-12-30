package startup

import (
	"context"
	"errors"
	"os"

	jcli "github.com/jackgraver/j-cli"

	"j-mon/internal/cli"
	"j-mon/internal/explore"
	"j-mon/internal/query"
)

func exploreCommand(ctx context.Context, c *jcli.Call, o *exploreOpts) error {
	if out, ok := c.Stdout.(*os.File); !ok || !cli.IsTerminal(out) {
		return errors.New("explore is interactive and needs a terminal; `host` and `logs -print` can be piped")
	}
	ssh, err := explore.ParseSSH(o.SSH)
	if err != nil {
		return err
	}
	// Hidden here and not in openSource, since a service named on the command
	// line is shown whatever the rules say.
	hides, err := o.hides(c.Args[min(1, len(c.Args)):]...)
	if err != nil {
		return err
	}
	src, closeSrc, err := pulledSource(ctx, &displayOpts{
		dbOpts: o.dbOpts, Remote: o.Remote, Token: o.Token, Pull: o.Pull, agentOpts: o.agentOpts,
		hideOpts: hideOpts{All: true},
	}, c.Stderr)
	if err != nil {
		return err
	}
	defer closeSrc()
	opts := explore.Options{Source: query.HideServices(src, hides), Remote: o.Remote != "", SSH: ssh}
	if len(c.Args) > 0 {
		if opts.Host, err = serverID(ctx, src, c.Args[0]); err != nil {
			return err
		}
	}
	if len(c.Args) > 1 {
		opts.Service = c.Args[1]
	}
	return explore.Run(ctx, opts)
}
