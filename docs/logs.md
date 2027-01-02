# Logs

The log half of j-mon: reading the logs services on a server produce, and
finding what matters in them.

## Status

`j-mon logs` (`../app/internal/logs`) reads log files or stdin and shows them in
a Bubble Tea TUI with live search. On the server, the offsite agent
(`j-mon-agent logs`) reads the journal and emits one JSON line per entry, and
the viewer runs it over SSH itself:

```
j-mon logs -ssh st-vps                              last hour, then live
j-mon logs -ssh st-vps -since -6h -source backend -level warn
j-mon logs -ssh st-vps -print -q timeout            grep-style, no follow
```

`-ssh` takes an ssh destination, or the id of a server j-mon has pulled from.

**Use `-ssh` rather than piping from ssh.** In `ssh user@host j-mon-agent logs |
j-mon logs` both programs read the terminal: ssh forwards keystrokes to the
remote command, and each key goes to whichever reads first, so keys meant
for the viewer vanish. `-ssh` runs ssh with stdin on /dev/null, holds its
stderr until the viewer exits (so an auth error does not scribble over
the screen), and kills it on quit rather than leaving it until the next
line arrives. `ssh -n` makes the pipe form work if you need it.

Not built yet: a `pull` for logs, keeping a local cache and the last
cursor, so repeated pulls fetch only what is new (see Next).

## On the server: journald is the log store

Decided: logs stay where the server already keeps them, in journald, and
j-mon-agent reads them in place. The backlog of metrics is deleted once
collected; logs are a history you search later and are far larger, so copying them into a backlog too would store everything twice
and compete with the workload for disk I/O.

- **Docker uses the journald log driver** (`agent/deploy/docker-daemon.json`,
  `tag` set to the container name, and the compose project and service
  labels copied into each entry, so `src` is `backend` rather than
  `simple-track-backend-1`; containers created before that setting keep
  their full name). Everything on the monitored server except
  Caddy is Docker; Caddy is a systemd unit and logs to the journal
  natively. `docker logs` keeps working with this driver.
- **journald is capped at 2G and 30 days, persistent, with no rate limit**
  (`agent/deploy/journald-j-mon.conf`). The server has 25 GB.
- **The pull user is in `systemd-journal`**, which grants reading the
  journal and nothing else. Reading Docker's json-file logs directly would
  have needed root or the `docker` group, which is root in all but name.
- `install.sh` sets up the group and journald. It does not switch Docker's
  driver: that restarts every container, so it prints the steps instead.

Why journald over reading Docker's json files: a resumable cursor
(`--after-cursor`) instead of tracking inode + offset across rotations; one
disk cap for the server; time and per-service filtering done there; and
non-Docker services covered by the same path.

## Line format (`j-mon-agent logs` → viewer)

One JSON object per line. Written by `../agent/src/logs.rs`, read by
`../app/internal/logs/logline` (`unwrapJournal`); change both together.

```
{"cursor":"s=…","t":1763287200123456,"src":"web","stream":"stderr","pri":3,"msg":"…"}
```

| field | meaning |
|---|---|
| `cursor` | journald's, opaque. Pass it back as `--after-cursor` to resume. |
| `t` | microseconds since the epoch, when journald received it |
| `src` | compose service, else container name, else systemd service without `.service`, else syslog identifier, else command |
| `stream` | `stdout`/`stderr`, containers only |
| `pri` | syslog priority 0–7, **only when the program chose it** |
| `sys` | `true` on the operating system's own lines, absent otherwise |
| `msg` | the message; Docker's 16 KiB partial lines rejoined |

`pri` is left out for output journald captured from a stream, because that
priority is set by stream, not content: Docker marks every stderr line 3
("error"), and a unit's stdout gets 6 regardless. Many apps log routine
output to stderr. So the viewer takes the level from the text, and uses
`pri` only when the text gives none.

In the viewer, each `src` becomes its own source (label, header count,
`-print` prefix), and continuation lines only continue their own
service's entries, since a server's journal interleaves services.

## Using the viewer

```
j-mon logs [-q search] [-level warn] [-print] [path ...]
```

- Paths are files (plain or gzip, detected by content), or directories,
  whose regular files are read with rotations oldest first
  (`app.log.2.gz`, `app.log.1`, `app.log`). `-` or no path reads stdin, in
  which case keys are read from `/dev/tty`.
- Several sources are interleaved into one timeline by timestamp.
- `-source` takes the names `j-mon host` shows. Where Docker does not copy the
  compose labels into the journal, lines are filed under the container's name
  only, so the collector's database is asked which containers a service has. A
  name it does not know is looked for in the journal, and if nothing there has
  it, the command fails and lists the names there are. `routes` does the same.
- When stdout is not a terminal (or with `-print`) the matching lines are
  printed instead, so the same flags work in a pipeline.
- Flags may come before or after paths. Everything after `--` is a path, for
  names that start with a dash.
- Exit status: 0 success, 1 failure, 2 a bad flag.

