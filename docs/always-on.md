# Running the collector all the time

By default the laptop is the collector: it pulls from the agents when it is
used, and they spool in between. `j-mon serve -pull` does the same job
continuously on a machine that stays on, and the laptop reads that machine's
API instead.

    agents  <--ssh--  j-mon serve (homelab)  <--http--  j-mon status (laptop)

## One collector per agent

An agent deletes samples once a collector has stored them, so two collectors
split the history between two databases. Everything below is ordered to avoid
that.

- **Set `J_MON_REMOTE` on the laptop and unset `J_MON_PULL`.** With both set,
  the metrics commands, `pull` and `serve` refuse to run instead of pulling.
  `-pull ''` gets past that for one command and reads the remote.
- **`J_MON_PULL` makes `serve` pull.** A `serve` that only received pushed
  metrics starts collecting if that variable is in its environment. It logs
  the targets at startup; `-pull ''` turns it off.
- **A collector notices samples it never got.** If the agent's sequence
  numbers skip and more than 3 minutes of samples are missing, it logs a
  warning, and `status -remote` and `watch -remote` show the missing period for
  a day. A spool that overflowed looks the same. This reports a loss, it does
  not prevent one, and two collectors that both stay connected go unnoticed.

## Setting it up

The systemd unit is the recommended way: the collector is one static binary
that runs `ssh`, and the unit confines both. `app/Dockerfile` has no ssh
client, so that image can only receive pushed metrics.

1. Build and copy the binary, from `app/`:

       CGO_ENABLED=0 go build -trimpath -o dist/j-mon .
       scp dist/j-mon homelab:

   Then on the homelab machine, with `app/deploy/j-mon-collector.service`
   copied over too:

       sudo install -d -m 0755 /opt/j-mon
       sudo install -d -m 0755 -o "$USER" -g "$(id -gn)" /opt/j-mon/bin
       install -m 0755 j-mon /opt/j-mon/bin/j-mon
       sudo ln -sfn /opt/j-mon/bin/j-mon /usr/local/bin/j-mon
       sudo useradd --system --home-dir /var/lib/j-mon-collector --shell /usr/sbin/nologin j-mon-collector
       sudo install -d -m 0700 -o j-mon-collector -g j-mon-collector /var/lib/j-mon-collector /var/lib/j-mon-collector/.ssh
       sudo install -m 0644 j-mon-collector.service /etc/systemd/system/

   The user's home must be that directory. ssh finds `~/.ssh` through the
   password database and ignores `$HOME`.

2. Make a key for the collector. It has no passphrase, since nobody is there
   to type one:

       sudo -u j-mon-collector ssh-keygen -t ed25519 -N '' -C j-mon-collector -f /var/lib/j-mon-collector/.ssh/id_ed25519

   On each server, add the public key to the `authorized_keys` of the user the
   agent was installed for, limited to the one command it needs:

       restrict,command="j-mon-agent export --follow --packed" ssh-ed25519 AAAA... j-mon-collector

   Whoever holds that key can read and delete spooled samples, and nothing
   else. Adding `from="<homelab address>"` limits it further. An entry without
   `--packed` works too, but sends about 15 times as much.

3. Record each server's host key. The collector runs ssh with `BatchMode=yes`,
   which fails on an unknown host rather than asking:

       sudo -u j-mon-collector ssh jack@203.0.113.7 </dev/null

   Compare the fingerprint with `ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub`
   on the server before accepting. JSON in reply (a line starting with
   `{"hello"` and then the whole backlog, so it can be long) means it all works; nothing is deleted, because nothing was
   acked. Host aliases and ports can go
   in `/var/lib/j-mon-collector/.ssh/config`.

4. Write `/etc/j-mon/collector.env`, readable by root only since it holds the
   token (`openssl rand -hex 32` makes one):

       sudo install -d -m 0755 /etc/j-mon
       sudo install -m 0600 /dev/null /etc/j-mon/collector.env
       sudoedit /etc/j-mon/collector.env

       J_MON_PULL=jack@203.0.113.7
       J_MON_ADDR=100.64.0.10:8777
       J_MON_TOKEN=<token>

   Bind a private address, such as the machine's Tailscale one. The API is
   plain HTTP, so on any network that doesn't encrypt for you, leave it on
   loopback behind a reverse proxy with TLS.

Don't start it yet if there is history to bring over.

### Deploying with j-cicd

The first install is by hand, as above. After it, `j-cicd deploy
j-mon-collector` builds, installs and restarts, from `app/.cicd-collector.yaml`.
It needs, once:

1. On this machine, a `homelab` host in `~/.ssh/config` that logs in without a
   prompt, as the user who owns `/opt/j-mon/bin`. The build is for amd64;
   change `GOARCH` in the config for another processor.
2. On the homelab machine, `j-cicd-agent` in `~/.local/bin` and this in
   `~/.config/j-cicd-agent.yaml`:

       state_dir: /home/<user>/.local/state/j-cicd-agent
       projects:
         - name: j-mon-collector
           files: [{name: j-mon, path: /opt/j-mon/bin/j-mon}]
           systemd: {unit: j-mon-collector.service, settle: 15s}
           check: ["/opt/j-mon/bin/j-mon", "version"]

