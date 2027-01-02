package startup

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	jcli "github.com/jackgraver/j-cli"
	"github.com/jackgraver/j-cli/completion"
	"github.com/jackgraver/j-cli/guide"
	"github.com/jackgraver/j-cli/output"

	"j-mon/internal/config"
	agentguide "j-mon/internal/guide"
	"j-mon/internal/logs"
	"j-mon/internal/pull"
	"j-mon/internal/view"
)

const intro = "j-mon " + Version + " — metrics and logs from your servers."

var guideDoc = guide.Doc{Text: agentguide.Text(), Version: Version}

const pullDetails = `Saves the samples that each server's offsite agent (j-mon-agent) has kept, and
has it delete them. A server is an ssh destination (user@host or a
~/.ssh/config alias), "local" for the offsite agent on this computer, or, once
it has been pulled, its id in "j-mon status". With none given, J_MON_PULL is
used, or else every server in the database, from where it was last pulled. How it
is going is shown on stderr, and each server's result on stdout.`

const hostDetails = `The server is named by its id, which "j-mon status" lists. J_MON_HOST_ID sets it
on that server. The ssh destination it was last pulled from works too.`

const exploreDetails = `Pick a server (by the id "j-mon status" lists) and a service, put the cursor on
a spike or a restart, and press enter for that service's logs around that
moment. The logs are read over SSH from where the server was last pulled, or
from -ssh.`

const serveDetails = `The always-on collector. With -pull (or J_MON_PULL) it keeps an SSH connection
open to the offsite agent on each server and saves samples as they are taken.
It always accepts OpenTelemetry metrics pushed to /v1/metrics too.

An offsite agent deletes what a collector has saved, so only one collector may
pull from it: on your other computers, unset J_MON_PULL and read this one with
-remote. Pass -pull '' to only receive. Unlike in the other commands, -pull
needs its destinations named here.`

const problemsDetails = `Worst first: disks that are full or soon will be, containers and services that
are down or keep restarting, sustained load, network errors, servers that have
gone quiet, and j-mon's own trouble collecting: samples lost, or pulls that fail
or have become slow. What could not be checked is listed too, so that it is
never mistaken for fine.

With several servers, each gets one line on what is fine. Name one, by its id or
ssh destination, for the figures behind that. It is checked anew, not recalled,
and a bare -pull or -logs then reads only that server.

It goes by what was last pulled, and says how old that is. Logs are part of it:
each service's error rate over 15 minutes is compared with the hour before, and
each HTTP route's times and 5xx responses over a day with the week before (see
"j-mon routes"). "j-mon pull" and -pull bring that up to date. -logs reads just
the logs again, over SSH, as is needed for servers that "j-mon serve" collects
from.

Short bursts of errors in those logs, like a deploy's few seconds of 502s, are
listed on their own. Most are over by then, so they don't count as problems.

A problem you already know of can be muted by its ID: see "j-mon mute". -all
lists the muted ones as well as adding the services left out with hide.

With -exit-code the exit status is 4 if there are problems, and 5 if there are
none but some server could not be checked. Muted problems and
bursts of errors don't count.`

func outro() string {
	return fmt.Sprintf(`An offsite agent (the program j-mon-agent) runs on each monitored server. It
measures that server and keeps the samples there until a collector, which is
part of j-mon, fetches them over SSH and saves them to a database.

status, problems, watch, host and explore show what is in the database on this
computer. With -pull (or J_MON_PULL) they collect from the servers first: those
named, or with -pull alone every server collected from before. watch then keeps
a live connection open to each. "j-mon serve" collects all the time,
on a machine that stays on; -remote shows what is in its database instead.

Environment:
  J_MON_ADDR       Listen address for serve (default %s)
  J_MON_DB         Database, a SQLite file (default %s)
  J_MON_TOKEN      Bearer token that serve asks for, and -remote sends
  J_MON_REMOTE     URL of a collector (j-mon serve) to read, as for -remote
  J_MON_SSH        Where explore reads logs, as for its -ssh
  J_MON_RETENTION  How long the database keeps samples, e.g. 720h (default %s)
  J_MON_PULL       Servers to pull from: ids or ssh destinations, comma-separated
  J_MON_AGENT_CMD  Command run on each server to fetch its samples (default "%s")
  J_MON_LOG_FILE   Log of what the collector did, or "off" (default %s)`,
		config.DefaultAddr, config.DefaultDBPath(), config.DefaultRetention, pull.DefaultAgentCommand, config.DefaultLogFile())
}

