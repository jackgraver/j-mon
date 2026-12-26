//! Services: every Docker container, and every systemd service that is not
//! part of the operating system.
//!
//! What each one uses comes from its cgroup (v2 only). What a container is
//! called and what became of it comes from Docker's own files (see
//! [`super::container`]). For a systemd service the rest is only available
//! over D-Bus, which the agent's sandbox rules out, so:
//!
//! - its restart count is unknown, and left out rather than sent as zero;
//! - a stopped or failed one has no cgroup, so it is simply absent. The
//!   collector, which remembers it, is what notices.
//!
//! A service is named as the log viewer names it (`src`, see `logs`):
//! compose service, else container name, else unit without `.service`.

use std::collections::HashMap;
use std::io;
use std::os::unix::fs::MetadataExt;
use std::path::{Path, PathBuf};

use super::container::{self, Config, Configs};
use crate::logs;
use crate::procfs;

const CGROUP_ROOT: &str = "/sys/fs/cgroup";

/// systemd keeps a symlink here per started unit, made as it starts, which
/// is the one place its start time can be read without D-Bus. (A cgroup
/// directory's own times are not it: they date from when the kernel last
/// loaded the inode.)
const INVOCATIONS: &str = "/run/systemd/units";

/// Matches `protocol.MaxServices`.
const MAX_SERVICES: usize = 64;

#[derive(Clone, Copy, Debug, PartialEq)]
pub enum Kind {
    Container,
    Systemd,
}

#[derive(Clone, Copy, Debug, PartialEq)]
pub enum State {
    Created,
    Running,
    Paused,
    Restarting,
    Exited,
    Dead,
}

impl State {
    /// Docker's own word for it.
    pub fn name(self) -> &'static str {
        match self {
            State::Created => "created",
            State::Running => "running",
            State::Paused => "paused",
            State::Restarting => "restarting",
            State::Exited => "exited",
            State::Dead => "dead",
        }
    }
}

/// One service. `None` is "not known" throughout.
#[derive(Clone, Debug, PartialEq)]
pub struct Service {
    pub kind: Kind,
    /// Container id, or unit name with its `.service`.
    pub id: String,
    pub name: String,
    /// The container's own name, which unlike `name` is unique on the host.
    pub container: Option<String>,
    /// The compose project.
    pub project: Option<String>,
    pub state: Option<State>,
    pub started_ms: Option<u64>,
    /// Only once stopped, or between restarts; so too `exit_code`.
    pub finished_ms: Option<u64>,
    pub exit_code: Option<u32>,
    pub stopped_by_user: bool,
    pub restarts: Option<u64>,
    pub usage: Usage,
}

/// What a cgroup has used. The counters start again with the cgroup, which
/// is made anew every time the service starts.
#[derive(Clone, Copy, Debug, Default, PartialEq)]
pub struct Usage {
    pub cpu_usec: Option<u64>,
    /// Memory in use that the kernel could not simply drop: `memory.current`
    /// less the page cache it would reclaim first, as `docker stats` counts.
    pub working_set_bytes: Option<u64>,
    /// `None` also when there is no limit.
    pub memory_limit_bytes: Option<u64>,
    pub oom_kills: Option<u64>,
}

/// The value of `key` in a flat keyed cgroup file (`cpu.stat` and others).
fn keyed(text: &str, key: &str) -> Option<u64> {
    text.lines().find_map(|line| line.strip_prefix(key)?.strip_prefix(' ')?.trim().parse().ok())
}

fn working_set(current: &str, stat: &str) -> Option<u64> {
    let current: u64 = current.trim().parse().ok()?;
    Some(current.saturating_sub(keyed(stat, "inactive_file")?))
}

pub struct Tracker {
    cgroup_root: PathBuf,
    invocations: PathBuf,
    configs: Configs,
    buf: String,
}

impl Tracker {
    pub fn new(docker_root: &Path) -> Self {
        Self::with_roots(Path::new(CGROUP_ROOT), Path::new(INVOCATIONS), docker_root)
    }

