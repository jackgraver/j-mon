package startup

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"

	jcli "github.com/jackgraver/j-cli"

	"j-mon/internal/cli"
	"j-mon/internal/config"
	"j-mon/internal/explore"
)

func exploreCommand(ctx context.Context, c *jcli.Call, o *exploreOpts) error {
	if out, ok := c.Stdout.(*os.File); !ok || !cli.IsTerminal(out) {
		return errors.New("explore is interactive and needs a terminal; `host` and `logs -print` can be piped")
	}
	ssh, err := explore.ParseSSH(o.SSH)
	if err != nil {
		return err
	}
	hide := config.SplitList(o.Hide)
	if len(c.Args) > 1 {
		// Naming a service is asking to see it.
		hide = slices.DeleteFunc(hide, func(name string) bool { return name == c.Args[1] })
	}
	src, closeSrc, err := pulledSource(ctx, &displayOpts{
		dbOpts: o.dbOpts, Remote: o.Remote, Token: o.Token, Pull: o.Pull, agentOpts: o.agentOpts,
		hideOpts: hideOpts{Hide: strings.Join(hide, ",")},
	}, c.Stderr)
	if err != nil {
		return err
	}
	defer closeSrc()
	opts := explore.Options{Source: src, Remote: o.Remote != "", SSH: ssh}
	if len(c.Args) > 0 {
		opts.Host = c.Args[0]
	}
	if len(c.Args) > 1 {
		opts.Service = c.Args[1]
	}
	return explore.Run(ctx, opts)
}
