//! The wire format: a [`Sample`] as OpenTelemetry metrics, in OTLP/JSON.
//!
//! Each sample becomes one or more OTLP `ResourceMetrics` objects: one for
//! the host, one per service (a container or systemd unit), and, when the
//! process snapshot is attached, one per top process (OpenTelemetry models
//! each of these as a resource of its own). Export
//! joins them into the `resourceMetrics` array of an
//! `ExportMetricsServiceRequest`. The collector's decoder in
//! `../app/internal/protocol/otlp.go` is the other end; change both
//! together. JSON is written by hand rather than through serde: the shapes
//! are fixed, and `libc` stays the only dependency.
//!
//! Names follow the OpenTelemetry semantic conventions for system and
//! process metrics. Where they have no name for something, the name used
//! instead is noted at the point of use: the collector's hostmetrics
//! receiver's name if it has one, otherwise one under `j_mon.`.
//!
//! What matters more than the formatting:
//!
//! - **Counters, not rates.** CPU time and interface counters are cumulative
//!   `Sum`s whose start time is the host's boot, so a reboot reads as a new
//!   start time and the collector can diff across a gap in delivery.
//!   Per-process figures stay rates (gauges), since a PID is not a stable
//!   identity; their start time is the window they were measured over.
//! - **Nothing the collector would reject.** In a pull a rejected sample is
//!   discarded rather than retried, so values it refuses (control characters
//!   in a process name, an over-length command, more top processes than it
//!   caps at, non-finite floats) are made safe here rather than cost data
//!   there.

use std::fmt::Write;

use crate::metrics::{Agent, Sample};
use crate::metrics::host::Identity;
use crate::metrics::process;
use crate::metrics::service::{self, Service};
use crate::procfs;

/// Matches `protocol.MaxTopProcesses`.
const MAX_TOP_PROCESSES: usize = 64;

/// Matches `protocol.MaxCommandLen`, which is in bytes. The agent truncates
/// commands to 256 *characters*, which multi-byte text can push past this.
const MAX_COMMAND_BYTES: usize = 512;

/// Matches `protocol.MaxServiceNameLen`, in bytes. Longer than systemd or
/// Docker allow a name to be.
const MAX_SERVICE_NAME_BYTES: usize = 256;

const SCOPE_NAME: &str = "j-mon-agent";

/// OTLP's enum value; OTLP/JSON writes enums as their number.
const AGGREGATION_TEMPORALITY_CUMULATIVE: u8 = 2;

/// What every sample from this host shares: its resource attributes, and
/// the figures needed to convert kernel units.
pub struct Host {
    /// The resource's attributes, already encoded, without the brackets, so
    /// a process resource can extend them.
    attributes: String,
    /// Just `host.id`, for the service resources: they are on every sample,
    /// and the host resource beside them carries the rest.
    id_attribute: String,
    cpus: usize,
    /// `USER_HZ`: ticks per second in `/proc/stat`.
    hz: u64,
}

impl Host {
    pub fn new(id: &str, identity: &Identity) -> Self {
        Self::with_hz(id, identity, procfs::clock_ticks())
    }

    fn with_hz(id: &str, identity: &Identity, hz: u64) -> Self {
        let mut attributes = String::with_capacity(256);
        let mut attrs = Attrs::new(&mut attributes);
        attrs.str("host.id", id);
        attrs.str("host.name", &identity.hostname);
        attrs.str("os.type", "linux");
        if !identity.os.is_empty() {
            attrs.str("os.description", &identity.os);
        }
        if !identity.kernel.is_empty() {
            attrs.str("os.version", &identity.kernel);
        }
        let mut id_attribute = String::new();
        Attrs::new(&mut id_attribute).str("host.id", id);
        Self { attributes, id_attribute, cpus: identity.cpus, hz: hz.max(1) }
    }
}