    fn with_roots(cgroup_root: &Path, invocations: &Path, docker_root: &Path) -> Self {
        Self {
            cgroup_root: cgroup_root.to_path_buf(),
            invocations: invocations.to_path_buf(),
            configs: Configs::new(docker_root),
            buf: String::new(),
        }
    }

    /// Re-read Docker's files. Failing costs names and state, not
    /// [`Tracker::sample`].
    pub fn refresh_containers(&mut self) -> io::Result<()> {
        self.configs.refresh()
    }

    pub fn sample(&mut self) -> io::Result<Vec<Service>> {
        let (units, mut cgroups) = self.cgroups()?;

        let mut services = Vec::new();
        for id in self.configs.ids() {
            cgroups.entry(id.clone()).or_default();
        }
        for (id, cgroup) in cgroups {
            let config = self.configs.get(&id).cloned();
            let cgroup = cgroup.or_else(|| self.cgroup_of_pid(&id, config.as_ref()?.pid?));
            let usage = cgroup.as_deref().map(|dir| self.usage(dir));
            services.extend(container_service(id, config, usage));
        }
        for (unit, dir) in units {
            services.extend(self.unit_service(unit, &dir));
        }

        // Past the cap, long-stopped containers are the ones to lose.
        let rank = |s: &Service| match s.state {
            Some(State::Exited | State::Created) => u64::MAX - s.finished_ms.unwrap_or(0),
            _ => 0,
        };
        services.sort_unstable_by(|a, b| rank(a).cmp(&rank(b)).then_with(|| a.id.cmp(&b.id)));
        services.truncate(MAX_SERVICES);
        services.sort_unstable_by(|a, b| a.name.cmp(&b.name).then_with(|| a.id.cmp(&b.id)));
        Ok(services)
    }

    /// The service units, and the containers by id, that have a cgroup.
    #[allow(clippy::type_complexity)]
    fn cgroups(&self) -> io::Result<(Vec<(String, PathBuf)>, HashMap<String, Option<PathBuf>>)> {
        let mut units = Vec::new();
        let mut containers = HashMap::new();
        for entry in std::fs::read_dir(self.cgroup_root.join("system.slice"))?.flatten() {
            let name = entry.file_name();
            let Some(name) = name.to_str() else { continue };
            if let Some(id) = name.strip_prefix("docker-").and_then(|n| n.strip_suffix(".scope")) {
                if container::is_id(id) {
                    containers.insert(id.to_string(), Some(entry.path()));
                }
            } else if name.ends_with(".service") {
                units.push((name.to_string(), entry.path()));
            } else if name.ends_with(".slice") {
                // Instances of a template (postgresql@18-main.service) get a
                // slice of their own.
                for entry in std::fs::read_dir(entry.path()).into_iter().flatten().flatten() {
                    if let Some(name) = entry.file_name().to_str().filter(|n| n.ends_with(".service")) {
                        units.push((name.to_string(), entry.path()));
                    }
                }
            }
        }
        // Where Docker's cgroupfs driver puts them, instead of systemd's.
        for entry in std::fs::read_dir(self.cgroup_root.join("docker")).into_iter().flatten().flatten() {
            if let Some(id) = entry.file_name().to_str().filter(|n| container::is_id(n)) {
                containers.insert(id.to_string(), Some(entry.path()));
            }
        }
        Ok((units, containers))
    }

    /// A container's cgroup when it is in neither usual place, which is what
    /// `cgroup_parent` does.
    fn cgroup_of_pid(&self, id: &str, pid: u32) -> Option<PathBuf> {
        let text = procfs::read(&format!("/proc/{pid}/cgroup")).ok()?;
        let path = text.lines().find_map(|line| line.strip_prefix("0::/"))?;
        // The pid may have been reused since Docker recorded it.
        path.contains(id).then(|| self.cgroup_root.join(path))
    }

