# Terminology

The words to use in docs, help text, messages and comments. Commands, flags,
settings, programs and table names keep the names they have, so `j-mon host`,
`J_MON_HOST_ID` and `ack` in the protocol stay.

    monitored server                     your computer
    offsite agent -> backlog  --ssh-->   collector -> database -> viewer

## The pieces

| Name                 | Meaning                                                                                     | Instead of                 |
|----------------------|---------------------------------------------------------------------------------------------|----------------------------|
| **Offsite agent**    | `j-mon-agent`. Measures a server, keeps the samples, and sends them when asked. Also reads that server's logs on request. | agent, on its own |
| **Monitored server** | A machine with an offsite agent on it. "Server" for short.                                  | host, target, VPS          |
| **Collector**        | The part of `j-mon` that fetches samples and saves them to the database: `pull`, `serve`, and any command given `-pull`. | |
| **Viewer**           | The part of `j-mon` you look at: `status`, `watch`, `problems`, `host`, `explore`, `pulls`, `logs`. | display commands    |
| **Your computer**    | Where you run the viewer, and the collector too unless it is always on.                     | the laptop, this machine   |

The offsite agent never connects to anything. The collector connects to it.

A server has two names, which are often different:

| Name                | Meaning                                                                             | Instead of     |
|---------------------|-------------------------------------------------------------------------------------|----------------|
| **Server id**       | What its samples are saved under and `status` lists, such as `web-01`. Set on the server, as `J_MON_HOST_ID`. | host id |
| **SSH destination** | How to reach it: `user@host`, an alias from `~/.ssh/config`, or `local` for the computer the command runs on. | target, pull target |

## Collecting

| Name                     | Meaning                                                                          | Instead of           |
|--------------------------|----------------------------------------------------------------------------------|----------------------|
| **On-demand collecting** | The collector fetches only when you run a command.                               | |
| **Always-on collecting** | The collector (`serve -pull`) runs all the time, on any machine that stays on. See [always-on.md](always-on.md). | background collector, homelab collector |
| **Pull**                 | One connection that fetches the backlog and ends.                                | |
| **Live connection**      | A connection held open, with each sample sent as it is taken (`watch -pull`, `pull -follow`, `serve -pull`). | follow session, pull session |
| **Pull history**         | A record of every pull and live connection, which `j-mon pulls` lists.           | |

Only one collector should fetch from an offsite agent, whichever way it runs.

## The data

| Name             | Meaning                                                                            | Instead of |
|------------------|------------------------------------------------------------------------------------|------------|
| **Sample**       | One reading of a server, taken every `J_MON_INTERVAL_SECS`.                        | report     |
| **Backlog**      | Samples on a monitored server that no collector has confirmed yet.                 | spool      |
| **Packed file**  | A finished, compressed file of samples in the backlog. Sent as it is, in the packed format. | sealed segment |
| **Damaged file** | A packed file that can't be read back. It is set aside, and its samples are lost.  | |
| **Confirm**      | The collector telling the offsite agent what it has saved, so it can be deleted.   | ack        |
| **Position**     | The last sample a collector has saved from a backlog. It tells the offsite agent where to go on from. | cursor |
| **Database**     | The SQLite file the collector writes and the viewer reads.                         | store      |
| **Agent health** | What each sample says of the offsite agent itself: its backlog, losses, CPU and memory. `host` and `problems` show it. | |

Metrics and logs are separate. Samples are metrics, and go through the backlog
and the database. Logs stay in the monitored server's journal and are read
straight from there.

Code can keep its shorter names (`spool`, `segment`, `ack`, `target`). `host`
also stays where it is OpenTelemetry's word, as in `host.id`.