/// One sample as comma-separated OTLP `ResourceMetrics` objects.
/// `with_processes` attaches the process snapshot; the collector keeps only
/// the newest one per host, so spooled samples go without it and only the
/// latest reading carries it.
pub fn sample(host: &Host, at_ms: u64, s: &Sample, with_processes: bool) -> String {
    let mut out = String::with_capacity(if with_processes { 32_768 } else { 8192 });
    let time = at_ms.saturating_mul(1_000_000);
    let boot = boot_ns(at_ms, s);
    let sample_window_start = time.saturating_sub((finite(s.elapsed_secs).max(0.0) * 1e9) as u64);

    begin_resource(&mut out, &host.attributes, "");
    let mut m = Metrics::new(&mut out, time, boot);
    host_metrics(&mut m, host, s);
    if with_processes {
        summary_metrics(&mut m, &s.processes);
    }
    end_resource(&mut out);

    for service in s.services.iter().flatten() {
        out.push(',');
        let mut extra = String::with_capacity(512);
        service_attributes(&mut extra, service);
        begin_resource(&mut out, &host.id_attribute, &extra);
        // Its counters began when it started. Zero is OTLP's "unknown".
        let start = service.started_ms.unwrap_or(0).saturating_mul(1_000_000);
        service_metrics(&mut Metrics::new(&mut out, time, start), service);
        end_resource(&mut out);
    }

    if with_processes {
        for proc in s.processes.top.iter().take(MAX_TOP_PROCESSES) {
            out.push(',');
            let mut extra = String::with_capacity(256);
            process_attributes(&mut extra, proc);
            begin_resource(&mut out, &host.attributes, &extra);
            let mut m = Metrics::new(&mut out, time, boot);
            process_metrics(&mut m, host, proc, sample_window_start);
            end_resource(&mut out);
        }
    }
    out
}

/// Boot time, the start of every cumulative series. `btime` from
/// `/proc/stat` is whole seconds and fixed for the life of a boot, which is
/// what a start time needs to be: one derived from uptime would jitter by a
/// few milliseconds between samples and read as a counter reset.
fn boot_ns(at_ms: u64, s: &Sample) -> u64 {
    let secs = if s.boot_time_secs > 0 {
        s.boot_time_secs
    } else {
        (at_ms / 1000).saturating_sub(finite(s.uptime_secs).max(0.0).round() as u64)
    };
    secs.saturating_mul(1_000_000_000)
}