    fn unit_service(&mut self, unit: String, dir: &Path) -> Option<Service> {
        let name = unit.strip_suffix(".service")?.to_string();
        if logs::is_system_program(&name) {
            return None;
        }
        // A oneshot that stays "active" after exiting keeps an empty cgroup.
        if keyed(self.read(dir, "cgroup.events")?, "populated") != Some(1) {
            return None;
        }
        let started_ms = std::fs::symlink_metadata(self.invocations.join(format!("invocation:{unit}")))
            .ok()
            .and_then(|meta| u64::try_from(meta.mtime() * 1000 + meta.mtime_nsec() / 1_000_000).ok());
        Some(Service {
            kind: Kind::Systemd,
            id: unit,
            name,
            container: None,
            project: None,
            state: Some(State::Running),
            started_ms,
            finished_ms: None,
            exit_code: None,
            stopped_by_user: false,
            restarts: None,
            usage: self.usage(dir),
        })
    }

    fn usage(&mut self, dir: &Path) -> Usage {
        let cpu_usec = self.read(dir, "cpu.stat").and_then(|text| keyed(text, "usage_usec"));
        let current = self.read(dir, "memory.current").map(str::to_string);
        Usage {
            cpu_usec,
            working_set_bytes: current.and_then(|current| working_set(&current, self.read(dir, "memory.stat")?)),
            memory_limit_bytes: self.read(dir, "memory.max").and_then(|text| text.trim().parse().ok()),
            oom_kills: self.read(dir, "memory.events").and_then(|text| keyed(text, "oom_kill")),
        }
    }

    fn read(&mut self, dir: &Path, file: &str) -> Option<&str> {
        procfs::read_into(dir.join(file).to_str()?, &mut self.buf).ok()?;
        Some(&self.buf)
    }
}

/// A container from its two halves, either of which may be missing: `usage`
/// if it has no cgroup, `config` if Docker's file could not be read.
fn container_service(id: String, config: Option<Config>, usage: Option<Usage>) -> Option<Service> {
    let Some(c) = config else {
        let name = id[..12].to_string();
        return Some(Service {
            kind: Kind::Container,
            id,
            name,
            container: None,
            project: None,
            state: None,
            started_ms: None,
            finished_ms: None,
            exit_code: None,
            stopped_by_user: false,
            restarts: None,
            usage: usage?,
        });
    };

    // Docker's order of precedence (Moby's State.State).
    let state = if c.running {
        if c.paused {
            Some(State::Paused)
        } else if c.restarting {
            Some(State::Restarting)
        } else {
            // With no cgroup it is not running, whatever the file says: it
            // is left over from a daemon that died. What happened to the
            // container since is not recorded.
            usage.map(|_| State::Running)
        }
    } else if c.dead {
        Some(State::Dead)
    } else if c.started_ms.is_none() {
        Some(State::Created)
    } else {
        Some(State::Exited)
    };
    if c.oneoff && !c.running {
        return None;
    }
    let stopped = matches!(state, Some(State::Exited | State::Dead | State::Restarting));
    let container = Some(c.name).filter(|name| !name.is_empty());
    Some(Service {
        kind: Kind::Container,
        name: c.compose_service.or_else(|| container.clone()).unwrap_or_else(|| id[..12].to_string()),
        id,
        container,
        project: c.compose_project,
        state,
        started_ms: c.started_ms,
        finished_ms: c.finished_ms.filter(|_| stopped),
        exit_code: c.exit_code.filter(|_| stopped),
        stopped_by_user: c.stopped_by_user && stopped,
        restarts: c.restarts,
        usage: usage.unwrap_or_default(),
    })
}

#[cfg(test)]
mod tests {
    use super::super::container::tests::{COMPOSE, EXITED, RUNNING, Root, TAIL, fixture};
    use super::*;

    const CPU_STAT: &str = "usage_usec 2932355100\nuser_usec 2064065161\nsystem_usec 868289939\nnr_periods 0\n";
    const EVENTS: &str = "low 0\nhigh 0\nmax 4\noom 2\noom_kill 1\noom_group_kill 0\n";

