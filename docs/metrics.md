# Server metrics

CPU, memory, disk, network, per-process and per-service views, sampled on each
monitored server by the offsite agent (`../agent/`), and pulled, saved and shown
by the collector and the viewer (`../app/`). This is the wire protocol between
them and the reasoning behind it.

## Status

The collector is built out: ingest endpoint, SQLite storage, and terminal
views (`status`, `problems`, `watch`, `host`). See `../app/CLAUDE.md`.

The offsite agent samples: CPU (with steal and iowait split out), memory,
filesystem capacity and inodes, disk and network throughput, a
per-process task-manager view, and every container and systemd service. It
reads `/proc`, cgroup v2 and Docker's files directly and depends only on
`libc` (for `statvfs`). `--once` prints a sample; `--bench` measures what the
agent costs the server it watches. See `../agent/CLAUDE.md`.

The two halves talk by **pull over SSH** (see Transport below): the offsite
agent keeps a backlog, and the collector runs `j-mon-agent export` on the server
whenever it runs and confirms what it saved. `../agent/deploy/` installs the
agent as a systemd service.

`../e2e/` runs the collector in containers with a `curl`-based OTLP sender and
asserts the HTTP receiver, storage and views (`../e2e/check.sh`). j-mon-agent never
pushes; the pull path is covered by `../app/internal/pull`'s tests.

`agent-contract.md` is the working document the protocol was settled in:
what the agent provides field by field and the decisions reached on each.
It predates the move from push to pull and the move to OpenTelemetry, which
changed the transport and the encoding but not what is carried.

## Wire protocol

**OpenTelemetry metrics.** The offsite agent emits OTLP `ResourceMetrics` in
OTLP/JSON with names from the OpenTelemetry semantic conventions: the host is
one resource (`host.id`, `host.name`, `os.*`), and each top process is a
resource of its own carrying `host.id` and `process.*`, as is each service (see
Services below). The collector decodes OTLP into its own `Report`/`Sample` types
and stores those; nothing past `protocol.Decode` sees OTLP. The authoritative
mapping is `../app/internal/protocol/otlp.go` (every metric name is a constant
there) and `../agent/src/wire.rs`; change both ends together. Both are tested
against `../app/internal/protocol/testdata/agent-sample.json`, which
j-mon-agent's tests write.

Where semconv has no name, the hostmetrics receiver's is used
(`system.filesystem.inodes.usage`, `system.processes.count` for the
run-queue figures, `system.linux.cpu.load_*`), and failing that one under
`j_mon.` (`j_mon.system.thread.count`, `j_mon.process.disk.io.rate`,
`j_mon.process.state`). Semconv's `cpu.mode` has no softirq, so it travels as
`softirq`; its `process.state` has no uninterruptible sleep, so that travels
as `blocked`.

`agent-contract.md` has the reasoning behind what is carried.

- **Transport: pull over SSH.** The collector is not always running — typically
  on your computer, behind NAT, which a server cannot reach but which can always
  reach the server. So the offsite agent writes every sample to its backlog and
  the collector runs `ssh <destination> j-mon-agent export`, which streams one
  JSON `PullFrame` per line (`protocol/pull.go`), each wrapping an OTLP request.
  The collector writes `ack <cursor>` back on stdin once a frame is *committed*,
  and only then does the agent delete it. The agent applies confirmations while
  it is still sending, so a connection that drops part way costs only what was
  in flight. SSH is the auth; the agent has no network code and its unit denies
  it sockets entirely. `export --follow` keeps the connection open for a live
  view instead of a handshake per refresh. `--packed` sends the same samples in
  a fifteenth of the bytes: see below.
- **Confirmations (`ack`) use a sequence number, not a timestamp**, so a clock
  stepped backwards cannot make one cover samples never delivered. The offsite
  agent ignores one past what it has sent.
- **The backlog is not a history**: with regular pulls it holds minutes. Past
  half its cap (`J_MON_SPOOL_MAX_MB`) the oldest samples are thinned to one per
  `J_MON_SPOOL_THIN_SECS` — lossless for averages, since the wire carries
  counters — and only past the full cap are they dropped.
- **HTTP push is an OTLP/HTTP receiver** (`serve`, `POST /v1/metrics`,
  OTLP/JSON or protobuf, bearer token, optional gzip), so any OpenTelemetry
  exporter can feed a collector that runs all the time. The agent does not
  push: `serve -pull` pulls from it like any other collector
  (`always-on.md`). Apps send their own metrics to this receiver: see
  `app-metrics.md`.