fn host_metrics(m: &mut Metrics, host: &Host, s: &Sample) {
    let hz = host.hz as f64;
    let t = s.cpu_ticks;
    // Semconv's cpu.mode has no softirq; it goes out under its own name
    // (as the hostmetrics receiver does) rather than folded into interrupt.
    m.begin("system.cpu.time", "s", Kind::Counter);
    for (mode, ticks) in [
        ("user", t.user),
        ("nice", t.nice),
        ("system", t.system),
        ("idle", t.idle),
        ("iowait", t.iowait),
        ("interrupt", t.irq),
        ("softirq", t.softirq),
        ("steal", t.steal),
    ] {
        m.point(&[("cpu.mode", Attr::Str(mode))], Value::Double(ticks as f64 / hz));
    }
    m.end();

    m.single("system.cpu.logical.count", "{cpu}", Kind::UpDown, Value::Int(host.cpus as u64));

    // Semconv leaves load average unstandardised and suggests these names.
    m.single("system.linux.cpu.load_1m", "{thread}", Kind::Gauge, Value::Double(s.load.one));
    m.single("system.linux.cpu.load_5m", "{thread}", Kind::Gauge, Value::Double(s.load.five));
    m.single("system.linux.cpu.load_15m", "{thread}", Kind::Gauge, Value::Double(s.load.fifteen));
    m.single("system.uptime", "s", Kind::Gauge, Value::Double(s.uptime_secs));

    // used is total - MemAvailable, computed once in metrics::memory and
    // never re-derived here. Semconv's two states are exactly used and
    // available.
    let mem = &s.memory;
    m.single("system.memory.limit", "By", Kind::UpDown, Value::Int(mem.total_bytes));
    m.begin("system.memory.usage", "By", Kind::UpDown);
    m.point(&[("system.memory.state", Attr::Str("used"))], Value::Int(mem.used_bytes));
    m.point(&[("system.memory.state", Attr::Str("available"))], Value::Int(mem.available_bytes));
    m.end();

    m.begin("system.paging.usage", "By", Kind::UpDown);
    m.point(&[("system.paging.state", Attr::Str("used"))], Value::Int(mem.swap_used_bytes));
    m.point(
        &[("system.paging.state", Attr::Str("free"))],
        Value::Int(mem.swap_total_bytes.saturating_sub(mem.swap_used_bytes)),
    );
    m.end();

    if !s.filesystems.is_empty() {
        // free is what df calls available; reserved is the blocks only root
        // may use, which is why fullness is used / (used + free).
        m.begin("system.filesystem.usage", "By", Kind::UpDown);
        for f in &s.filesystems {
            let reserved = f.total_bytes.saturating_sub(f.used_bytes).saturating_sub(f.available_bytes);
            for (state, value) in [("used", f.used_bytes), ("free", f.available_bytes), ("reserved", reserved)] {
                m.point(&filesystem_attrs(f, state), Value::Int(value));
            }
        }
        m.end();

        // No semconv inode metric; this is the hostmetrics receiver's name.
        m.begin("system.filesystem.inodes.usage", "{inode}", Kind::UpDown);
        for f in &s.filesystems {
            let free = f.inodes_total.saturating_sub(f.inodes_used);
            for (state, value) in [("used", f.inodes_used), ("free", free)] {
                m.point(&filesystem_attrs(f, state), Value::Int(value));
            }
        }
        m.end();
    }

    if !s.net_counters.is_empty() {
        let nets = &s.net_counters;
        // Semconv names the interface system.device.name on packet.count
        // and network.interface.name on the rest.
        for (name, unit, iface_key, rx, tx) in [
            ("system.network.io", "By", "network.interface.name", rx_bytes as Pick, tx_bytes as Pick),
            ("system.network.packet.count", "{packet}", "system.device.name", rx_packets, tx_packets),
            ("system.network.errors", "{error}", "network.interface.name", rx_errors, tx_errors),
            ("system.network.packet.dropped", "{packet}", "network.interface.name", rx_dropped, tx_dropped),
        ] {
            m.begin(name, unit, Kind::Counter);
            for n in nets {
                for (direction, value) in [("receive", rx(n)), ("transmit", tx(n))] {
                    m.point(
                        &[(iface_key, Attr::Str(&n.name)), ("network.io.direction", Attr::Str(direction))],
                        Value::Int(value),
                    );
                }
            }
            m.end();
        }
    }

    // Tasks on a run queue and blocked on I/O, from /proc/stat. Semconv's
    // system.process.count is a count of processes by state, which is the
    // snapshot below; these are the hostmetrics receiver's name for exactly
    // these two kernel figures.
    m.begin("system.processes.count", "{process}", Kind::UpDown);
    m.point(&[("status", Attr::Str("running"))], Value::Int(s.procs_running));
    m.point(&[("status", Attr::Str("blocked"))], Value::Int(s.procs_blocked));
    m.end();

    // Absent when services could not be read, so that a host running none
    // can be told from one the agent could not look at.
    if let Some(services) = &s.services {
        m.single("j_mon.service.count", "{service}", Kind::UpDown, Value::Int(services.len() as u64));
    }

    if let Some(agent) = &s.agent {
        agent_metrics(m, agent);
    }
}

/// How the agent itself is doing. On the host's resource, not one of its own as
/// services have: it is not one of the things the host is for.
fn agent_metrics(m: &mut Metrics, agent: &Agent) {
    let spool = &agent.spool;
    m.single("j_mon.agent.backlog.size", "By", Kind::UpDown, Value::Int(spool.bytes));
    m.single("j_mon.agent.backlog.limit", "By", Kind::UpDown, Value::Int(spool.max_bytes));
    // Absent when everything is collected.
    if let Some(ms) = spool.oldest_ms {
        m.single("j_mon.agent.backlog.oldest_time", "s", Kind::Gauge, Value::Double(ms as f64 / 1e3));
    }
    let counts = &spool.counts;
    m.total("j_mon.agent.samples.lost", "{sample}", &[(&[], Value::Int(counts.lost))]);
    let fate = |fate| [("j_mon.agent.file.fate", Attr::Str(fate))];
    m.total(
        "j_mon.agent.backlog.files",
        "{file}",
        &[
            (&fate("thinned"), Value::Int(counts.thinned)),
            (&fate("dropped"), Value::Int(counts.dropped)),
            (&fate("damaged"), Value::Int(counts.damaged)),
        ],
    );
    if let Some(usage) = agent.usage {
        m.total("j_mon.agent.cpu.time", "s", &[(&[], Value::Double(usage.cpu_secs))]);
        m.single("j_mon.agent.memory.usage", "By", Kind::UpDown, Value::Int(usage.rss_bytes));
    }
}

