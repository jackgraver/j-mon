# app

`j-mon`, the collector and the viewer. The collector pulls metrics from the
offsite agent (`j-mon-agent`, see `../agent/CLAUDE.md`) on every monitored
server over SSH, or receives them over HTTP, and saves them to the database. The
viewer shows them in the terminal. `j-mon logs` is the log viewer;
`../docs/logs.md` covers it, and this file the rest.

The collector does not need to run all the time: offsite agents keep a backlog
until it next pulls. It can, on a machine that stays on: `../docs/always-on.md`.

## Commands

    j-mon pull user@host          # fetch each server's backlog, confirm it, exit
    j-mon pull -follow user@host  # stay connected, save samples as they are taken
    j-mon status -pull user@host  # pull, then the "anything on fire?" view
    j-mon status -pull            # the same, from every server pulled before
    j-mon problems -pull user@host # what is wrong across every server, worst first
    j-mon problems web-01 -logs   # one server, with the figures behind what is fine
    j-mon watch -pull user@host   # live view, with a live connection to each server
    j-mon host web-01             # everything known about one server
    j-mon explore web-01 backend  # chart a service, open its logs at a spike
    j-mon hide do-agent 'bak-*'   # leave services out; alone, lists the rules
    j-mon mute -for 1d 3fa9c      # leave a known problem out of problems; alone, lists them
    j-mon apps [name]             # apps sending metrics, or one app's routes
    j-mon metric <name>           # any app metric (see ../docs/app-metrics.md)
    j-mon logs -ssh user@host     # a server's logs, live (see ../docs/logs.md)
    j-mon pulls [server]          # past pulls: what they brought, and how long they took
    j-mon routes -ssh user@host   # how slow and failing each HTTP route is, from its logs
    j-mon serve -token <tok>      # always-on collector: HTTP ingest and read API
    j-mon serve -pull user@host   # ...that also pulls continuously

`J_MON_PULL=user@host,other` makes `-pull` the default for the metrics commands
and `serve`, so `status` alone fetches first. These are ssh destinations
(`~/.ssh/config` aliases work) or `local`. The ssh runs with `BatchMode=yes`, so
a key that needs a passphrase must be in an ssh agent.

Once a server has been pulled, its id and its ssh destination both name it in
every command (`query.Destinations` one way, `serverID` the other). A name that
is one server's id and another's destination means the destination.

`j-mon completion install` sets up Tab completion. Its lookups are in
`internal/startup/complete.go` and read only the local database, never the
network.

`-pull` alone, and `pull` with neither a destination nor `J_MON_PULL`, use the
known servers: where each server in the database was last pulled
(`host_targets`). `serve` needs its servers named, since it keeps collecting
from them and only one collector may. A word after `-pull` is always its value,
so it is `host web-01 -pull`, not `host -pull web-01`.

The metrics commands read the SQLite file directly by default, or a collector on
another machine over HTTP with `-remote <url> -token <tok>`. Both satisfy the
same `query.Source` interface, so the views cannot tell which they were handed —
`internal/api.TestClientMatchesStorage` is the contract test that keeps the two
readings identical.

Settings resolve flag, then environment (`J_MON_*`), then default. Exit status:
0 success, 1 failure, 2 a bad command line, 3 a bad environment variable, 130
or 143 when Ctrl-C or SIGTERM cut a command short. `serve`, `watch`,
`problems -watch` and `pull -follow` run until stopped, so for them that is 0.
`problems -exit-code` adds 4 for problems found, and 5 for none found but some
server not checked; without the flag, finding problems is still success. Muted
problems don't count.

`status`, `problems` and `host` take `-o json` (`../docs/json.md`), whose types
are in `internal/view/json.go`. A new figure in one of those views belongs there
too. With it, errors are JSON on stdout as well.

## Layout

- `main.go` — fixed entry point: a doc comment describing the app, then
  `func main() { startup.Run() }`. Don't add logic here.
