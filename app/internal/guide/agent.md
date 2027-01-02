# j-mon guide for AI agents

j-mon shows metrics and logs from the user's servers. This guide is compiled
into the binary you are running, so it matches this version.

## Short version

`j-mon guide --short` prints just this section. The full guide adds how to read
the results, and every command and flag.

    j-mon pulls                                       # known servers: id (ssh destination)
    j-mon problems -pull <dest>                       # what is wrong, worst first
    j-mon problems <server>                           # one server, with the figures behind what is fine
    j-mon status -pull <dest>                         # one line per server
    j-mon host <server> -pull <dest>                  # one server: services, disks, processes
    j-mon logs -ssh <dest> -since -10m -print         # every service on one timeline
    j-mon routes -ssh <dest> -since -1d               # slow and failing HTTP routes

- **Pull first.** `status`, `problems` and `host` show what was last pulled,
  which may be old. `-pull <dest>` fetches everything sampled since then, so
  there are no gaps. `-pull` alone, at the end or before another flag, does so
  for every server that `pulls` lists. `logs` and `routes` always read the server directly.
  `pull` and `problems -pull` also read the logs, and keep the error counts and
  requests that `problems` checks, but not the lines. `pull -follow`, `serve`,
  and `-pull` on other commands don't: `problems -logs` reads them then.
- **Two names.** A server has an id, which `status` lists, and an ssh destination
  (`user@host` or an ssh alias). They often differ, but once it has been pulled
  either works for `<dest>` and `<server>`. Neither is the name of an app on it.
- **In a script, add `-o json`** to `status`, `problems` or `host` rather than
  parsing the tables. `null` is unknown, not 0, and the figures of a server whose
  `status` is `stale` are old.
- **Before and after a deploy or change**, run `problems -pull <dest>` and
  compare. Afterwards also read the logs since the change: `problems` can miss a
  short outage that is already over.
- **`-source` takes the names `host` shows**, such as `backend`, or a container's
  full name, such as `shop-backend-1`. A name that nothing has logged under fails
  and lists the names there are. If `backend` is refused but `shop-backend-1` is
  listed, `<dest>` is not one of the names in `pulls`; use the full name.
- **Ask the user before** `hide`, `unhide`, `mute` or `unmute` (they change what
  the user sees), and before starting `serve` or pulling from a server that
  `pulls` doesn't list: only one collector may pull from each server.
- `watch`, `explore` and `problems -watch` are for people. Don't run them.

## Checking a change

    j-mon problems -pull <dest>                       # before: note what is already wrong
    ... make the change ...
    j-mon problems -pull <dest>
    j-mon logs -ssh <dest> -since -10m -level warn -print

In a script, add `-exit-code` to `problems`: 0 is clear, 4 is problems, and 5 is
no problems found but some server could not be checked. Without it, finding
problems still exits 0. "NOT CHECKED" in the output means unknown, not fine;
usually the samples are old and need a `-pull`.

`problems` compares the last 15 minutes of errors with the hour before, so run it
again a few minutes after a change, once there has been some traffic.

## Reading logs

    j-mon logs -ssh <dest> -since -1h -level error -print
    j-mon logs -ssh <dest> -since -1h -q timeout -print
    j-mon logs -ssh <dest> -since -1h -source <service> -print
    j-mon logs -level warn -print app.log app.log.1.gz

- Lines look like `source:time LEVEL message key=value`, merged from every
  service. `-raw` prints JSON lines as they were logged.
- `-since` takes what `journalctl --since` does: `-10m`, `-6h`, `yesterday`.
  It defaults to an hour. There is no end time.
- `-level` also hides lines that have no level, such as plain access logs. For
  the full picture around a moment, leave it out.
- Health checks and the operating system's own lines are left out. `-health` and
  `-system` include them.
- With `-print` it stops at the newest line. Only add `-follow` if you will stop
  it yourself.
- Output can be thousands of lines. Narrow it with `-since`, `-level`, `-q` or
  `-source` before reading it.

## Slow and failing routes

    j-mon routes -ssh <dest> -since -1d
    j-mon routes -ssh <dest> -since -1d -route "GET /orders/:id" -print
    j-mon routes -ssh <dest> -split "2026-12-30 14:05"

- The second form prints that route's slowest and failed requests.
- The third compares each route before and after a time, such as a deploy. It
  also takes `14:05` (today) or `-2h`; before is 7 days unless `-since` is given.
  Check its 5XX column too: a route can get faster by failing.
- Only JSON request logs with a method, route, status and duration count.
- Slowest p95 first. `-sort total` puts first what takes the most time overall,
  such as a moderately slow route that is called constantly; `-sort requests`
  the busiest.
- Routes with fewer than 10 requests are left out; `-min 1` shows them all.
- To pick a service, add its name at the end, as for `-source`.

## From a symptom to its cause

1. `problems -pull <dest>` says what is wrong and on which server.
2. `host <server>` shows whether a service restarted (SINCE, RESTARTS), is near
   its memory limit, or the disk is full. Its trend covers the last 360
   samples (about an hour); `-history` reads more or fewer.
3. `logs` around that time shows why. Log times are often in UTC.

If a pull fails, `j-mon pulls` shows its history and errors. Reading logs over
SSH needs `ssh <dest>` to work without a password prompt.
