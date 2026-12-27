# Local end-to-end harness

Runs the collector and the things that report to it as separate containers on
a shared network, so the two halves of j-mon are exercised across a real HTTP
boundary — real sockets, real auth, real SQLite — rather than in one process.

Unit tests on either side already cover the pieces. What this catches is the
wiring between them, and the handful of properties that are only observable
end to end: that a retried flush is counted rather than written twice, that a
rejection carries a code a sender can branch on, and that a `null` is still a
`null` after crossing JSON, SQLite and a terminal renderer.

## What it covers

The offsite agent (`j-mon-agent`) never pushes: the collector pulls from it over
SSH (see `../docs/metrics.md`), and that path is covered by
`app/internal/pull`'s tests. What this harness covers is the collector's other
way in, the OTLP/HTTP receiver at `POST /v1/metrics`, plus the validation,
storage and views both ways share.

| | What it is |
|---|---|
| `collector` | The real collector, serving ingest and reads from a container. |
| `agent-sim` | An OTLP sender: `curl` plus a shell script producing the metrics j-mon-agent does, with fixed numbers to assert on. |
| `j-mon-agent` | The real offsite agent (profile `agent`). Shows that it builds for and runs in a container; it samples into its own backlog and nothing collects it. |

## Running it

```sh
docker compose up --build -d     # collector + two stand-in senders
./check.sh                       # 45 assertions over HTTP
docker compose down              # tear down; the database is ephemeral
```

`check.sh` exits non-zero on the first failing property and names what broke
rather than which line did. It needs `curl` and GNU `date` on your computer; the
rest runs inside the containers.

There is deliberately **no volume**: every `down` discards the database. That
is what you want from a fixture, and it sidesteps the collector's refusal to
open a file written by a different schema version — so a protocol change
needs no migration dance here, just `down` and `up`.

## Looking at it

The two stand-in senders report every 5s as `sim-web-01` (healthy) and
`sim-db-01` (in trouble). Each opens with a 30-sample backfill batch, the way a
sender that kept a backlog does after an outage, so the views have history
immediately instead of after three minutes of waiting.

```sh
# Every server — the "anything on fire?" view.
docker compose exec collector j-mon status

# Everything about one server: trends, filesystems, interfaces, process table.
docker compose exec collector j-mon host sim-db-01

# The same, redrawn live. Ctrl-C to stop.
docker compose exec collector j-mon watch

# Reading over HTTP instead of the SQLite file. Both satisfy query.Source,
# and this is the path -remote uses.
docker compose exec collector \
    j-mon status -remote http://127.0.0.1:8777 -token dev
```

`sim-db-01` is the interesting one. It is built to be in trouble on exactly
the axes the collector grades separately, so the overview's flags column
reads `steal 25%  inodes 99%  swap 75%  net errs +18` — four problems a
plain utilisation percentage would hide. Its disk cell says `99% / inodes`
because inodes, not bytes, are the binding limit.

Its process table is where the contract's sharp edges are visible:

```
 PID  USER       CPU%  MEM%   RSS  S           IO ↓/↑  COMMAND
1234  postgres  780.5   6.3  520M  R  1.0M/s / 256K/s  postgres: parallel worker
2048  www-data   12.5   1.2  100M  S              n/a  nginx: worker process
4096  ?           0.3  25.0  2.0G  S      0B/s / 0B/s  /opt/vendor/bin/daemon
  57  root        0.1   0.0    0B  I              n/a  [kworker/3:1]
```

Four things there are deliberate, and `check.sh` asserts each:

- **780.5%** — the collector shows a share of one core, which routinely exceeds
  100. On the wire it is a share of all of them: 1.95125 on four cores.
  Anything in the stack validating it against 100 would reject real data.
- **`n/a` on pid 2048 against `0B/s` on pid 4096** — the first had its I/O
  read denied by ptrace, the second genuinely did no I/O. Null is not zero,
  and the two must not look alike.
- **`?` for pid 4096's user** — the uid didn't resolve. Not `root`, not blank.
- **A server with a single sample shows CPU as `—`** — percentages are ratios of
  tick deltas, so one sample has no percentage to give. Unknown, not 0%.

### Other things worth poking