3. Leave for that user to restart the service, and nothing else, with
   `sudo visudo -f /etc/sudoers.d/j-mon-collector`:

       <user> ALL=(root) NOPASSWD: /usr/bin/systemctl restart j-mon-collector.service

4. Register it here:

       j-cicd add ~/Projects/j-mon/app --config ~/Projects/j-mon/app/.cicd-collector.yaml

Changes to the unit file are not deployed; copy those over by hand. Deploy the
laptop's `j-mon` too when the database schema or the API changes.

### Collecting from the same machine

The target `local` runs the agent installed on the collector's own machine. Its
spool is shared with the `j-mon` group, and acking writes to it, so allow both
with `sudo systemctl edit j-mon-collector`:

    [Service]
    SupplementaryGroups=j-mon
    ReadWritePaths=/var/lib/j-mon

## Moving the history

The database is in WAL mode: recent writes are in `j-mon.db-wal`, not in
`j-mon.db`. Copying the one file while anything has it open can lose those or
produce a corrupt copy. Ask SQLite for the copy instead.

1. Stop pulling on the laptop: quit any `watch` or `pull -follow`, and remove
   `J_MON_PULL` from the shell's environment. Agents spool from here on, so
   the switch loses nothing.
2. Copy, check, send:

       sqlite3 ~/.local/share/j-mon/j-mon.db ".backup /tmp/j-mon-move.db"
       sqlite3 /tmp/j-mon-move.db "PRAGMA integrity_check"     # ok
       scp /tmp/j-mon-move.db homelab:

3. On the homelab machine, with the service stopped:

       sudo install -m 0600 -o j-mon-collector -g j-mon-collector j-mon-move.db /var/lib/j-mon-collector/j-mon.db

   If a database was already there, move it and its `-wal` and `-shm` files
   away first: a leftover `-wal` does not belong to the new file.
4. `sudo systemctl daemon-reload && sudo systemctl enable --now j-mon-collector`

Keep the laptop's own database until the new one has proved itself. Both
machines need a j-mon with the same schema version, or the collector refuses
the file. Retention applies at startup: samples older than `J_MON_RETENTION`
(14 days by default) are deleted from the copy.

## Pointing the laptop at it

    export J_MON_REMOTE=http://100.64.0.10:8777
    export J_MON_TOKEN=<token>
    unset J_MON_PULL

`status`, `problems`, `watch` and `host` work as before. `j-mon logs -ssh
user@host` and `problems -logs` still go straight from the laptop to the server
over SSH and do not involve the collector, so the laptop keeps its own key on
each server. `problems -logs` uses the target names the collector pulls from.

## Is it working?

`journalctl -u j-mon-collector` has a line when a session goes live, and one
when it ends and why. A host that stays down is logged once, not on every
retry. Retries back off from 2 seconds to 2 minutes, each host on its own.

`j-mon pulls -remote` lists the connections it has made and what each brought.
The service also keeps its own log, without the HTTP requests, in
`/var/lib/j-mon-collector/.local/state/j-mon/`; `J_MON_LOG_FILE=off` in
`collector.env` turns that off.

`status -remote` adds a line for each agent the collector can't pull, and
`watch -remote` has the same in its header. That separates the two reasons a
host can look stale:

| host stale, and       | means                                              |
|-----------------------|----------------------------------------------------|
| no collector line     | the collector is connected and the agent is silent |
| "can't pull"          | the collector can't reach it; the host may be fine |

`problems -remote` draws the same distinction, and says when the collector has
stopped pulling a host altogether.

The data is `GET /v1/targets`: per target, the last attempt, last success, last
error, failures since the last success, and any missing period. `last_success`
is refreshed every 30 seconds while a session is open, new samples or not.

## Noticing that the collector died

It can't report its own death, so something elsewhere has to look. Nothing is
built for this. Two ways to do it:

- **Look in from outside.** `GET /healthz` needs no token and answers if the
  process is up. It says nothing about pulling; for that, check in
  `/v1/targets` that every `last_success` is recent. The checker has to reach
  the private address, so it must be on the same network, but on other
  hardware.
- **Report out (a dead man's switch).** A timer on the homelab machine makes
  that same check and, if it passes, requests a URL at an outside service such
  as a Cloudflare Worker with a scheduled trigger, which raises the alarm when
  requests stop. This needs nothing exposed, and it also covers a power or
  internet cut at home, so it is the better fit.

## Backing out

1. `sudo systemctl disable --now j-mon-collector`. Agents spool again.
2. Copy the database back the same way, with `.backup`, to
   `~/.local/share/j-mon/j-mon.db` on the laptop. Move the old file and its
   `-wal` and `-shm` away first.
3. On the laptop, unset `J_MON_REMOTE` and set `J_MON_PULL` again.
4. Remove the collector's key from each server's `authorized_keys`.