type Pick = fn(&crate::metrics::net::Counters) -> u64;
fn rx_bytes(n: &crate::metrics::net::Counters) -> u64 { n.rx_bytes }
fn tx_bytes(n: &crate::metrics::net::Counters) -> u64 { n.tx_bytes }
fn rx_packets(n: &crate::metrics::net::Counters) -> u64 { n.rx_packets }
fn tx_packets(n: &crate::metrics::net::Counters) -> u64 { n.tx_packets }
fn rx_errors(n: &crate::metrics::net::Counters) -> u64 { n.rx_errors }
fn tx_errors(n: &crate::metrics::net::Counters) -> u64 { n.tx_errors }
fn rx_dropped(n: &crate::metrics::net::Counters) -> u64 { n.rx_dropped }
fn tx_dropped(n: &crate::metrics::net::Counters) -> u64 { n.tx_dropped }

fn filesystem_attrs<'a>(f: &'a crate::metrics::disk::Filesystem, state: &'a str) -> [(&'static str, Attr<'a>); 4] {
    [
        ("system.device.name", Attr::Str(&f.device)),
        ("system.filesystem.mountpoint", Attr::Str(&f.mount_point)),
        ("system.filesystem.type", Attr::Str(&f.fs_type)),
        ("system.filesystem.state", Attr::Str(state)),
    ]
}

/// The process table summary. `blocked` (uninterruptible sleep) is not one
/// of semconv's process.state values, and is the one worth having, so it
/// goes out under its own name. `other` holds states with no bucket, so the
/// counts still sum to the total.
fn summary_metrics(m: &mut Metrics, p: &process::Summary) {
    let counted = p.running + p.sleeping + p.blocked + p.zombie + p.stopped;
    m.begin("system.process.count", "{process}", Kind::UpDown);
    for (state, value) in [
        ("running", p.running),
        ("sleeping", p.sleeping),
        ("blocked", p.blocked),
        ("defunct", p.zombie),
        ("stopped", p.stopped),
        ("other", p.total.saturating_sub(counted)),
    ] {
        m.point(&[("process.state", Attr::Str(state))], Value::Int(value));
    }
    m.end();
    // Semconv has no host-wide thread count.
    m.single("j_mon.system.thread.count", "{thread}", Kind::UpDown, Value::Int(p.threads));
}

fn process_attributes(out: &mut String, proc: &process::Process) {
    let mut attrs = Attrs::new(out);
    attrs.int("process.pid", i64::from(proc.pid));
    attrs.int("process.parent_pid", i64::from(proc.ppid));
    attrs.str("process.executable.name", &printable(&proc.name, usize::MAX));
    attrs.str("process.command_line", &printable(&proc.command, MAX_COMMAND_BYTES));
    // The kernel's one-letter state. Semconv has no per-process state.
    attrs.str("j_mon.process.state", &printable(&proc.state.to_string(), usize::MAX));
    attrs.int("process.user.id", i64::from(proc.uid));
    // Absent, not empty, when the uid did not resolve: an unresolved uid is
    // not "root", and the collector keeps the difference.
    if let Some(user) = &proc.user {
        attrs.str("process.owner", &printable(user, usize::MAX));
    }
}

fn process_metrics(m: &mut Metrics, host: &Host, proc: &process::Process, window_start: u64) {
    // Semconv's utilization is a share of every CPU the process could use,
    // 0..1. The agent measures a share of one, like top, so it is divided
    // here and the collector multiplies back by the core count.
    let utilization = finite(proc.cpu_pct) / 100.0 / host.cpus.max(1) as f64;
    m.begin_since("process.cpu.utilization", "1", window_start);
    m.point(&[], Value::Double(utilization));
    m.end();
    m.single("process.memory.usage", "By", Kind::UpDown, Value::Int(proc.rss_bytes));
    m.single("process.memory.virtual", "By", Kind::UpDown, Value::Int(proc.virtual_bytes));
    m.single("process.thread.count", "{thread}", Kind::UpDown, Value::Int(proc.threads));
    // Not measured (ptrace denied) means no metric at all, never zero.
    // Semconv's process.disk.io is a counter; this is the rate over the
    // window, since a PID is not an identity to diff a counter against.
    if let Some(io) = proc.io {
        m.begin_since("j_mon.process.disk.io.rate", "By/s", window_start);
        m.point(&[("disk.io.direction", Attr::Str("read"))], Value::Double(io.read_bytes_per_sec));
        m.point(&[("disk.io.direction", Attr::Str("write"))], Value::Double(io.write_bytes_per_sec));
        m.end();
    }
}