type dbOpts struct {
	DBPath string `flag:"db" env:"J_MON_DB" value:"path" help:"path to the database, a SQLite file"`
}

type hideOpts struct {
	All bool `flag:"all" help:"include the services left out with \"j-mon hide\""`
}

type logFileOpts struct {
	LogFile string `flag:"log-file" env:"J_MON_LOG_FILE" value:"path" help:"log of what the collector did, for \"j-mon logs\"; \"off\" for none"`
}

type agentOpts struct {
	logFileOpts
	AgentCommand string    `flag:"agent-cmd" env:"J_MON_AGENT_CMD" value:"command" help:"command run on each server to fetch its samples"`
	Retention    retention `flag:"retention" env:"J_MON_RETENTION" value:"duration" help:"how long to keep samples after a pull; 0 keeps them forever"`
}

type serveOpts struct {
	Addr string `flag:"addr" env:"J_MON_ADDR" value:"host:port" help:"listen address"`
	dbOpts
	Token          string        `flag:"token" env:"J_MON_TOKEN" secret:"true" help:"bearer token that apps sending metrics, and readers using -remote, must present"`
	AllowAnonymous bool          `flag:"allow-anonymous" help:"serve without authentication (not for public networks)"`
	Retention      retention     `flag:"retention" env:"J_MON_RETENTION" value:"duration" help:"how long to keep samples; 0 keeps them forever"`
	PruneInterval  time.Duration `flag:"prune-interval" help:"how often to sweep expired samples"`
	Pull           string        `flag:"pull" env:"J_MON_PULL" value:"server,..." help:"servers to collect from continuously over SSH, by id or ssh destination (user@host, or \"local\")"`
	AgentCommand   string        `flag:"agent-cmd" env:"J_MON_AGENT_CMD" value:"command" help:"command run on each server to fetch its samples"`
	logFileOpts
	Verbose bool `flag:"v" help:"log at debug level"`
}

type pullOpts struct {
	dbOpts
	agentOpts
	Follow  bool `flag:"follow" help:"stay connected and save samples as they are taken, until interrupted"`
	Verbose bool `flag:"v" help:"log at debug level"`
}

type displayOpts struct {
	dbOpts
	Remote  string `flag:"remote" env:"J_MON_REMOTE" value:"url" help:"read from the collector (j-mon serve) at this URL instead of -db"`
	Token   string `flag:"token" env:"J_MON_TOKEN" secret:"true" help:"bearer token for -remote"`
	History int    `flag:"history" help:"samples of history to read per server"`
	// Pull is not a []string because lists may also be split at spaces, on
	// the command line too: see config.SplitTargets.
	Pull string `flag:"pull" env:"J_MON_PULL" value:"server,..." bare:"known" help:"servers to pull from over SSH first, by id or ssh destination (user@host, or \"local\"); \"known\" is every server pulled before"`
	hideOpts
	agentOpts
}

// targets is where to pull from. Until openSource has looked them up, the
// known servers are the single target pullKnown.
func (o *displayOpts) targets() []string { return config.SplitTargets(o.Pull) }

// printOpts is for a view that is printed once.
type printOpts struct {
	displayOpts
	output.Flag
}

func (o *printOpts) Validate(*jcli.Call) error { return o.Check() }

type watchOpts struct {
	displayOpts
	Interval time.Duration `flag:"interval" help:"how often to redraw"`
}

type problemsOpts struct {
	printOpts
	Logs     bool          `flag:"logs" help:"read each server's logs again now, over SSH, rather than going by the last pull"`
	ExitCode bool          `flag:"exit-code" help:"exit 4 if there are problems, 5 if a server could not be checked"`
	Watch    bool          `flag:"watch" help:"redraw on an interval until interrupted"`
	Interval time.Duration `flag:"interval" help:"with -watch: how often to redraw"`
}