- **Payload**: a sample is every data point sharing one host and one timestamp;
  a host takes 1..1024 per request. Every sample in the backlog carries the
  host's resource attributes, since OTLP has no per-batch header. Those samples
  carry no process list; the newest reading carries it, on export, because the
  collector keeps only the newest snapshot anyway.
- **OTLP/JSON is large** (about 8.5 KB a sample with one filesystem and one
  interface, ~50 KB with twenty docker interfaces), so the offsite agent
  compresses its backlog about twentyfold and sends the files that way.
- **Invalid samples are discarded, not held.** A pulled sample that fails
  validation is dropped individually and confirmed like the rest, the pull
  equivalent of a 4xx the sender must not retry; holding it would block
  everything behind.
- **Idempotency**: `(host id, sample timestamp)` identifies a sample.
  Re-delivery is counted as a duplicate and dropped, not an error, so a
  sender can retry a flush it is unsure landed. The HTTP response is OTLP's
  `ExportMetricsServiceResponse`, with `partialSuccess` when data
  points could not be filed.
- **Errors carry a stable code**: every non-2xx body is
  `{"error": "...", "code": "..."}` (HTTP ingest). The prose is for logs
  and its wording is not stable; `protocol.ErrorCode` is what to branch on.

### The packed format

The collector adds `--packed` to the offsite agent's command. The offsite agent
then sends the backlog's packed files as they are on disk, each with a checksum,
and compresses the rest: the file still being written, and live samples. The
exact format is in `../agent/src/packed.rs`; `../app/internal/pull/packed.go`
reads it.

- **Hello.** The offsite agent first sends its backlog's id and range, and the
  collector answers with the last sample it has saved from that backlog, kept in
  `backlog_positions` and written in the same transaction as the samples. The
  offsite agent takes that as a confirmation, so a connection that dropped
  between saving and confirming costs nothing. It does so only if it still has
  that very sample, by number and time. If the id was lost, the backlog wiped,
  or the server restored from a snapshot, the two don't match and it sends
  everything it has. The collector drops what it already holds.
- **Confirming.** One confirmation per file, with at most 32 frames unconfirmed.
- **Damage in transit** fails the checksum. The collector believes nothing in
  that frame, asks for everything since the last good one again, 3 times at most, then ends the connection.
- **Damage on disk** is a file that does not unpack. The offsite agent renames
  it to `*.damaged`, keeps the last 16 of those, tells the collector, which logs
  it, and goes on with the next file. A file damaged in a way that still unpacks
  is not noticed, as there is no checksum in the file itself.
- **Live samples** are compressed with the previous sample as a dictionary.

Either end can be upgraded first. An older offsite agent ignores the flag and
sends the plain format, as does one whose key is limited to a command without
it. An older collector doesn't ask; if the key's command has the flag anyway, it
gets the plain format after 30 seconds without an answer. The collector logs
which connections use the plain format. A custom `-agent-cmd` that fails when
given the flag is run once more without it, which is logged too.

Measured over a loopback ssh with `-C`, on a real server's samples (35 KB each),
one day:

| | every 10 s, plain | packed | every 2 s, plain | packed |
|---|---|---|---|---|
| On the network | 192 MB | 12.5 MB | 959 MB | 61 MB |
| CPU on the server, with sshd | 1.5 s | 0.7 s | 7.4 s | 2.9 s |
| CPU on the collector, with ssh | 5.6 s | 4.8 s | 23.5 s | 18.1 s |
| Memory, offsite agent / collector | 7 / 46 MB | 6 / 37 MB | 8 / 49 MB | 7 / 35 MB |

A live sample is 1.4 KB on the network, instead of 22 KB. Without the dictionary
it would be 3.1 KB. The files are sent as raw bytes because base64 in a line of
JSON came to 14% more, even after `-C`.

### Pull history and the collector's log

`j-mon pulls [server]` lists past connections to offsite agents, newest first,
from the database or (`-remote`, `GET /v1/pulls?limit=&server=`) from another
collector. Each has a random id, which is `conn` on the lines about it in the
collector's log.

