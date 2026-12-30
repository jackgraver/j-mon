package logs

import (
	"context"
	"os"

	cli "github.com/jackgraver/j-cli"

	"j-mon/internal/config"
	"j-mon/internal/logs/requests"
)

const details = `Paths may be files (plain or gzip), or directories, whose files are read in
rotation order. Several sources are interleaved by timestamp. With no path,
or a path of "-", logs are read from stdin:

    j-mon logs /var/log/nginx
    j-mon logs -level warn app.log app.log.1.gz
    docker logs web 2>&1 | j-mon logs
    j-mon logs -print -level error -q timeout app.log
    j-mon logs -ssh st-vps                       a server's last hour, then live
    j-mon logs -ssh st-vps -since -6h -source backend

Stdin is read as it arrives, so a following pipe keeps the viewer live.
Prefer -ssh to piping from ssh: piped, ssh also reads the keyboard and
swallows keys meant for the viewer (or use ssh -n).`

type options struct {
	Query   string   `flag:"q" value:"text" help:"start with this search (smart-case substring)"`
	Level   string   `flag:"level" value:"level" help:"start with this minimum level: debug, info, warn, error"`
	Raw     bool     `flag:"raw" help:"with -print: print JSON lines as they are, not as \"time LEVEL msg key=value ...\""`
	Print   bool     `flag:"print" help:"print matching lines instead of opening the viewer (default when stdout is not a terminal)"`
	Health  bool     `flag:"health" help:"include health checks and local probes (hidden by default; h toggles them in the viewer)"`
	System  bool     `flag:"system" help:"include the operating system's own lines from a server's journal (kernel, logins, systemd, sshd), and services left out with \"j-mon hide\" (hidden by default; s toggles them in the viewer)"`
	Host    string   `flag:"ssh" value:"server" help:"read the logs of this server (its id in \"j-mon status\", user@host, or a ~/.ssh/config alias), by running \"j-mon-agent logs\" on it over ssh"`
	Since   string   `flag:"since" value:"time" help:"with -ssh: how far back to start (anything journalctl --since takes)"`
	Follow  bool     `flag:"follow" help:"with -ssh: keep streaming new lines (in -print mode only when given)"`
	Sources []string `flag:"source" value:"name" help:"with -ssh: only this service, container or unit"`
	Collector
}

// Collector is where to look up a server named by its id, and which containers
// a service named with -source has.
type Collector struct {
	DBPath string `flag:"db" env:"J_MON_DB" value:"path" help:"with -ssh: the SQLite database that knows the servers and their services"`
	Remote string `flag:"remote" env:"J_MON_REMOTE" value:"url" help:"with -ssh: ask the collector (j-mon serve) at this URL instead of -db"`
	Token  string `flag:"token" env:"J_MON_TOKEN" secret:"true" help:"bearer token for -remote"`
}

// LookUp asks a collector for the ssh destination of server, which may be its
// id, and what it saw running there. If it can't tell, that's server itself
// and nothing.
type LookUp func(ctx context.Context, c Collector, server string) (target string, services []requests.Service)

// Command is `j-mon logs`. group is the help section it is listed under and
// version is shown in the viewer.
func Command(group, version string, stdin *os.File, lookUp LookUp) *cli.Command[*cli.Call] {
	return cli.NewCommand(cli.Command[*cli.Call]{
		Name: "logs", Group: group,
		Summary: "Browse and search a server's logs, or log files of any format.", Details: details,
		Args: "[path ...]", MaxArgs: cli.Unlimited,
	}, options{Since: "-1h", Follow: true, Collector: Collector{DBPath: config.DefaultDBPath()}}, func(ctx context.Context, c *cli.Call, o *options) error {
		return view(ctx, c, o, version, stdin, lookUp)
	})
}
