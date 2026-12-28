# j-mon

Lightweight monitoring for a handful of servers: metrics and logs, in the
terminal, over plain SSH.

An **offsite agent** on each monitored server measures it and keeps the samples
there. The **collector** fetches them over SSH and saves them to a database, and
the **viewer** shows them. The collector and the viewer are both the `j-mon`
command on your computer. The collector can also run all the time on another
machine: see [always-on collecting](docs/always-on.md).

- **[app/](app/)** — `j-mon`, the collector and the viewer, which also searches logs
- **[agent/](agent/)** — `j-mon-agent`, the offsite agent: a tiny Rust program with no network code of its own
- **[docs/](docs/)** — the wire protocol, log format and [terminology](docs/terminology.md)

    j-mon status -pull user@host    # CPU, memory, disk at a glance
    j-mon problems -pull user@host  # what is wrong across every server, worst first
    j-mon watch -pull user@host     # the same, live
    j-mon status -pull              # with no destination: every server pulled before
    j-mon explore                   # chart a service, open its logs at a spike
    j-mon logs -ssh user@host       # search a server's logs, live
    j-mon routes -ssh user@host     # slow and failing HTTP routes, from its logs

`status`, `problems` and `host` print [JSON](docs/json.md) with `-o json`.

Metrics use OpenTelemetry's format and names, so other OpenTelemetry tools can
read them and `j-mon serve` can receive them.

For more details, see [CLAUDE.md](CLAUDE.md).
