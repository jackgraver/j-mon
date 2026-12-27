package startup

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	jcli "github.com/jackgraver/j-cli"

	"j-mon/internal/config"
	"j-mon/internal/logs"
	"j-mon/internal/pull"
)

const intro = "j-mon " + Version + " — metrics and logs from your servers."

const pullDetails = `Targets are ssh destinations (user@host, or a ~/.ssh/config alias), or "local"
to run the agent on this machine. With none given, J_MON_PULL is used.`

const exploreDetails = `Pick a host and a service, put the cursor on a spike or a restart, and press
enter for that service's logs around that moment. The logs are read over SSH
from where the host was last pulled, or from -ssh.`

const serveDetails = `With -pull (or J_MON_PULL) it keeps an SSH session open to each agent and
stores samples as they are taken. It always accepts OpenTelemetry metrics
pushed to /v1/metrics too. An agent deletes what has been stored, so only one
collector may pull it: elsewhere, unset J_MON_PULL and read this one with
-remote. Pass -pull '' to only receive.`

const problemsDetails = `Worst first: disks that are full or soon will be, containers and services that
are down or keep restarting, sustained load, network errors, hosts that have gone
quiet, and j-mon's own trouble collecting: samples lost, or pulls that fail or
have become slow. What could not be checked is listed too, so that it is never
mistaken for fine.

-logs also compares each service's error rate over the last 15 minutes with
the hour before, and each HTTP route's times and 5xx responses over the last day
with the week before (see "j-mon routes"). That runs "j-mon-agent logs" on each
host over SSH, using the target it is pulled from, and can take a while.

With -exit-code the exit status is 4 if there are problems, and 5 if there are
none but some host could not be checked.`

func outro() string {
	return fmt.Sprintf(`The metrics commands read the SQLite file directly by default, or a remote
collector's API with -remote. With -pull (or J_MON_PULL) they fetch from the
agents over SSH first, and watch keeps a live session open to each. serve
does the same all the time, for other machines to read with -remote.

Environment:
  J_MON_ADDR       Listen address for serve (default %s)
  J_MON_DB         SQLite path (default %s)
  J_MON_TOKEN      Shared bearer token for agents and readers
  J_MON_REMOTE     Collector URL for the metrics commands
  J_MON_SSH        Where explore reads logs, as for its -ssh
  J_MON_RETENTION  How long to keep samples, e.g. 720h (default %s)
  J_MON_PULL       Agents to pull from: ssh destinations, comma-separated
  J_MON_AGENT_CMD  Command run on the agent host (default "%s")
  J_MON_LOG_FILE   Log of what the collector did, or "off" (default %s)`,
		config.DefaultAddr, config.DefaultDBPath(), config.DefaultRetention, pull.DefaultAgentCommand, config.DefaultLogFile())
}

type dbOpts struct {
	DBPath string `flag:"db" env:"J_MON_DB" value:"path" help:"path to the SQLite database"`
}

type hideOpts struct {
	All bool `flag:"all" help:"include the services left out with \"j-mon hide\""`
}

type logFileOpts struct {
	LogFile string `flag:"log-file" env:"J_MON_LOG_FILE" value:"path" help:"log of what the collector did, for \"j-mon logs\"; \"off\" for none"`
}

type agentOpts struct {
	logFileOpts
	AgentCommand string    `flag:"agent-cmd" env:"J_MON_AGENT_CMD" value:"command" help:"command run on the agent host"`
	Retention    retention `flag:"retention" env:"J_MON_RETENTION" value:"duration" help:"how long to keep samples after a pull; 0 keeps them forever"`
}

