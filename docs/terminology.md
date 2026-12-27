# Terminology

The words to use in docs, help text, messages and comments. Commands, flags,
settings and program names keep the names they have, so `j-mon host` and
`J_MON_HOST_ID` stay.

    monitored server                     your computer
    offsite agent -> backlog  --ssh-->   collector -> database -> viewer

## The pieces

| Name                 | Meaning                                                                                     | Instead of                 |
|----------------------|---------------------------------------------------------------------------------------------|----------------------------|
| **Offsite agent**    | `j-mon-agent`. Measures a server, stores the samples, and sends them when asked. Also reads that server's logs on request. | agent, on its own |
| **Monitored server** | A machine with an offsite agent on it.                                                      | host, target, VPS          |
| **Collector**        | The part of `j-mon` that fetches samples and saves them to the database (`pull`, `serve`). | |
| **Viewer**           | The part of `j-mon` you look at: `status`, `watch`, `problems`, `host`, `explore`, `logs`.  | display commands           |
| **Your computer**    | Where you run the viewer.                                                                   | the laptop                 |

The offsite agent never connects to anything. The collector connects to it.

## Collecting

| Name                     | Meaning                                                                          | Instead of           |
|--------------------------|----------------------------------------------------------------------------------|----------------------|
| **On-demand collecting** | The collector fetches only when you run a command.                               | |
| **Always-on collecting** | The collector runs all the time, on any machine that stays on. See [always-on.md](always-on.md). | background collector, homelab collector |
| **Live connection**      | A connection held open, with each sample sent as it is taken (`watch -pull`, `pull -follow`). | follow session |

Only one collector should fetch from an offsite agent, whichever way it runs.

## The data

| Name            | Meaning                                                                            | Instead of |
|-----------------|------------------------------------------------------------------------------------|------------|
| **Sample**      | One reading of a server, taken every `J_MON_INTERVAL_SECS`.                        | report     |
| **Backlog**     | Samples on a monitored server that no collector has saved yet.                     | spool      |
| **Packed file** | A finished, compressed file of samples in the backlog.                             | sealed segment |
| **Confirm**     | The collector telling the offsite agent what it has saved, so it can be deleted.   | ack        |
| **Database**    | The SQLite file the collector writes and the viewer reads.                         | store      |

Metrics and logs are separate. Samples are metrics, and go through the backlog
and the database. Logs stay in the monitored server's journal and are read
straight from there.

Code can keep its shorter names (`spool`, `segment`, `ack`, `target`). `host`
also stays where it is OpenTelemetry's word, as in `host.id`.