fn service_attributes(out: &mut String, s: &Service) {
    let safe = |text: &str| printable(text, MAX_SERVICE_NAME_BYTES);
    let mut attrs = Attrs::new(out);
    attrs.str("service.name", &safe(&s.name));
    if let Some(project) = &s.project {
        attrs.str("service.namespace", &safe(project));
    }
    match s.kind {
        service::Kind::Container => {
            attrs.str("container.id", &safe(&s.id));
            if let Some(name) = &s.container {
                attrs.str("container.name", &safe(name));
            }
        }
        // Semconv has nothing for systemd; this and systemd.service.* are the
        // collector's systemd receiver's names.
        service::Kind::Systemd => attrs.str("systemd.unit.name", &safe(&s.id)),
    }
}

/// What is not known has no metric at all, never a zero.
fn service_metrics(m: &mut Metrics, s: &Service) {
    let u = &s.usage;
    let (working_set, limit, oom_kills) = match s.kind {
        service::Kind::Container => {
            if let Some(usec) = u.cpu_usec {
                m.single("container.cpu.time", "s", Kind::Counter, Value::Double(usec as f64 / 1e6));
            }
            // The limit and restart count are the docker stats receiver's.
            ("container.memory.working_set", "container.memory.usage.limit", "j_mon.container.oom_kill.count")
        }
        service::Kind::Systemd => {
            // Microseconds is that receiver's unit.
            if let Some(usec) = u.cpu_usec {
                m.single("systemd.service.cpu.time", "us", Kind::Counter, Value::Int(usec));
            }
            (
                "j_mon.systemd.service.memory.working_set",
                "j_mon.systemd.service.memory.limit",
                "j_mon.systemd.service.oom_kill.count",
            )
        }
    };
    if let Some(bytes) = u.working_set_bytes {
        m.single(working_set, "By", Kind::UpDown, Value::Int(bytes));
    }
    if let Some(bytes) = u.memory_limit_bytes {
        m.single(limit, "By", Kind::UpDown, Value::Int(bytes));
    }
    if let Some(kills) = u.oom_kills {
        m.single(oom_kills, "{kill}", Kind::Counter, Value::Int(kills));
    }
    if let Some(restarts) = s.restarts {
        // Docker's count outlives the restarts it counts, so it did not
        // begin when the container last started.
        m.total("container.restarts", "{restart}", &[(&[], Value::Int(restarts))]);
    }

    let state = s.state.map_or("unknown", |state| state.name());
    let mut attrs = vec![("j_mon.service.state", Attr::Str(state))];
    if s.stopped_by_user {
        attrs.push(("j_mon.service.stopped_by", Attr::Str("user")));
    }
    m.begin("j_mon.service.state", "1", Kind::Gauge);
    m.point(&attrs, Value::Int(1));
    m.end();
    for (name, ms) in [("j_mon.service.start_time", s.started_ms), ("j_mon.service.end_time", s.finished_ms)] {
        if let Some(ms) = ms {
            m.single(name, "s", Kind::Gauge, Value::Double(ms as f64 / 1e3));
        }
    }
    if let Some(code) = s.exit_code {
        m.single("j_mon.service.exit_code", "1", Kind::Gauge, Value::Int(u64::from(code)));
    }
}

fn begin_resource(out: &mut String, host_attributes: &str, extra: &str) {
    out.push_str("{\"resource\":{\"attributes\":[");
    out.push_str(host_attributes);
    if !extra.is_empty() {
        out.push(',');
        out.push_str(extra);
    }
    out.push_str("]},\"scopeMetrics\":[{\"scope\":{\"name\":");
    string(out, SCOPE_NAME);
    out.push_str(",\"version\":");
    string(out, env!("CARGO_PKG_VERSION"));
    out.push_str("},\"metrics\":[");
}

fn end_resource(out: &mut String) {
    out.push_str("]}]}");
}

#[derive(Clone, Copy, PartialEq)]
enum Kind {
    /// A monotonic cumulative `Sum`.
    Counter,
    /// A non-monotonic cumulative `Sum`: a level that can go either way.
    UpDown,
    Gauge,
}