    #[test]
    fn keyed_matches_whole_keys() {
        assert_eq!(keyed(CPU_STAT, "usage_usec"), Some(2_932_355_100));
        assert_eq!(keyed(EVENTS, "oom"), Some(2), "not oom_kill");
        assert_eq!(keyed(EVENTS, "oom_kill"), Some(1));
        assert_eq!(keyed(CPU_STAT, "usage"), None);
        assert_eq!(keyed("", "x"), None);
    }

    #[test]
    fn working_set_leaves_out_reclaimable_cache() {
        assert_eq!(working_set("56401920\n", "anon 1\ninactive_file 8806400\n"), Some(47_595_520));
        assert_eq!(working_set("10\n", "inactive_file 20\n"), Some(0), "read a moment apart");
        assert_eq!(working_set("10\n", "anon 1\n"), None);
    }

    /// A host in a directory: cgroups, invocation links and a Docker root.
    struct Host(Root);

    impl Host {
        fn new(name: &str) -> Self {
            let root = Root::new(name);
            std::fs::create_dir_all(root.0.join("cgroup/system.slice")).unwrap();
            std::fs::create_dir_all(root.0.join("units")).unwrap();
            Self(root)
        }

        fn cgroup(&self, path: &str, populated: bool) {
            let dir = self.0.0.join("cgroup").join(path);
            std::fs::create_dir_all(&dir).unwrap();
            let events = format!("populated {}\nfrozen 0\n", u8::from(populated));
            for (file, text) in [
                ("cgroup.events", events.as_str()),
                ("cpu.stat", CPU_STAT),
                ("memory.current", "56401920\n"),
                ("memory.stat", "anon 1\ninactive_file 8806400\n"),
                ("memory.max", "max\n"),
                ("memory.events", EVENTS),
            ] {
                std::fs::write(dir.join(file), text).unwrap();
            }
        }

        fn sample(&self) -> Vec<Service> {
            let mut t = Tracker::with_roots(&self.0.0.join("cgroup"), &self.0.0.join("units"), &self.0.0);
            t.refresh_containers().unwrap();
            t.sample().unwrap()
        }
    }

    fn id(c: char) -> String {
        c.to_string().repeat(64)
    }

    #[test]
    fn a_running_container_is_named_for_its_compose_service() {
        let host = Host::new("svc-running");
        host.0.write(&id('a'), &fixture("simple-track-postgres-1", RUNNING, TAIL, COMPOSE));
        host.cgroup(&format!("system.slice/docker-{}.scope", id('a')), true);
        assert_eq!(
            host.sample(),
            vec![Service {
                kind: Kind::Container,
                id: id('a'),
                name: "postgres".into(),
                container: Some("simple-track-postgres-1".into()),
                project: Some("simple-track".into()),
                state: Some(State::Running),
                started_ms: Some(1_798_106_430_412),
                finished_ms: None,
                exit_code: None,
                stopped_by_user: false,
                restarts: Some(3),
                usage: Usage {
                    cpu_usec: Some(2_932_355_100),
                    working_set_bytes: Some(47_595_520),
                    memory_limit_bytes: None,
                    oom_kills: Some(1),
                },
            }]
        );
    }

    #[test]
    fn a_stopped_container_is_still_reported() {
        let host = Host::new("svc-exited");
        host.0.write(&id('b'), &fixture("job", EXITED, TAIL, "{}"));
        let s = &host.sample()[0];
        assert_eq!((s.name.as_str(), s.state, s.exit_code), ("job", Some(State::Exited), Some(137)));
        assert_eq!(s.finished_ms, Some(1_798_260_744_241));
        assert_eq!(s.usage, Usage::default(), "no cgroup: unknown, not zero");
    }