Keys: `/` search (live, as you type), `l`/`L` step the minimum level, `s`
show/hide system lines, `h` show/hide health checks, `esc` removes the search and then the level,
`enter` shows one line in full (JSON pretty-printed), `g`/`G` top/bottom,
`q` quit.

**JSON lines are shown as a summary**, not raw: `2026-11-30T10:00:00.500Z
request event=http.request method=GET route=/media/:id status=404 …`. Time and
level come out of the object (the level is the badge); `msg` leads, then
`event`/`method`/`route`/`status`/`latency_ms`/user/`err`, then the other keys
in their original order; nested values stay compact JSON. `Entry.Text` keeps
the original, and a search matches either form (`status=404` or
`"status":404`). `enter` lays the line out as an aligned key table with
arrays one item per row (`db_repeated`, `db_calls`). `-print` writes the
summary with the level added (`time LEVEL msg k=v …`), which is the form to
use from a script or an AI agent; `-raw` prints the original JSON instead.
Code: `internal/logline/fields.go`.

**Around a moment.** `j-mon explore` opens the same viewer on one service's
lines from 5 minutes before a chosen metric reading to 5 minutes after it. It
starts on the first line of the stretch the reading was measured over (marked
`│`), or the last line before it if nothing was logged then. `+`/`-` step the
window through 1, 5, 15 and 60 minutes either side, `m` goes back to the
metrics at the selected line, and `esc` or `q` to where you were on the chart.
It is not live.

- Times are sent as seconds since the epoch and compared with `t`, so no
  timezone is involved. `Entry.Received` holds `t`; `Entry.Time` may come from
  text that leaves its zone out.
- A container's lines carry its compose service as `src`, or its own name if
  it was created before Docker copied the labels, so both are asked for.
- `j-mon-agent logs` has no `--until`: `j-mon` stops reading at the first
  line past the window. Its `--source` misses what systemd and the kernel say
  *about* a service (`Main process exited`, OOM kills), which carry the
  service in `UNIT=` or only in their text. Both are worth adding there.

**Live.** Stdin alone is read as it arrives, never to the end first, since
`--follow` never ends. Lines are parsed and filtered as they come, only the
new ones; the view follows while the cursor is on the newest line and
stays put once you scroll up. The header says `● live`, then `ended`.

## Routes, from request logs

```
j-mon routes -ssh st-vps                              every service that logs requests, last 7 days
j-mon routes -ssh st-vps -since -30d backend          one service, further back
j-mon routes -ssh st-vps -sort total                  what takes the most time overall
j-mon routes app.log app.log.1.gz                     log files, or stdin
j-mon routes -ssh st-vps -route "GET /orders/:id"     the log lines of its slowest requests
j-mon routes -ssh st-vps -split "2026-12-30 14:05"    each route before and after a time
```

Requests, median, p95, maximum, the time all requests took together, the share
of it spent in the database, and 4xx and 5xx responses. Slowest p95 first, or
by `-sort total` or `-sort requests`. Nothing is stored, so it looks back only
as far as the journal does.

**What counts as a request line.** A JSON object with all of these, whichever
app wrote it. Names ignore case, and may start with `http.` or `http_`.

| part | names |
|---|---|
| method | `method`, `request.method`, `request_method` |
| route | `route`, `route_pattern`, `path_template`; else a path: `path`, `url`, `uri`, `url.path`, `request_uri`, `target` |
| status | `status`, `status_code`, `statusCode`, `response.status_code` |
| duration | `latency`, `duration`, `elapsed`, `took`, `response_time`, `request_time`, `request_duration`, with a unit: `_ms`, `_us`, `_ns`, `_s`, `_seconds`; or without, if the value has one (`"12.5ms"`) |
| database, optional | `db`, `db_time`, `db_duration`, `database`, with a unit as above |

- **A line without a clear duration is left out**, plain access logs (nginx,
  Gin) included. `"duration": 12` could be any unit.
- **Log the route's pattern if you can.** From a bare path, numbers, UUIDs and
  long tokens become `:id`; names can't be told from routes. Past 2,000 routes
  the rest are counted together.
- An empty `route` is shown as `(no route)`. Successful health checks,
  websockets (101) and absolute URLs, which are requests the app made, are left
  out.
- Routes with fewer than 10 requests are counted under the table but not
  listed (`-min`).

**What is read.** With no service named, those the collector's database says run
on that server, and any that logged something in the last hour. Most services
log no requests, so each one's newest 5,000 lines are read first, and the rest
only if there was a request in them; it says which it stopped at. Naming a
service reads all of it.

**`-route`** opens the viewer on the route's 200 slowest requests and its 200
newest 5xx, slowest at the cursor; with `-print` or a pipe they are printed,
slowest first.

**`-split`** shows whether a change made routes faster: requests, p50, p95
and 5xx responses before and after a time, with the biggest change in p95 first,
faster or slower. A route can get faster by failing, so check the 5xx too.