#[derive(Clone, Copy)]
enum Value {
    Int(u64),
    Double(f64),
}

enum Attr<'a> {
    Str(&'a str),
}

struct Metrics<'a> {
    out: &'a mut String,
    time: String,
    boot: String,
    /// Start time for the points of the metric being written, if any.
    start: Option<String>,
    first_metric: bool,
    first_point: bool,
}

impl<'a> Metrics<'a> {
    fn new(out: &'a mut String, time_ns: u64, boot_ns: u64) -> Self {
        Self {
            out,
            time: time_ns.to_string(),
            boot: boot_ns.to_string(),
            start: None,
            first_metric: true,
            first_point: true,
        }
    }

    fn open(&mut self, name: &str, unit: &str) {
        if !self.first_metric {
            self.out.push(',');
        }
        self.first_metric = false;
        self.first_point = true;
        self.out.push_str("{\"name\":");
        string(self.out, name);
        self.out.push_str(",\"unit\":");
        string(self.out, unit);
    }

    fn begin(&mut self, name: &str, unit: &str, kind: Kind) {
        self.open(name, unit);
        match kind {
            Kind::Counter | Kind::UpDown => {
                let _ = write!(
                    self.out,
                    ",\"sum\":{{\"aggregationTemporality\":{AGGREGATION_TEMPORALITY_CUMULATIVE},\"isMonotonic\":{},\"dataPoints\":[",
                    kind == Kind::Counter
                );
                self.start = Some(self.boot.clone());
            }
            Kind::Gauge => {
                self.out.push_str(",\"gauge\":{\"dataPoints\":[");
                self.start = None;
            }
        }
    }

    /// A gauge whose value describes the window starting at `start_ns`.
    fn begin_since(&mut self, name: &str, unit: &str, start_ns: u64) {
        self.open(name, unit);
        self.out.push_str(",\"gauge\":{\"dataPoints\":[");
        self.start = Some(start_ns.to_string());
    }

    fn point(&mut self, attrs: &[(&str, Attr)], value: Value) {
        if !self.first_point {
            self.out.push(',');
        }
        self.first_point = false;
        self.out.push('{');
        if !attrs.is_empty() {
            self.out.push_str("\"attributes\":[");
            let mut list = Attrs::new(self.out);
            for (key, attr) in attrs {
                let Attr::Str(v) = attr;
                list.str(key, v);
            }
            self.out.push_str("],");
        }
        // 64-bit integers are strings in OTLP/JSON.
        if let Some(start) = &self.start {
            let _ = write!(self.out, "\"startTimeUnixNano\":\"{start}\",");
        }
        let _ = write!(self.out, "\"timeUnixNano\":\"{}\",", self.time);
        match value {
            Value::Int(v) => {
                let _ = write!(self.out, "\"asInt\":\"{}\"", v.min(i64::MAX as u64));
            }
            Value::Double(v) => {
                let _ = write!(self.out, "\"asDouble\":{}", finite(v));
            }
        }
        self.out.push('}');
    }

    fn end(&mut self) {
        self.out.push_str("]}}");
    }

    /// A counter that did not begin when the resource's others did.
    fn total(&mut self, name: &str, unit: &str, points: &[(&[(&str, Attr)], Value)]) {
        self.begin(name, unit, Kind::Counter);
        self.start = None;
        for (attrs, value) in points {
            self.point(attrs, *value);
        }
        self.end();
    }

    fn single(&mut self, name: &str, unit: &str, kind: Kind, value: Value) {
        self.begin(name, unit, kind);
        self.point(&[], value);
        self.end();
    }
}

/// Appends OTLP `KeyValue`s, comma-separated.
struct Attrs<'a> {
    out: &'a mut String,
    first: bool,
}

impl<'a> Attrs<'a> {
    fn new(out: &'a mut String) -> Self {
        Self { out, first: true }
    }

    fn key(&mut self, key: &str) {
        if !self.first {
            self.out.push(',');
        }
        self.first = false;
        self.out.push_str("{\"key\":");
        string(self.out, key);
        self.out.push_str(",\"value\":");
    }

    fn str(&mut self, key: &str, value: &str) {
        self.key(key);
        self.out.push_str("{\"stringValue\":");
        string(self.out, value);
        self.out.push_str("}}");
    }