- **Received** counts what the collector reads from ssh's output, or from the
  offsite agent directly for `local`. In the packed format that is the
  compressed size, and in the plain one the size of the JSON, so the same
  samples count for about 20 times less in the first. ssh compresses either
  once more (`-C`) and has undone that by then, so the traffic on the network
  was less: by about 17% packed, and 38% plain. The exact figure is only in
  ssh's debug output.
- **Waiting** is time blocked on that read, so it includes connecting, the
  offsite agent reading its backlog, and the network. **Saving** is time in
  database writes. What is left of the total is mostly decoding. A live
  connection is nearly all waiting, since samples come one at a time.
- **Result**: `ok`, `failed`, or `interrupted` (stopped from this end before
  the whole backlog was saved). A live connection stopped from this end is
  `ok`; one that dropped is `failed`. Still open, it is `receiving` until it
  has caught up and `connected` after. With no end and no refresh for 3 minutes
  it is `unfinished`: the collector was killed.
- The offsite agent's version is known only if samples came.

Every retry of a server that is down has a row, up to one every 2 minutes. The
history is kept as long as samples are (`J_MON_RETENTION`).

The log file is `~/.local/state/j-mon/collector.log` (under `XDG_STATE_HOME` if
set), and `J_MON_LOG_FILE` or `-log-file` moves it, or turns it off with `off`.
Every command that pulls writes to it. Read it with `j-mon logs <path>`, or
give the directory to include the older file: at 5 MiB it is renamed to
`collector.log.1`, replacing the last one. `serve` writes to stderr as well,
which is the only place its HTTP requests are logged.

### How j-mon itself is doing

Each sample also says how the offsite agent was doing just before it was saved.
The metrics are on the host's resource, not one of their own as services have,
so that `j-mon-agent` never appears among the services.

| Metric | Meaning |
|---|---|
| `j_mon.agent.backlog.size`, `.limit` | bytes on disk, and the cap |
| `j_mon.agent.backlog.oldest_time` | when the oldest unconfirmed sample was taken; absent if there is none |
| `j_mon.agent.samples.lost` | samples that could not be written |
| `j_mon.agent.backlog.files` | files `thinned`, `dropped` or `damaged` (`j_mon.agent.file.fate`) |
| `j_mon.agent.cpu.time`, `.memory.usage` | of the sampling process, from `/proc/self/stat` |

- **The counts are totals since the backlog directory was made**, kept in its
  `counts` file, which `export` adds to as well when it finds a damaged file.
  Samples lost while the disk takes no writes are counted in memory and sent
  once it does. They are forgotten if the offsite agent restarts before that.
- **While nothing can be written, nothing is sent either**: the server goes
  silent, and the losses are reported afterwards.
- **An older offsite agent sends none of this**, which is unknown and not zero.
  An older collector ignores it.
- It adds 1.7 KB to a sample, or about 180 bytes compressed, and 12 to 25 µs of
  work. While a backlog of thousands of files is being collected that is up to
  4 ms, as the files are then listed again for each sample.

`j-mon host` has a line with these, and `j-mon problems` reports:

- samples lost and files dropped, damaged or thinned, among the samples that
  arrived in the last 24 hours, however old they are;
- a backlog over 80% full, or one that still holds samples 10 minutes after a
  pull got all of them. A large backlog that has just been collected is normal;
- 3 failed pulls in a row over at least 30 minutes, not counting those where it
  was this computer that had no network;
- the last 3 on-demand pulls all taking 4 times as long (and 30 seconds) or 3
  times the bytes (and 5 MB) of earlier pulls of a similar number of samples. It
  takes 8 of those to compare with;
- 2 of the last 3 pulls bringing mostly samples that were already held;
- 10 or more samples in the last pull that could not be used.

Both programs say they are version 0.1.0 whatever is in them, so versions are
not compared. That they don't match shows in what is missing (an offsite agent
that says nothing of itself is listed as not checked) or refused.

### Connections in the server's journal

`export` leaves one line in the server's journal when it ends, however that
happens short of `kill -9`:

    export ended: the collector hung up conn=ab12cd34 kind=live format=packed took=7s samples=7 bytes=47323 sent_to=7 confirmed_to=7

`conn` is the id in `j-mon pulls` and the collector's log. It is `unknown` for a
collector that uses the plain format. `sent_to` and `confirmed_to` are sample
numbers. Read them with `j-mon logs -ssh <server> -source j-mon-agent -system`.
They go to journald's local socket, which any user can write to. If it is
missing or full, there is no line and the export carries on.

