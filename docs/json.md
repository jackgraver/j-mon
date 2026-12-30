# JSON output

`j-mon status`, `problems` and `host` take `-o json`, for scripts and agents:

    j-mon status -o json | jq '.servers[] | {id, cpu: .cpu.busy_pct}'
    j-mon host web-01 -o json | jq '[.history[].cpu_pct | numbers] | max'
    j-mon problems -o json | jq -r '.problems[] | "\(.server) \(.subject): \(.detail)"'

stdout carries one JSON object on one line. Progress and failed pulls still go
to stderr. Exit statuses are the same as for text, including those of
`problems -exit-code`. `problems -watch` can't be combined with it.

- Fields may be added, but aren't renamed or removed.
- **`null` is unknown, not zero**, unless the tables below give it another
  meaning. Text that isn't known is empty. Only inside `processes` are unknown fields left out.
- Percentages are 0 to 100, except that a service's or the offsite agent's
  `cpu_pct` is a share of one core, so it can exceed 100. Sizes are in bytes.
- Times are RFC 3339 in UTC.

If the command fails, the object is this instead, and the exit status isn't 0.
`kind` is `usage`, `config`, `interrupted` or `failed`:

    {"status":"error","kind":"failed","error":"no server \"web-9\" in the database ...","exit_code":1}

## status

- `servers`: one object per server, below.
- `collector_problems`: with `-remote`, what that collector can't pull, as
  sentences. `null` without it.

Each server has:

| Field | Meaning |
|-------|---------|
| `id`, `hostname`, `os`, `kernel`, `cores`, `agent_version` | The server |
| `status` | `ok`, `warning`, `critical`, or `stale` if nothing was heard for 2 minutes. **The figures of a stale server are old.** |
| `first_seen`, `last_seen`, `sampled_at`, `uptime_secs` | `sampled_at` is when the figures were measured |
| `cpu` | `busy_pct`, `user_pct`, `system_pct`, `iowait_pct`, `steal_pct` |
| `load` | `1m`, `5m`, `15m`; `null` also if all three are 0 |
| `memory` | `used_pct`, `used_bytes`, `total_bytes`, `available_bytes` |
| `swap` | `used_pct`, `used_bytes`, `total_bytes`; `null` if there is none |
| `disks` | `mount_point`, `device`, `fs_type`, `used_pct`, `used_bytes`, `total_bytes`, `available_bytes` (`null` also if none are left), `inodes_used_pct` |
| `network` | `name`, `rx_bytes_per_sec`, `tx_bytes_per_sec`, and `new_errors` and `new_dropped` since the sample before |
| `services` | Below; `null` if the offsite agent has never reported any |
| `services_at` | When the services were read. Earlier than `sampled_at` means that newer samples don't say. |
| `hidden_services` | Names left out by `j-mon hide`; `-all` includes them |

Each service has:

| Field | Meaning |
|-------|---------|
| `key` | Identifies it on its server, across restarts and deploys |
| `name`, `kind`, `container`, `project` | `name` is what the logs call it, and two services can share one |
| `instance` | The container id, or unit name. A deploy that recreates a container changes it. |
| `state` | `created`, `running`, `paused`, `restarting`, `exited`, `dead`, or `gone` for a systemd service that is no longer reported |
| `problem` | `down` or `restarting`; `null` if neither |
| `started_at`, `finished_at`, `exit_code`, `stopped_by_user` | |
| `last_seen` | The reading this comes from |
| `cpu_pct`, `mem_bytes`, `mem_limit_bytes` | `mem_limit_bytes` is also `null` if there is no limit |
| `restarts` | Docker's count of automatic restarts; always `null` for systemd |
| `recent_restarts` | Restarts seen in the samples read (`-history`) |
| `oom_kills` | |

## host

The same fields as one of `servers`, and:

- `agent`: the offsite agent's `cpu_pct`, `mem_bytes`, `backlog_bytes`,
  `backlog_limit_bytes`, `backlog_oldest_at` (`null` if all was collected),
  `samples_lost`, `files_thinned`, `files_dropped` and `files_damaged`.
- `processes`: counts by state, and the `top` processes.
- `history`: `at`, `cpu_pct` and `mem_used_pct` of each sample read, newest
  first. `-history` sets how many.

## problems

- `problems`: worst first, each with `id` (the same on every run, so two runs
  can be compared), `short_id` (what `j-mon mute` takes), `kind`, `severity`
  (`warning` or `critical`), `server`, `subject`, `detail`, `since`, and
  `since_or_earlier`, which is true if it may have begun before `since`.
- `error_bursts`: the same, for short bursts of errors in the logs, newest first.
  Most are over, so they aren't problems and `-exit-code` ignores them.
- `muted`: the same, for muted problems and bursts. They are listed with or without `-all`.
- `unchecked`: what could not be judged: `server`, `what` (`null` for the whole
  server) and `why`.
- `checked`: what was judged and is fine: `server`, `what` and `result`, the
  figures in words. A part with a problem, muted or not, isn't listed.
- `servers_checked`, `servers_not_checked`: counts. A server whose newest sample
  is over 2 minutes old counts as not checked, though `problems` and `checked` say
  how it was then; `unchecked` has it with `what` "since then". **No problems means nothing
  is wrong only if `servers_not_checked` is 0** and `servers_checked` isn't.
- `logs_read`: whether what any server's logs said is known, and `logs_read_at`:
  when they were read, for the server where that was longest ago.