    fn int(&mut self, key: &str, value: i64) {
        self.key(key);
        let _ = write!(self.out, "{{\"intValue\":\"{value}\"}}}}");
    }
}

/// JSON has no NaN or infinity, and a decoder rejects the whole request
/// over one. Neither is a real reading, so it goes out as zero.
fn finite(value: f64) -> f64 {
    if value.is_finite() { value } else { 0.0 }
}

/// Replace anything the collector refuses as a possible terminal escape
/// (C0 controls and DEL) and cap the length in bytes, on a char boundary.
/// Process names and command lines are chosen by whoever started the
/// process, so they are the one place such bytes can come from.
fn printable(text: &str, max_bytes: usize) -> String {
    let mut out = String::with_capacity(text.len().min(max_bytes));
    for c in text.chars() {
        let c = if c < ' ' || c == '\u{7f}' { '?' } else { c };
        if out.len() + c.len_utf8() > max_bytes {
            break;
        }
        out.push(c);
    }
    out
}

/// A JSON string literal, escaped.
pub fn string(out: &mut String, text: &str) {
    out.push('"');
    for c in text.chars() {
        match c {
            '"' => out.push_str("\\\""),
            '\\' => out.push_str("\\\\"),
            '\n' => out.push_str("\\n"),
            '\r' => out.push_str("\\r"),
            '\t' => out.push_str("\\t"),
            c if c < ' ' => {
                let _ = write!(out, "\\u{:04x}", c as u32);
            }
            c => out.push(c),
        }
    }
    out.push('"');
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::render::tests::fixture;

    /// The collector decodes this file in its own tests, so the two ends are
    /// checked against the same bytes. Regenerate with
    /// `J_MON_UPDATE_GOLDEN=1 cargo test`.
    const GOLDEN: &str = "../app/internal/protocol/testdata/agent-sample.json";

    const AT_MS: u64 = 1_794_779_883_456;

    fn fixture_host() -> (Host, Sample) {
        let (identity, sample) = fixture();
        (Host::with_hz("web-01", &identity, 100), sample)
    }

    fn request(resources: &str) -> String {
        format!("{{\"resourceMetrics\":[{resources}]}}\n")
    }

    #[test]
    fn matches_the_golden_file_the_collector_decodes() {
        let (host, s) = fixture_host();
        // The agent's version would otherwise make every release a diff.
        let json = request(&sample(&host, AT_MS, &s, true)).replace(
            &format!(r#""version":"{}""#, env!("CARGO_PKG_VERSION")),
            r#""version":"0.0.0-test""#,
        );
        if std::env::var_os("J_MON_UPDATE_GOLDEN").is_some() {
            std::fs::write(GOLDEN, &json).unwrap();
        }
        let golden = std::fs::read_to_string(GOLDEN).expect("golden file; run with J_MON_UPDATE_GOLDEN=1");
        assert_eq!(json, golden, "wire output changed: regenerate the golden and check the collector's tests");
    }

    #[test]
    fn escapes_strings() {
        let mut out = String::new();
        string(&mut out, "a\"b\\c\nd\u{1b}");
        assert_eq!(out, r#""a\"b\\c\nd\u001b""#);
    }

    #[test]
    fn printable_replaces_controls_and_caps_bytes_on_a_char_boundary() {
        assert_eq!(printable("ok\u{1b}[2J\u{7f}", usize::MAX), "ok?[2J?");
        assert_eq!(printable("ééé", 5), "éé", "never splits a char");
    }

    #[test]
    fn counters_are_cumulative_from_boot() {
        let (host, s) = fixture_host();
        let json = sample(&host, AT_MS, &s, false);
        let boot = format!("\"startTimeUnixNano\":\"{}\"", s.boot_time_secs * 1_000_000_000);
        assert!(json.contains(&format!(
            r#"{{"name":"system.cpu.time","unit":"s","sum":{{"aggregationTemporality":2,"isMonotonic":true,"dataPoints":[{{"attributes":[{{"key":"cpu.mode","value":{{"stringValue":"user"}}}}],{boot},"timeUnixNano":"1794779883456000000","asDouble":40}}"#
        )), "{json}");
        assert!(json.contains(r#""key":"network.io.direction","value":{"stringValue":"receive"}}],"#), "{json}");
        assert!(!json.contains("process.pid"), "spooled samples carry no process list");
        assert!(!json.contains("system.process.count"), "nor its summary");
    }

    #[test]
    fn the_host_resource_identifies_the_host() {
        let (host, s) = fixture_host();
        let json = sample(&host, AT_MS, &s, false);
        assert!(json.starts_with(
            r#"{"resource":{"attributes":[{"key":"host.id","value":{"stringValue":"web-01"}},{"key":"host.name","value":{"stringValue":"web-01"}},{"key":"os.type","value":{"stringValue":"linux"}},{"key":"os.description","value":{"stringValue":"Debian GNU/Linux 13"}},{"key":"os.version","value":{"stringValue":"6.18.53"}}]},"scopeMetrics":[{"scope":{"name":"j-mon-agent","#
        ), "{json}");
    }

    #[test]
    fn each_process_is_a_resource_that_keeps_its_nulls() {
        let (host, mut s) = fixture_host();
        s.processes.top[0].user = None;
        let json = sample(&host, AT_MS, &s, true);
        let nginx = &json[json.find(r#""intValue":"1234""#).unwrap()..];
        let nginx = &nginx[..nginx.find("process.pid").unwrap_or(nginx.len())];
        assert!(nginx.contains(r#"{"key":"process.user.id","value":{"intValue":"33"}}]"#), "{nginx}");
        assert!(!nginx.contains("process.owner"), "an unresolved user is absent: {nginx}");
        assert!(json.contains(r#"{"key":"host.id","value":{"stringValue":"web-01"}}"#));
        // The kernel thread's io was not measured: no metric at all.
        let kworker = &json[json.find("kworker").unwrap()..];
        assert!(!kworker.contains("j_mon.process.disk.io.rate"), "{kworker}");
        assert!(nginx.contains("j_mon.process.disk.io.rate"), "{nginx}");
    }

    #[test]
    fn what_is_not_known_of_a_service_is_left_out() {
        let (host, s) = fixture_host();
        let json = sample(&host, AT_MS, &s, false);
        let resources: Vec<&str> = json.split(r#"{"resource":"#).collect();
        let named = |name: &str| *resources.iter().find(|r| r.contains(&format!(r#""service.name","value":{{"stringValue":"{name}"}}"#))).unwrap();
        assert!(!named("caddy").contains("restarts"), "needs D-Bus");
        assert!(!named("caddy").contains("limit"), "has none");
        assert!(!named("worker").contains("cpu.time"), "not running");
        assert!(named("backend").contains(r#""container.cpu.time","unit":"s","sum":{"aggregationTemporality":2,"isMonotonic":true,"dataPoints":[{"startTimeUnixNano":"1794700000412000000""#));
        assert!(json.contains("j_mon.service.count"));
    }

    #[test]
    fn unreadable_services_are_not_no_services() {
        let (host, mut s) = fixture_host();
        s.services = None;
        assert!(!sample(&host, AT_MS, &s, false).contains("j_mon.service"));
        s.services = Some(vec![]);
        assert!(sample(&host, AT_MS, &s, false).contains("j_mon.service.count"));
    }

    #[test]
    fn what_is_not_known_of_the_agent_is_left_out() {
        let (host, mut s) = fixture_host();
        let agent = s.agent.as_mut().unwrap();
        agent.usage = None;
        agent.spool.oldest_ms = None;
        let json = sample(&host, AT_MS, &s, false);
        assert!(json.contains("j_mon.agent.backlog.size"));
        for name in ["oldest_time", "agent.cpu", "agent.memory"] {
            assert!(!json.contains(name), "{name}");
        }
        s.agent = None;
        assert!(!sample(&host, AT_MS, &s, false).contains("j_mon.agent"));
    }

    #[test]
    fn process_cpu_is_a_share_of_every_core() {
        let (host, s) = fixture_host();
        let json = sample(&host, AT_MS, &s, true);
        // 42.5% of one core on a 2-core host.
        assert!(json.contains(r#""startTimeUnixNano":"1794779878456000000","timeUnixNano":"1794779883456000000","asDouble":0.2125}"#), "{json}");
    }

    #[test]
    fn non_finite_numbers_go_out_as_zero() {
        let (host, mut s) = fixture_host();
        s.load.one = f64::NAN;
        s.processes.top[0].cpu_pct = f64::INFINITY;
        let json = sample(&host, AT_MS, &s, true);
        assert!(!json.contains("NaN") && !json.contains("inf"), "{json}");
    }
}