### Services

A service is a Docker container or a systemd service, as a resource with
`host.id`, `service.name`, and either `container.id` (with `container.name`
and, for the compose project, `service.namespace`) or `systemd.unit.name`.
`service.name` equals the logs' `src`, so a metric leads to its logs; it is
not unique, and the container name is what tells two apart.

| | container | systemd |
|---|---|---|
| CPU time, cumulative | `container.cpu.time` (s) | `systemd.service.cpu.time` (us) |
| working set | `container.memory.working_set` | `j_mon.systemd.service.memory.working_set` |
| memory limit, if any | `container.memory.usage.limit` | `j_mon.systemd.service.memory.limit` |
| OOM kills | `j_mon.container.oom_kill.count` | `j_mon.systemd.service.oom_kill.count` |
| automatic restarts | `container.restarts` | unknown, not sent |

Both have `j_mon.service.state` (1, with the state as an attribute, and
`j_mon.service.stopped_by=user` after a `docker stop`),
`j_mon.service.start_time`, and once stopped `j_mon.service.end_time` and
`j_mon.service.exit_code`. The first two CPU and memory names are semconv's;
the limit and restarts are the collector's docker stats receiver's, and
`systemd.*` its systemd receiver's. Semconv has nothing for systemd.

The host's own resource carries `j_mon.service.count` whenever the offsite agent
could look, so a server running none differs from one that could not say. At
most 64 go in a sample. Container health is not sent, because Docker does not
keep its record of it on disk up to date.

Either end can be upgraded first. An older collector ignores all of this, and
a server with an older offsite agent has no services section.

### Counters, not rates

Where the kernel exposes a cumulative counter, the offsite agent forwards the
counter and **the collector derives the rate** by diffing consecutive
samples — CPU time in seconds for all eight `/proc/stat` states, network
bytes, packets, errors and drops. On the wire they are cumulative OTLP
`Sum`s whose start time is the host's boot (`btime`). The collector is the only end that can see
across a gap in delivery: if a sample is lost, diffing counters costs one
interval of resolution, where pre-computed rates would leave a hole nothing
can reason about.

The exception is anything whose identity does not survive between samples.
**Per-process figures are rates the agent computes**, because PIDs are
reused and short-lived processes appear and vanish inside one interval.
They travel as gauges whose start time marks the window they cover.

`system.uptime` is load-bearing: a drop between samples means the server
rebooted and every counter restarted, so the collector suppresses the
derived figures across that boundary rather than reporting a spike.

### Things that are easy to get wrong

These are documented in the protocol types because each one has a wrong
answer that looks plausible:

- **Memory `used_bytes` is `total - MemAvailable`**, never `total -
  MemFree`. Linux spends idle memory on page cache; by the naive definition
  a healthy box reads as ~100% full. Nothing downstream should recompute it.
- **Filesystem fullness is `used / (used + available)`**, the way `df` does
  it, which excludes the blocks reserved for root. This is why
  `available_bytes` is carried and is not redundant.
- **Inode usage is carried** — a filesystem with free bytes and no free
  inodes fails writes, and nothing in the byte figures hints at why.
- **`steal` is carried and graded on its own scale** (warn 5%, crit 15%).
  It is time the hypervisor gave to another guest, and often the only
  evidence that the machine a virtual server runs on is oversold.
- **Process CPU is a share of one core in the collector and may exceed
  100.** On the wire it is semconv's `process.cpu.utilization`, a share of
  every core (0..1); the agent divides by the core count and the decoder
  multiplies back. Validating the collector's figure against 100 rejects
  real data.
- **Run-queue and blocked counts are gauges for the whole server on every
  sample**, not part of the snapshot-only process block. Paired with CPU
  `iowait` they separate "stuck on storage" from "busy", and that only reads as
  an answer over time.
- **`null` is not zero.** A process's I/O is absent when ptrace denied the
  read (no `j_mon.process.disk.io.rate` metric), and its user is absent when
  the uid did not resolve (no `process.owner` attribute). Both stay null
  through the decoder, the database, and the display.

### Not on the wire yet

Per-CPU breakdowns, per-block-device disk I/O, and `cached`/`buffers`
memory. All are sampled by the offsite agent and have nowhere to go on the wire
yet; adding any of them is an additive change.