- `internal/guide` — `agent.md` is what `j-mon guide` prints, for AI agents.
  Update it when a command it describes changes; a test parses its examples.
- `internal/startup` — `app.go` declares every command, flag and environment
  variable for [j-cli](https://github.com/jackgraver/j-cli), which parses
  them; `startup.go` runs the metrics and collecting commands.
- `internal/logs` — the `logs` command and its viewer; layout in
  `../docs/logs.md`. In it, `journal` runs `j-mon-agent logs`, `errcount`
  counts recent errors per service and `requests` finds HTTP requests and adds
  them up by route, for `routes` and `problems -logs`.
- `internal/protocol` — the contract between the offsite agent and the
  collector: OTLP decoding and encoding with the semconv names (`otlp.go`), the
  pull frame, and the `Report`/`Sample` types everything downstream works on.
  Changing the mapping means changing the offsite agent too. Start here.
  Services are in `service.go`. `series.go` is the other half of the receiver:
  it decides what is an app's, and decodes that.
- `internal/storage` — SQLite: schema, ingest, reads (where counters become
  rates), retention sweep. Services are in `services.go`, the thinned disk
  history that trends are read from in `filesystems.go`; `series.go` and
  `seriesread.go` are app metrics, in their own tables.
  Queries are in `sql/queries/` and tables in `sql/schema/`, compiled by sqlc
  into `db/`, which is never edited by hand: after changing anything under
  `sql/` or `sqlc.yaml`, run `go generate ./internal/storage`. sqlc takes a
  subquery or aggregate that can be NULL for one that can't, so wrap those in
  `CAST(COALESCE(...))`. Only the schema version check in `storage.go` is
  still SQL in Go.
- `internal/query` — the read-side types and the `Source` interface that
  both storage and the HTTP client implement. `routes.go` turns request
  histograms into per-route figures.
- `internal/api` — HTTP handlers (the OTLP/HTTP receiver and the read
  API), auth, request limits.
- `internal/client` — reads a *remote* collector's API as a `query.Source`.
- `internal/pull` — runs `j-mon-agent export` over SSH, saves each frame, and
  confirms it. `protocol.ParseAgentFrame` reads the frames, and leaves any it
  could read differently to protojson, which `serve` always uses; a field Decode
  starts to read has to be added there too. Validation is per sample: an invalid
  one is discarded and confirmed like the rest rather than blocking the batch,
  and nothing is confirmed that is not yet committed. `packed.go` is the packed
  format, which it asks for first, and the position in the offsite agent's
  backlog; `protocol/lz4.go` unpacks it. `meter.go` measures a pull from around
  that loop.
- `internal/logfile` — the collector's log file: rotation, sharing it between
  processes, and what is kept out of it.
- `internal/grade` — the thresholds, in one place for the views and the rules.
- `internal/mute` — the problems the user has muted, for `mute`, `unmute` and
  `problems`.
- `internal/problems` — the rules behind `j-mon problems`: pure functions from
  query data to `Problem`s with a stable id, a severity and a subject, and to
  `Unchecked` for what they could not judge. What is fine
  is said too, with its figures (`Checked`, in `checked.go`), so that no problems
  is a finding and not a shrug. `internal/cli/problems.go` gathers
  their input and `internal/view/problems.go` renders the result.
- `internal/view` — terminal rendering. Pure functions from query data to
  text; colour and width are passed in, not discovered.
- `internal/explore` — the `explore` TUI, from a metric to the logs behind
  it. `model.go` is state and keys, `chart.go` and `view.go` the drawing,
  `explore.go` where a server's logs are read from.
- `internal/cli` — the command implementations, including pull fan-out
  and the reconnecting live connections behind `watch -pull`, `pull -follow`
  and `serve -pull` (`pull.go`, `collect.go`). `history.go` records each
  connection for `j-mon pulls`.
- `internal/progress` — what commands that take a while say on stderr: rows
  redrawn in place at a terminal, plain lines that get rarer anywhere else.
  While one is running, write to the terminal through its `Around`.
- `internal/config` — defaults, and the checks on `serve`'s settings.

## Decisions worth not re-litigating

Most of these were settled against `../docs/agent-contract.md`, which carries the
longer reasoning.

- **SQLite**, via pure-Go `modernc.org/sqlite` (no CGO, so the binary still
  cross-compiles static with no C toolchain and nothing to install on the
  machine it runs on). WAL mode is not optional: it is what lets a CLI reader
  work against the file while the server writes to it. Neither is
  `synchronous=FULL`: a confirmation makes the offsite agent delete its copy, so
  a commit has to be on disk first.
- **New tables need no version bump**: the schema is applied on every `Open`
  with `IF NOT EXISTS`, so an existing database gains them and keeps its
  history (`TestOldDatabaseGainsServices`). Only changing a table does.
- **The schema is versioned** (`PRAGMA user_version`) and `Open` refuses a
  file written by a different version rather than failing later on a column
  that moved. There is no upgrade path yet, deliberately — while the
  protocol settles, telling the operator to start a fresh file beats
  silently reinterpreting old columns.
- **Timestamps are stored as epoch milliseconds** — compact,
  integer-sortable, no timezone ambiguity. All times handed back are UTC.
- **Counters are stored raw and rates derived on read.** This is the whole
  reason the protocol carries counters: if a sample is lost, the next diff
  spans the gap instead of leaving a hole. CPU is stored as seconds
  (OTLP's `system.cpu.time`), and percentages are ratios of deltas.
- **Process data is a snapshot, not a series.** One snapshot per server,
  replaced by a newer one, never one per sample — a busy server has 500+
  processes and high-cardinality command strings, and the question it answers is
  almost always about right now. A backfilled sample cannot overwrite a newer
  snapshot. Widening to full history later is a new table, not a reshape.
- **Services are a series, unlike processes.** There are few of them and
  "which one spiked at 3am" is the question, so `service_samples` keeps every
  reading, raw. `query.Source.ServiceHistory` reads it back
  (`GET /v1/hosts/{id}/services`); `HostStatus.Services` is only the present.
  A series is keyed by container name or unit, so it carries on across a
  deploy, while CPU is diffed only within one run of one container: after a
  restart or recreation it is unknown, not a spike.
- **Down is judged, not reported** (`query.ServiceReading.Problem`,
  `ServiceList.Gone`). A container someone stopped, or a job that exited 0 soon
  after starting, is not down; one that failed, or that ended by itself after an
  hour or more, is. The offsite agent cannot see a stopped systemd unit, so one
  that ran for an hour and then vanished counts as down for a day, which also
  covers one stopped on purpose.
- **Pull is the default transport; push stays.** A collector on your
  computer, behind NAT, cannot be reached by a server, but can always reach it,
  and SSH brings auth with it. An always-on collector pulls too (`serve -pull`).
- **A one-shot pull shows the view even if a server is unreachable.** Its
  rows grade stale, which is the finding. `pull`, and the metrics commands
  with `-pull`, also apply retention, since without `serve` nothing else
  sweeps.
- **Only one collector pulls from an offsite agent**, since what is confirmed is
  deleted. Every command that would pull refuses while `J_MON_REMOTE` is set,
  rather than letting one setting win. Two collectors that don't know of each
  other can only be noticed afterwards, from a jump in the backlog's sequence
  numbers.
- **`serve` records how its own pulling goes** (`pull_targets`,
  `query.TargetStatus`), so a silent server can be told from one the collector
  can't reach. Pulls made by other commands don't touch it: a view that was
  closed an hour ago is not a collector that stopped.
- **Every connection is in the pull history** (`pulls`, `query.Pull`),
  whichever command made it: written when it starts, every 30 seconds, and
  when it ends, so one the collector did not survive is left without an end.
  Failing to write it is logged and never fails the pull. It is pruned with
  the samples. See `../docs/metrics.md`.
- **The log file has at most one of each message per connection**, enforced by
  its handler, and none of `serve`'s HTTP requests. Both are otherwise as
  frequent as samples.
- **Auth is required to serve.** No token and no `-allow-anonymous` is a
  startup error, because the alternative — quietly accepting unauthenticated
  metrics — means anyone who can reach the port can forge or flood metrics.
- **`serve` binds loopback by default.** A collector should be exposed
  deliberately (reverse proxy with TLS, or a private network).
- **Timestamps from servers are trusted, within a day.** Ordering by their
  clocks is what makes buffered backfill land correctly. Samples stamped
  more than 24h in the future are rejected; past ones never are.
- **Sparklines use a fixed 0-100 scale.** An auto-fitted scale would make an
  idle server's 2-3% jitter look identical to a saturated one's, which is
  backwards for an overview.
- **Unknown is not zero.** A rate the collector cannot derive — a single
  sample, a reboot, a counter reset — renders as a dash, never `0 B/s`. A
  process's `io` is null when ptrace denied it, not zero. A stale server is
  graded unknown regardless of what its last numbers said, because a silent
  offsite agent is a finding and not a healthy server.
- **Some signals are graded on their own scale.** Steal warns at 5% and
  crits at 15%, against 75/90 for ordinary utilisation, because a few
  percent of stolen CPU means something a few percent of user CPU does not.
  Filesystem pressure is the worse of bytes and inodes, since a disk out of
  inodes fails writes with bytes to spare.
- **The overview has a flags column** so a red dot always has a visible
  cause. Steal, inode exhaustion, swap and moving error counters are
  exactly the problems a percentage column hides.
- **`problems` reports only what lasts**, unlike the overview's flags, which
  describe the latest sample. Load has to hold for most of 10 minutes, and
  errors have to add up. So a flag in `status` can be absent from `problems`.
- **Packet drops need a rate as well as a share of traffic**
  (`query.NetTally`), in `status` and `problems` alike: healthy cards drop
  broadcasts for years.
- **Hidden services are hidden by the reader** (`query.HideServices`), by rules
  in `~/.config/j-mon/hide` that `j-mon hide` and `unhide` edit. None by
  default. They are still collected and served, so changing the rules needs no
  deploy and brings their history back. The operating system's own units are
  different: the offsite agent never sends those.
- **A mute silences one `Problem.ID` in `problems`, and always lets a worse one
  through** (`internal/mute`): a muted warning is shown again once critical. It
  ends by itself, after 7 days unless told otherwise, and survives the problem
  coming and going. Mutes are in `~/.config/j-mon/mutes.json`. `problems` also
  keeps those it showed in `~/.cache/j-mon/problems.json`, which is how `mute`
  knows what a short ID stands for without pulling or reading logs again.
- **`problems` never says that all is well of a server it could not see.** With
  a destination in `pull_targets`, or `-pull`, an old sample is explained:
  silent, unreachable, or not being pulled. Without, it is judged as of that
  sample and says so (`Report.Old`), but still counts as not checked for
  `-exit-code`.
- **A disk is only predicted full from steady growth.** Two weeks of history,
  a median slope, both halves growing, growth beyond its own scatter, at least
  3 days of data, and never further ahead than the data reaches back. Log
  rotation, a single large file and a resize all look like growth to less.
- **`problems` also checks j-mon itself** (`problems/agent.go`, `pulls.go`), and
  only from what lasts or repeats: a day's backlog, one failed pull or one slow
  network is normal use. Losses count from when samples arrived, so that a week
  away hides none. Thresholds are in `../docs/metrics.md`.
- **A pull also reads logs, but keeps only what the rules need**
  (`internal/logs/logcheck`, table `log_checks`): error counts and requests, a few
  bytes each, so that `problems` works from the database. It reads 75 minutes of
  the journal, and 8 days of the services that log requests; after the first time,
  only what is newer than the last read. A key restricted to `j-mon-agent export`
  can't do it, and that is reported. A live pull doesn't read logs, so with one
  `problems -logs` is the way to refresh them.
- **Services are read 6 at a time, and the 75 minutes without `--lines`** unless
  there are too many: with it, journalctl walks back over that many entries,
  however few are recent.
- **A short burst of errors is shown, but isn't a problem** (`problems/bursts.go`,
  `Report.Bursts`): it has its own section, can be muted, and leaves the verdict
  and `-exit-code` alone. It takes 5 errors no more than 30 seconds apart, at
  three times the service's rate in the rest of the 75 minutes. It isn't called
  recovered, since a quiet log may only mean that nobody visited.
- **A route is compared with its own week before**, over a whole day, since a
  small app may get a few hundred requests a day. Slow means that the median
  passed the old p95, doubled, and rose by 200 ms; a slow tail alone is not
  reported. Failing means 5 or more 5xx at three times the old share, for one
  route or, if none stands out, the whole service. A route with under 10
  requests now or 30 before is "not checked". Replayed hourly over 17 days of
  a real app's logs, this reported two routes, for 15 hours in all.
- **`explore` finds logs from where the server was pulled.** Metrics are keyed
  by server id and logs need an ssh destination, so each pull records which
  server answered at which destination (`host_targets`), and
  `HostStatus.PulledFrom` carries it to local and remote readers alike.
  `-ssh`/`J_MON_SSH` overrides it. A server that only pushes, or a remote
  collector's `local`, is an error naming the flag rather than a guess at a
  destination.
- **`explore`'s chart fits its scale to the data**, unlike the sparklines:
  one service is compared with itself, and the top of the axis is labelled.
  A column shows its highest reading, never an average, so no spike is lost.
- **App metrics are generic series; server metrics are not.** The host tables
  are a known set of columns, graded and read together. Nothing is stored in
  both.
- **App metrics have no rollups.** Measured, not assumed: see
  `../docs/app-metrics.md`, and `TestSeriesScale` to measure again.
- **The views are a TUI in waiting.** Rendering is already a pure function
  of the data; `cli.redraw` is the loop around it. Moving to a TUI
  framework replaces that loop and keeps everything beneath it.

## Terminal output

`internal/view` lays out its own columns rather than using `text/tabwriter`,
because cells carry ANSI colour codes that occupy no visible space — widths
are measured with `visibleLen`, and padding goes *outside* a cell's style
wrapper so trailing whitespace can still be trimmed. Colour is suppressed
when stdout is not a terminal, and when `NO_COLOR` is set.

## Toolchain

Go 1.25, module `j-mon`. Its main direct dependencies:
`modernc.org/sqlite`, `j-cli`, and the official OTLP protobuf types
(`go.opentelemetry.io/proto/otlp`) with the protobuf runtime they need. Only
the `metrics`, `common` and `resource` packages are imported: the
collector-service package would pull in gRPC, and `MetricsData` is the same
message on the wire. Everything else is stdlib, and worth keeping that
way. The viewers use Bubble Tea and Lip Gloss v2: importing v1 makes every
command, not only the viewers, query the terminal's colours. `go test ./...` covers storage, protocol validation, the API, the
client/storage contract, and the renderers.

`Dockerfile` builds the server as a container image — `CGO_ENABLED=0`, which
the pure-Go SQLite driver is what makes possible. `../e2e` uses it to run the
collector against OTLP senders on a container network, and `../e2e/check.sh`
asserts over real HTTP the things unit tests can only assert in process:
which code comes back on each rejection, that a retried flush counts as a
duplicate, and that a `null` is still a `null` after JSON, SQLite and the
renderer have each had a turn at it.