type serveOpts struct {
	Addr string `flag:"addr" env:"J_MON_ADDR" value:"host:port" help:"listen address"`
	dbOpts
	Token          string        `flag:"token" env:"J_MON_TOKEN" secret:"true" help:"shared bearer token agents must present"`
	AllowAnonymous bool          `flag:"allow-anonymous" help:"serve without authentication (not for public networks)"`
	Retention      retention     `flag:"retention" env:"J_MON_RETENTION" value:"duration" help:"how long to keep samples; 0 keeps them forever"`
	PruneInterval  time.Duration `flag:"prune-interval" help:"how often to sweep expired samples"`
	Pull           string        `flag:"pull" env:"J_MON_PULL" value:"targets" help:"agents to collect from continuously over SSH, comma-separated (user@host, or \"local\")"`
	AgentCommand   string        `flag:"agent-cmd" env:"J_MON_AGENT_CMD" value:"command" help:"command run on the agent host"`
	logFileOpts
	Verbose bool `flag:"v" help:"log at debug level"`
}

type pullOpts struct {
	dbOpts
	agentOpts
	Follow  bool `flag:"follow" help:"stay connected and store samples as they are taken, until interrupted"`
	Verbose bool `flag:"v" help:"log at debug level"`
}

type displayOpts struct {
	dbOpts
	Remote  string `flag:"remote" env:"J_MON_REMOTE" value:"url" help:"read a remote collector's API instead of -db"`
	Token   string `flag:"token" env:"J_MON_TOKEN" secret:"true" help:"bearer token for -remote"`
	History int    `flag:"history" help:"samples of history to read per host"`
	// Pull is not a []string because lists may also be split at spaces, on
	// the command line too: see config.SplitTargets.
	Pull string `flag:"pull" env:"J_MON_PULL" value:"targets" help:"agents to pull from over SSH first, comma-separated (user@host, or \"local\")"`
	hideOpts
	agentOpts
}

func (o *displayOpts) targets() []string { return config.SplitTargets(o.Pull) }

type watchOpts struct {
	displayOpts
	Interval time.Duration `flag:"interval" help:"how often to redraw"`
}

type problemsOpts struct {
	displayOpts
	Logs     bool          `flag:"logs" help:"also look in each host's logs, over SSH, for rising errors and slow or failing routes"`
	ExitCode bool          `flag:"exit-code" help:"exit 4 if there are problems, 5 if a host could not be checked"`
	Watch    bool          `flag:"watch" help:"redraw on an interval until interrupted"`
	Interval time.Duration `flag:"interval" help:"with -watch: how often to redraw"`
}

// problemsHistory reaches 20 minutes back even at a 2s interval, which older
// installs set: enough for the longest window a problem rule judges samples
// over.
const problemsHistory = 600