- The time is `2026-12-30 14:05` or `14:05` (today) in your computer's time
  zone, one with its own zone (`2026-12-30T14:05:00Z`), or how long ago: `-2h`,
  `-3d`.
- Over `-ssh`, before is the 7 days up to the split; `-since` sets another
  start. After is everything since. Log files are read whole.
- A route with fewer than `-min` requests on one side is listed last, with "too
  few" for the change. With fewer on both it is only counted.

`j-mon problems` compares each route's last day with the week before; see
`../app/CLAUDE.md` for the rules.

## Layout

Everything is under `../app/internal/logs`:

- `command.go` declares the command and its flags; `logs.go` decides
  stdin-vs-files and viewer-vs-print; `remote.go` runs ssh;
  `excerpt.go` is a bounded read of one service.
- `journal` — runs `j-mon-agent logs` for the commands that aren't viewers.
- `requests` — request lines, and routes added up from them. The command is
  `../app/internal/cli/routes.go`.
- `load` — opening, gunzipping, directory expansion, line reading,
  interleaving several sources.
- `logline` — per-line level and timestamp detection. Stateful per
  source (Docker partial lines, continuation lines), so one `Parser` per
  source.
- `filter` — the search and level filter, and match spans for
  highlighting.
- `tui` — the viewer. Tests drive it through `Update` with key
  messages and read `View()`, as in j-cicd. `around.go` is the viewer around
  a moment, for embedding in another program.

## Decisions worth not re-litigating

- **No declared format.** Logs are whatever the services print, so every
  line is kept as text and parsing only *adds* a level and a time when it
  can recognise them. A wrong guess costs a mis-coloured line; a line
  nobody recognised still shows up and is still searchable. Recognised:
  Docker's json-file wrapper, JSON (zap, zerolog, pino numeric levels, slog,
  logrus, ECS, journald `-o json`), logfmt, plain-text level words and
  ISO/syslog/CLF timestamps, and HTTP access logs by status (5xx error, 4xx
  warn).
- **Docker's json-file format is unwrapped** too, for logs copied off a
  server that still uses the default driver. Its 16 KiB partial lines are
  rejoined, and its timestamp is put in front of the text as `docker logs
  -t` does — as is journald's for lines read with `-ssh`.
- **Plain-text level words must be uppercase or bracketed, and near the
  start** (first 120 bytes). "retrying after error" is message text, not
  the line's level; "ERROR" or "[error]" at the front is.
- **Continuation lines inherit level and time** from the entry above, so a
  level filter keeps a stack trace with its error. In a log whose lines
  carry timestamps, any line without one is a continuation; otherwise only
  indented lines and stack-frame shapes are. This is judged on the
  application's text, before Docker's own stamp, which every line has.
- **A level filter hides lines with no level.** "Warnings and up" should not
  be padded with unclassified noise; `esc` brings them back.
- **Search is a smart-case substring**, as in ripgrep and vim: lowercase
  ignores case, any uppercase makes it exact. Not a regex, on purpose, for
  v1. **It also matches the source name**, so `backend` finds everything the
  backend logged, which rarely says "backend" in its own text.
- **The operating system's lines are hidden by default** (`s`, or
  `-system`). Measured on st-vps over an hour: 3,660 lines, of which 127
  were the apps (frontend, backend, Caddy). The rest was systemd (each SSH
  login starts a user session, ~25 lines), firewall blocks from the
  kernel, sshd/logind, the Docker daemon and containerd. j-mon-agent marks
  them `sys`, since only the journal knows a line's transport and unit:
  the kernel, login sessions and the per-user systemd, and a fixed list
  of OS programs (`SYSTEM_PROGRAMS` in `agent/src/logs.rs`, plus any
  `systemd-*`). Everything else — containers, Caddy, anything installed
  later — is the server's own and shown without configuring anything, except
  services left out with `j-mon hide`, which are treated as system lines too.
- **Health checks are hidden by default** (`h`, or `-health`). A container
  probed every 10s buries its real traffic. A probe is a request to
  `/health`, `/healthz`, `/ready`, `/livez`, `/ping` and similar, or a GET
  from loopback: inside a container real traffic arrives from the bridge
  through the reverse proxy, so loopback is the HEALTHCHECK. The header
  counts what is hidden.
- **Gin request lines** (`[GIN] 2026/11/16 - 21:12:45 | 401 | ...`) are
  graded by status like access logs and their timestamp is read. Without
  that, a Gin line following a timestamped slog line was taken for its
  continuation and inherited its level.
- **Everything is loaded into memory.** Fine for the logs one server keeps;
  lines over 1 MiB are cut, not dropped.

## Next

- Pulling logs: run `ssh <destination> j-mon-agent logs --after-cursor C`,
  append to `~/.local/share/j-mon/logs/<server-id>/YYYY-MM-DD.jsonl.gz`, store
  the last cursor; first pull uses `--since`. A flag opens the cache. The cache
  files are the line format above, so the viewer already reads them.
- Remote search for what is older than the cache (`journalctl --grep` via
  `j-mon-agent logs`), live follow in the TUI, regex search.