// problemsHistory reaches 20 minutes back even at a 2s interval, which older
// installs set: enough for the longest window a problem rule judges samples
// over.
const problemsHistory = 600

// hostHistory is an hour at the agent's default 10s interval.
const hostHistory = 360

type exploreOpts struct {
	dbOpts
	Remote string   `flag:"remote" env:"J_MON_REMOTE" value:"url" help:"read from the collector (j-mon serve) at this URL instead of -db; logs still come straight from the server"`
	Token  string   `flag:"token" env:"J_MON_TOKEN" secret:"true" help:"bearer token for -remote"`
	Pull   string   `flag:"pull" env:"J_MON_PULL" value:"server,..." bare:"known" help:"servers to pull from over SSH first, by id or ssh destination (user@host, or \"local\"); \"known\" is every server pulled before"`
	SSH    []string `flag:"ssh" env:"J_MON_SSH" value:"[server-id=]destination" help:"where to read logs, if not where the server was pulled from: an ssh destination, or one per server as server-id=destination"`
	hideOpts
	agentOpts
}

// retention is a duration that can't be negative: that would put the prune
// cutoff in the future and delete every sample.
type retention time.Duration

func (r *retention) Set(s string) error {
	d, err := time.ParseDuration(s)
	if err != nil {
		return errors.New("want a duration like 720h, or 0")
	}
	if d < 0 {
		return errors.New("it is negative")
	}
	*r = retention(d)
	return nil
}

func (r *retention) String() string { return time.Duration(*r).String() }

type command = jcli.Command[*jcli.Call]