type exploreOpts struct {
	dbOpts
	Remote string   `flag:"remote" env:"J_MON_REMOTE" value:"url" help:"read a remote collector's API instead of -db; logs still come straight from the host"`
	Token  string   `flag:"token" env:"J_MON_TOKEN" secret:"true" help:"bearer token for -remote"`
	Pull   string   `flag:"pull" env:"J_MON_PULL" value:"targets" help:"agents to pull from over SSH first, comma-separated (user@host, or \"local\")"`
	SSH    []string `flag:"ssh" env:"J_MON_SSH" value:"[host=]dest" help:"where to read logs, if not where the host was pulled from: an ssh destination, or one per host id as host=destination"`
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
	problemsDisplay := display
	problemsDisplay.History = problemsHistory

	const (
		metrics   = "Metrics"
		logGroup  = "Logs"
		collector = "Collecting"
		other     = "Other"
	)
	table, err := jcli.NewTable("j-mon", []string{metrics, logGroup, collector, other},
		jcli.NewCommand(command{Name: "status", Group: metrics, Interrupt: true,
			Summary: "Print a one-line-per-host overview of the fleet."}, display, status),
		jcli.NewCommand(command{Name: "problems", Group: metrics, Interrupt: true,
			Summary: "List what is wrong across every host, worst first.", Details: problemsDetails},
			problemsOpts{displayOpts: problemsDisplay, Interval: DefaultWatchInterval}, problems),
		jcli.NewCommand(command{Name: "watch", Group: metrics, Interrupt: true,
			Summary: "Redraw the overview on an interval (live view)."},
			watchOpts{displayOpts: display, Interval: DefaultWatchInterval}, watch),
		jcli.NewCommand(command{Name: "host", Group: metrics, Args: "<id>", MinArgs: 1, MaxArgs: 1, Interrupt: true,
			Summary: "Print everything known about one host."}, display, host),
		jcli.NewCommand(command{Name: "explore", Group: metrics, Args: "[host [service]]", MaxArgs: 2, Interrupt: true,
			Summary: "Chart a service's history and open its logs at any point.", Details: exploreDetails},
			exploreOpts{dbOpts: db, agentOpts: agent}, exploreCommand),
		jcli.NewCommand(command{Name: "apps", Group: metrics, Args: "[name]", MaxArgs: 1, Interrupt: true,
			Summary: "List apps sending metrics, or show one app's HTTP routes and metrics.", Details: appsDetails},
			appOpts{dbOpts: db, Window: timeWindow(DefaultWindow)}, apps),
		jcli.NewCommand(command{Name: "metric", Group: metrics, Args: "<name>", MinArgs: 1, MaxArgs: 1, Interrupt: true,
			Summary: "Show any app metric, one line per set of labels."},
			metricOpts{appOpts: appOpts{dbOpts: db, Window: timeWindow(DefaultWindow)}}, metric),
		jcli.NewCommand(command{Name: "hide", Group: metrics, Args: "[rule...]", MaxArgs: jcli.Unlimited,
			Summary: "Leave services out of every view, or list what is left out.", Details: hideDetails}, struct{}{}, hide),
		jcli.NewCommand(command{Name: "unhide", Group: metrics, Args: "<rule...>", MinArgs: 1, MaxArgs: jcli.Unlimited,
			Summary: "Remove rules added with hide."}, struct{}{}, unhide),
		logs.Command(logGroup, Version, stdin),
		jcli.NewCommand(command{Name: "routes", Group: logGroup, Args: "[service or path ...]", MaxArgs: jcli.Unlimited,
			Summary: "Show how slow each HTTP route is and how often it fails, from request logs.", Details: routesDetails},
			routesOpts{dbOpts: db, Since: "-7d", Min: 10}, routes(stdin)),
		jcli.NewCommand(command{Name: "pull", Group: collector, Args: "[target...]", MaxArgs: jcli.Unlimited, Interrupt: true,
			Summary: "Fetch spooled samples from agents over SSH.", Details: pullDetails},
			pullOpts{dbOpts: db, agentOpts: agent}, pullCommand),
		jcli.NewCommand(command{Name: "pulls", Group: collector, Args: "[server]", MaxArgs: 1, Interrupt: true,
			Summary: "List past pulls and live connections, newest first.", Details: pullsDetails},
			pullsOpts{dbOpts: db, Limit: DefaultPulls}, pulls),
		jcli.NewCommand(command{Name: "serve", Group: collector, Interrupt: true,
			Summary: "Collect all the time, and serve what was collected over HTTP.", Details: serveDetails},
			serveOpts{Addr: config.DefaultAddr, dbOpts: db, Retention: agent.Retention, PruneInterval: config.DefaultPruneInterval, AgentCommand: agent.AgentCommand, logFileOpts: logFile}, serve),
		jcli.NewCommand(command{Name: "version", Group: other, Summary: "Print the j-mon version."}, struct{}{},
			func(_ context.Context, c *jcli.Call, _ *struct{}) error {
				_, err := fmt.Fprintf(c.Stdout, "j-mon %s\n", Version)
				return err
			}),
	)
	if err != nil {
		return nil, err
	}
	return &jcli.App[*jcli.Call]{Table: table, Intro: intro, Outro: outro()}, nil
}