    #[test]
    fn docker_states() {
        let state = |fields: &str, cgroup: bool| {
            let config = container::parse(format!(r#"{{"Name":"/x","State":{{{fields}}}}}"#).as_bytes()).unwrap();
            container_service(id('a'), Some(config), cgroup.then(Usage::default)).unwrap().state
        };
        let started = r#""StartedAt":"2026-12-24T10:00:30Z""#;
        assert_eq!(state(&format!(r#""Running":true,{started}"#), true), Some(State::Running));
        assert_eq!(state(&format!(r#""Running":true,{started}"#), false), None, "stale file");
        assert_eq!(state(r#""Running":true,"Paused":true"#, true), Some(State::Paused));
        assert_eq!(state(r#""Running":true,"Restarting":true"#, false), Some(State::Restarting));
        assert_eq!(state(r#""Dead":true"#, false), Some(State::Dead));
        assert_eq!(state(r#""StartedAt":"0001-01-01T00:00:00Z""#, false), Some(State::Created));
        assert_eq!(state(started, false), Some(State::Exited));
    }

    #[test]
    fn without_dockers_files_a_container_keeps_its_usage() {
        let host = Host::new("svc-degraded");
        host.cgroup(&format!("system.slice/docker-{}.scope", id('c')), true);
        host.cgroup(&format!("docker/{}", id('d')), true);
        let got = host.sample();
        assert_eq!(got.iter().map(|s| s.name.as_str()).collect::<Vec<_>>(), ["cccccccccccc", "dddddddddddd"]);
        for s in &got {
            assert_eq!((s.state, s.restarts, s.container.as_ref()), (None, None, None));
            assert_eq!(s.usage.cpu_usec, Some(2_932_355_100));
        }
    }

    #[test]
    fn finished_compose_runs_are_left_out() {
        let host = Host::new("svc-oneoff");
        let labels = COMPOSE.replace("False", "True");
        host.0.write(&id('a'), &fixture("x-run-1", EXITED, TAIL, &labels));
        assert_eq!(host.sample(), vec![]);
    }

    #[test]
    fn units_are_the_hosts_own_services_only() {
        let host = Host::new("svc-units");
        for unit in ["caddy", "ssh", "systemd-journald", "docker", "polkit", "j-mon-agent"] {
            host.cgroup(&format!("system.slice/{unit}.service"), true);
        }
        host.cgroup("system.slice/setup.service", false);
        host.cgroup("system.slice/system-postgresql.slice/postgresql@18-main.service", true);
        host.cgroup("system.slice/system-getty.slice/getty@tty1.service", true);
        std::os::unix::fs::symlink("0f", host.0.0.join("units/invocation:caddy.service")).unwrap();

        let got = host.sample();
        assert_eq!(got.iter().map(|s| s.name.as_str()).collect::<Vec<_>>(), ["caddy", "postgresql@18-main"]);
        assert_eq!((got[0].kind, got[0].id.as_str()), (Kind::Systemd, "caddy.service"));
        assert_eq!(got[0].restarts, None, "needs D-Bus: unknown, not zero");
        assert!(got[0].started_ms.is_some());
        assert_eq!(got[1].started_ms, None);
    }

    #[test]
    fn the_cap_drops_the_longest_stopped_first() {
        let host = Host::new("svc-cap");
        for i in 0..MAX_SERVICES + 2 {
            let state = EXITED.replace("2026-12-26T04:52:24", &format!("2026-12-26T04:{:02}:{:02}", i / 60, i % 60));
            host.0.write(&format!("{i:064x}"), &fixture(&format!("old-{i:03}"), &state, TAIL, "{}"));
        }
        host.cgroup("system.slice/caddy.service", true);
        let got = host.sample();
        assert_eq!(got.len(), MAX_SERVICES);
        assert_eq!(got[0].name, "caddy");
        assert_eq!(got[1].name, "old-003");
    }

    #[test]
    fn no_cgroup_v2_is_an_error_to_report() {
        let root = Root::new("svc-v1");
        assert!(Tracker::with_roots(&root.0, &root.0, &root.0).sample().is_err());
    }
}
