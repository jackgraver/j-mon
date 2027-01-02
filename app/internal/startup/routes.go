package startup

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"

	jcli "github.com/jackgraver/j-cli"

	"j-mon/internal/cli"
	"j-mon/internal/config"
	"j-mon/internal/logs"
	"j-mon/internal/logs/load"
	"j-mon/internal/logs/requests"
	"j-mon/internal/pull"
	"j-mon/internal/query"
	"j-mon/internal/view"
)

const routesDetails = `Reads request logs: JSON lines, from any app, with a method, a route or path, a
status, and a duration in a field that names its unit (latency_ms, duration_s).
Other access log lines are not counted. Nothing is stored, so it can look no
further back than the logs go.

    j-mon routes -ssh st-vps                     every service that logs requests
    j-mon routes -ssh st-vps -since -30d backend
    j-mon routes -ssh st-vps -sort total         what takes the most time overall
    j-mon routes app.log app.log.1.gz
    j-mon routes -ssh st-vps -route "GET /orders/:id" backend
    j-mon routes -ssh st-vps -split "2026-12-30 14:05" backend

With -ssh the arguments are services. With none, it tries each one that the
collector saw running there or that logged something in the last hour. Without
-ssh they are paths, as for logs.

TOTAL is the time all requests to a route took together, so it finds routes that
are only moderately slow but called constantly.

IN DB is the share of the time spent in the database, for apps that log db_ms.

-split compares each route before and after a time, such as a deploy, with the
biggest change in p95 first. The time is in this computer's time zone unless it
names another. With -ssh, before is the 7 days up to it, unless -since is given.
A route with fewer than -min requests on either side gets "too few" for a change.
Check 5XX too: a route can get faster by failing.`

// splitBefore is how far back -split reads before the split by default.
const splitBefore = 7 * day

type routesOpts struct {
	dbOpts
	Remote  string          `flag:"remote" env:"J_MON_REMOTE" value:"url" help:"ask the collector (j-mon serve) at this URL what runs on the server, instead of -db"`
	Token   string          `flag:"token" env:"J_MON_TOKEN" secret:"true" help:"bearer token for -remote"`
	Host    string          `flag:"ssh" value:"server" help:"read the logs of this server, by running \"j-mon-agent logs\" on it over ssh (its id in \"j-mon status\", user@host, or \"local\")"`
	Since   string          `flag:"since" value:"time" help:"with -ssh: how far back to start (anything journalctl --since takes)"`
	Sources []string        `flag:"source" value:"name" help:"with -ssh: only this service, container or unit; the same as naming it as an argument"`
	Min     int             `flag:"min" value:"requests" help:"leave out routes with fewer requests than this"`
	Sort    view.RouteOrder `flag:"sort" value:"order" help:"sort by p95, total (the time all requests took together) or requests, highest first"`
	Split   splitTime       `flag:"split" value:"time" help:"compare each route before and after this time: \"2026-12-30 14:05\", 14:05 (today), or how long ago, like -2h or -3d"`
	Route   string          `flag:"route" value:"route" help:"show the log lines of this route's slowest and failed requests instead, in the log viewer"`
	Print   bool            `flag:"print" help:"with -route: print the lines, slowest first, instead of opening the viewer (default when stdout is not a terminal)"`
}

func routes(stdin *os.File) func(context.Context, *jcli.Call, *routesOpts) error {
	return func(ctx context.Context, c *jcli.Call, o *routesOpts) error {
		if o.Route != "" && !o.Split.IsZero() {
			return jcli.UsageError(errors.New("-route and -split can't be used together"))
		}
		if c.IsSet("sort") && !o.Split.IsZero() {
			return jcli.UsageError(errors.New("-sort can't be used with -split, which sorts by the change in p95"))
		}
		r := cli.RouteReader{Host: o.Host, Since: o.Since, Stderr: c.Stderr}
		if o.Host != "" {
			if !o.Split.IsZero() && !c.IsSet("since") {
				r.Since = fmt.Sprintf("@%d", o.Split.Add(-splitBefore).Unix())
			}
			r.Services = append(o.Sources, c.Args...)
			rules, err := config.LoadHide()
			if err != nil {
				return err
			}
			r.Hidden = rules.Except()
			r.Host, r.Known = lookUpServer(ctx, &displayOpts{dbOpts: o.dbOpts, Remote: o.Remote, Token: o.Token}, o.Host)
		} else {
			if c.IsSet("since") || c.IsSet("source") {
				return jcli.UsageError(errors.New("-since and -source need -ssh; log files are read whole"))
			}
			r.Paths, r.Stdin = c.Args, stdin
			if len(r.Paths) == 0 {
				if stdin == nil || cli.IsTerminal(stdin) {
					return errors.New("nothing to read: name a server with -ssh, give log paths, or pipe logs in")
				}
				r.Paths = []string{load.StdinName}
			}
		}
		if o.Route != "" {
			return cli.RouteLines(ctx, r, o.Route, Version, o.Print, c.Stdout)
		}
		if !o.Split.IsZero() {
			return cli.CompareRoutes(ctx, r, o.Split.Time, o.Min, c.Stdout)
		}
		return cli.Routes(ctx, r, o.Min, o.Sort, c.Stdout)
	}
}

func askCollector(ctx context.Context, c logs.Collector, server string) (string, []requests.Service) {
	return lookUpServer(ctx, &displayOpts{dbOpts: dbOpts{DBPath: c.DBPath}, Remote: c.Remote, Token: c.Token}, server)
}

// lookUpServer returns the ssh destination of server, which may be its id, and
// what runs on it, hidden or not. If the collector can't be read, server is
// taken to be the destination: logs don't need a collector.
func lookUpServer(ctx context.Context, o *displayOpts, server string) (string, []requests.Service) {
	o.All = true
	src, _, closeSrc, err := openSource(ctx, o)
	if err != nil {
		return server, nil
	}
	defer closeSrc()
	hosts, err := src.Overview(ctx, 1)
	if err != nil {
		return server, nil
	}
	servers := pulledServers(hosts)
	if o.Remote != "" {
		// To another computer's collector, "local" is that computer.
		servers = slices.DeleteFunc(servers, func(s query.HostTarget) bool { return s.Target == pull.Local })
	}
	target := query.Destinations(servers, []string{server})[0]
	return target, cli.KnownServices(hosts, target)
}