func newApp(stdin *os.File) (*jcli.App[*jcli.Call], error) {
	db := dbOpts{DBPath: config.DefaultDBPath()}
	logFile := logFileOpts{LogFile: config.DefaultLogFile()}
	agent := agentOpts{logFileOpts: logFile, AgentCommand: pull.DefaultAgentCommand, Retention: retention(config.DefaultRetention)}
	display := displayOpts{dbOpts: db, History: config.DefaultHistory, agentOpts: agent}
	printed := printOpts{displayOpts: display, Flag: output.Flag{Format: "text"}}
	problemsPrinted := printed
	problemsPrinted.History = problemsHistory
	hostPrinted := printed
	hostPrinted.History = hostHistory

	const (
		metrics   = "Metrics"
		logGroup  = "Logs"
		collector = "Collecting"
		other     = "Other"
	)
	logsCommand := logs.Command(logGroup, Version, stdin, askCollector)
	logsCommand.Complete = completeLogs

	table, err := jcli.NewTable("j-mon", []string{metrics, logGroup, collector, other},
		jcli.NewCommand(command{Name: "status", Complete: completeServer, Group: metrics, Interrupt: true,
			Summary: "Show every monitored server, one line each."}, printed, status),
		jcli.NewCommand(command{Name: "problems", Complete: completeServer, Group: metrics, Args: "[server]", MaxArgs: 1, Interrupt: true,
			Summary: "List what is wrong on every server, or check one in detail.", Details: problemsDetails},
			problemsOpts{printOpts: problemsPrinted, Interval: DefaultWatchInterval}, problems),
		jcli.NewCommand(command{Name: "watch", Complete: completeServer, Group: metrics, Interrupt: true,
			Summary: "Show what status does, redrawn on an interval."},
			watchOpts{displayOpts: display, Interval: DefaultWatchInterval}, watch),
		jcli.NewCommand(command{Name: "host", Complete: completeServer, Group: metrics, Args: "<server>", MinArgs: 1, MaxArgs: 1, Interrupt: true,
			Summary: "Print everything known about one server.", Details: hostDetails}, hostPrinted, host),
		jcli.NewCommand(command{Name: "explore", Complete: completeExplore, Group: metrics, Args: "[server [service]]", MaxArgs: 2, Interrupt: true,
			Summary: "Chart a service's history and open its logs at any point.", Details: exploreDetails},
			exploreOpts{dbOpts: db, agentOpts: agent}, exploreCommand),
		jcli.NewCommand(command{Name: "apps", Complete: completeApp, Group: metrics, Args: "[name]", MaxArgs: 1, Interrupt: true,
			Summary: "List apps sending metrics, or show one app's HTTP routes and metrics.", Details: appsDetails},
			appOpts{dbOpts: db, Window: timeWindow(DefaultWindow)}, apps),
		jcli.NewCommand(command{Name: "metric", Complete: completeMetric, Group: metrics, Args: "<name>", MinArgs: 1, MaxArgs: 1, Interrupt: true,
			Summary: "Show any app metric, one line per set of labels."},
			metricOpts{appOpts: appOpts{dbOpts: db, Window: timeWindow(DefaultWindow)}}, metric),
		jcli.NewCommand(command{Name: "hide", Complete: completeHide, Group: metrics, Args: "[rule...]", MaxArgs: jcli.Unlimited,
			Summary: "Leave services out of every view, or list what is left out.", Details: hideDetails}, struct{}{}, hide),
		jcli.NewCommand(command{Name: "unhide", Complete: completeUnhide, Group: metrics, Args: "<rule...>", MinArgs: 1, MaxArgs: jcli.Unlimited,
			Summary: "Remove rules added with hide."}, struct{}{}, unhide),
		jcli.NewCommand(command{Name: "mute", Group: metrics, Args: "[problem...]", MaxArgs: jcli.Unlimited,
			Summary: "Leave known problems out of problems for a while, or list them.", Details: muteDetails},
			muteOpts{For: defaultMute}, muteCommand),
		jcli.NewCommand(command{Name: "unmute", Group: metrics, Args: "<problem...>", MinArgs: 1, MaxArgs: jcli.Unlimited,
			Summary: "Show muted problems again."}, struct{}{}, unmute),
		logsCommand,
		jcli.NewCommand(command{Name: "routes", Complete: completeLogs, Group: logGroup, Args: "[service or path ...]", MaxArgs: jcli.Unlimited,
			Summary: "Show how slow each HTTP route is and how often it fails, from request logs.", Details: routesDetails},
			routesOpts{dbOpts: db, Since: "-7d", Min: 10, Sort: view.ByP95}, routes(stdin)),
		jcli.NewCommand(command{Name: "pull", Complete: completeServer, Group: collector, Args: "[server...]", MaxArgs: jcli.Unlimited, Interrupt: true,
			Summary: "Collect from servers over SSH, once or (-follow) live.", Details: pullDetails},
			pullOpts{dbOpts: db, agentOpts: agent}, pullCommand),
		jcli.NewCommand(command{Name: "pulls", Complete: completeServer, Group: collector, Args: "[server]", MaxArgs: 1, Interrupt: true,
			Summary: "List past pulls and live connections, newest first.", Details: pullsDetails},
			pullsOpts{dbOpts: db, Limit: DefaultPulls}, pulls),
		jcli.NewCommand(command{Name: "serve", Complete: completeServer, Group: collector, Interrupt: true,
			Summary: "Collect all the time, and serve what was collected over HTTP.", Details: serveDetails},
			serveOpts{Addr: config.DefaultAddr, dbOpts: db, Retention: agent.Retention, PruneInterval: config.DefaultPruneInterval, AgentCommand: agent.AgentCommand, logFileOpts: logFile}, serve),
		completion.Command(command{Group: other, Summary: "Set up Tab completion for bash."}),
		guide.Command(command{Group: other, Summary: "Print how AI agents should use j-mon."}, guideDoc),
		jcli.NewCommand(command{Name: "version", Group: other, Summary: "Print the j-mon version."}, struct{}{},
			func(_ context.Context, c *jcli.Call, _ *struct{}) error {
				_, err := fmt.Fprintf(c.Stdout, "j-mon %s\n", Version)
				return err
			}),
	)
	if err != nil {
		return nil, err
	}
	return &jcli.App[*jcli.Call]{Table: table, Intro: intro, Outro: outro(), OnError: output.Errors(output.AskedForJSON)}, nil
}
