# j-mon

j-mon monitors one or more servers: metrics and logs, in the terminal.
It was called VPSM, with the offsite agent called mini-bot, until December 2026.
`docs/terminology.md` has the names to use for its parts.

## Layout

- **`app/`** — `j-mon`, the Go program that is both the collector and the
  viewer. It pulls metrics from the offsite agent on every monitored server,
  saves them in SQLite and shows them, and `j-mon logs` searches logs on a
  server or in local files. It runs on your computer; the collector can also
  run on a machine that stays on. See `app/CLAUDE.md`.
- **`agent/`** — `j-mon-agent`, the offsite agent: a tiny Rust program on each
  monitored server. It samples usage into a backlog on disk that the collector
  pulls over SSH, and reads the journal on request. It has to stay small and
  low-overhead, since it runs beside the services it watches. See
  `agent/CLAUDE.md`.
- **`docs/`** — `metrics.md` (the wire protocol) and `logs.md` (the log line
  format and viewer), each covering both sides, `app-metrics.md` (metrics apps
  send themselves, which don't involve the offsite agent), `always-on.md`
  (running the collector on a machine that stays on) and `json.md` (what
  `-o json` prints).
- **`e2e/`** — docker compose harness for the collector. See `e2e/README.md`.

`app/` and `agent/` release separately but share a wire format, so a change
to it needs both.

## Building and releasing

Releases go through j-cicd; read `j-cicd guide` first.

| j-cicd project | config             | installs to                               |
|----------------|--------------------|-------------------------------------------|
| `j-mon`        | `app/.cicd.yaml`   | `~/.local/bin/j-mon` (this machine)       |
| `j-mon-collector` | `app/.cicd-collector.yaml` | `/opt/j-mon/bin/j-mon` on the machine that stays on, ssh alias `homelab` (not set up yet) |
| `j-mon-agent`  | `agent/.cicd.yaml` | `/opt/j-mon/bin/j-mon-agent` on the monitored server |

`j-mon-agent` deploys to a live server, so ask the user first unless they
already said to deploy.

## Conventions

- The Go command lines are declared with `github.com/jackgraver/j-cli`, in
  `app/internal/startup/app.go`. Something it lacks is added there and
  tagged, not worked around here or left as a `replace` in `go.mod`.
- Each app's `main`/`main.rs`/`main.go` is kept to just a doc comment plus a
  call into that app's startup routine — see `app/CLAUDE.md` and
  `agent/CLAUDE.md` for the exact shape. Real logic (config, loops, servers)
  lives in dedicated modules/packages, not in main.
- j-mon-agent has no network code; whatever j-mon needs from a server it gets by
  running `ssh <destination> j-mon-agent <subcommand>`. Keep it that way.
- Terminal UIs use Go with Bubble Tea and Lip Gloss, the same stack as the
  j-cicd project, rather than adding a UI framework to the offsite agent.