```sh
# Follow the stand-in senders reporting, and the collector logging each
# request with its status — a misconfigured sender's 401s are visible here.
docker compose logs -f agent-sim collector

# The real offsite agent, sampling inside a container.
docker compose --profile agent up --build -d j-mon-agent
docker compose logs -f j-mon-agent

# One sample from the real offsite agent and exit — the quickest look at what it
# collects, including the per-CPU and per-disk figures v1 does not carry.
docker compose --profile agent run --rm j-mon-agent --once

# What the offsite agent costs the server it watches.
docker compose --profile agent run --rm j-mon-agent --bench

# Hand-build an OTLP request and post it.
./agent-sim/gen-report.sh my-host 1 | curl -sS -X POST \
    http://127.0.0.1:8777/v1/metrics \
    -H 'Authorization: Bearer dev' -H 'Content-Type: application/json' \
    --data-binary @-

# A server in trouble, on demand: PROFILE=hot is what sim-db-01 uses.
PROFILE=hot ./agent-sim/gen-report.sh my-host 1 | ...
```

`gen-report.sh <host-id> [samples] [tick] [end-epoch]` is also the readable
reference for the wire bytes. j-mon-agent's own output is in
`../app/internal/protocol/testdata/agent-sample.json`.

### Testing an outage

The behaviour batching exists for. Stop the collector, watch the stand-in
sender fail, then bring it back:

```sh
docker compose stop collector
docker compose logs -f agent-sim          # cannot reach the collector
docker compose start collector
docker compose logs -f agent-sim          # resumes on its own
```

The failure shows up as `Could not resolve host: collector` rather than a
refused connection, because compose withdraws the DNS name along with the
container. Same class of failure from the sender's side — the collector is
unreachable, retry later — and worth knowing so it doesn't read as a
misconfiguration.

The stand-in does not buffer: it advances its counters across the outage and
drops what it could not send. (Its backoff only runs on the opening batch; in
steady state it simply retries on the next interval.) j-mon-agent's equivalent is
its backlog, which keeps every sample until a collector has confirmed it.

What the collector does with the gap is the part worth looking at, and it is
the whole argument for sending counters rather than rates:

```sh
docker compose exec collector j-mon host sim-web-01
```

The CPU trend stays flat at 22% straight across the outage. The counters on
either side of the gap diff cleanly, so the missing samples cost one interval
of resolution and nothing else — where pre-computed rates would have left a
hole, and a naive counter reset would have drawn a spike.

## What the numbers mean in a container

Worth knowing before trusting anything `j-mon-agent` reports from inside the
`j-mon-agent` container, because it is not a bug and it will look like one:

- **The gauges are the whole machine's.** `/proc/stat`, `/proc/meminfo` and
  `/proc/loadavg` are not namespaced, so CPU, memory and load are your whole
  machine's — the container shows 24 CPUs and 30 GiB because your computer has
  them, not because the container does.
- **The process list is the container's.** PIDs *are* namespaced, so the
  table has one row: `j-mon-agent` itself. `pid: host` in the compose file gets
  the real view, at the cost of giving the container visibility into every
  process on your machine — fine for a deliberate local look, not something
  to leave switched on.
- **Filesystems are the overlay's, plus Docker's bind mounts.** `/` reports
  your computer's disk figures through the overlay, and `/etc/hosts` shows up as
  its own mount with the same numbers, because Docker bind-mounts it.
- **cgroup limits are invisible.** The offsite agent takes these figures from
  `/proc`, not `/sys/fs/cgroup`, so a memory-limited container still reports the machine's
  total. That is correct for the servers it is designed for and wrong for a
  container, which is a thing to know if this ever gets pointed at one.

None of this affects the collector-side checks: `agent-sim` sends fixed
synthetic numbers precisely so the assertions are about the protocol and not
about whatever the machine running it happens to be doing.

## Leftovers

`check.sh` writes under host ids prefixed `zz-` so they sort below the real
servers in `j-mon status`. Most are fixed ids that re-runs reuse, but the
single-sample and app metrics checks need a name never seen before, so
repeated runs leave `zz-check-single-<epoch>` servers and `zz-check-app-<epoch>`
apps behind. Retention in the harness is an hour with a one-minute sweep, and `docker compose down` clears
everything regardless.
