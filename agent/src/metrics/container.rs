//! What Docker records about each container, from
//! `<docker root>/containers/<id>/config.v2.json`.
//!
//! cgroups say what a container uses, but not its name, its compose service,
//! how often it restarted, or that it exists at all once it has stopped.
//! The Docker API does, but its socket amounts to root and the agent's unit
//! denies it sockets. This file is the daemon's own copy (Moby's
//! `daemon/container/container.go`, type `Container`; checked against
//! v29.10.2), readable by root alone.
//!
//! **It also holds the container's environment, so its secrets.** [`parse`]
//! copies out the fields of [`Config`] and nothing else; no other part of
//! the file may reach a log line, an error or the wire.
//!
//! Health is deliberately not read. Docker keeps probe results in memory
//! ("skipping persistent storage to avoid unnecessary disk writes"), so the
//! status in the file is the one from the last start or stop, usually
//! `starting`.

use std::collections::HashMap;
use std::fs::File;
use std::io::{self, Read};
use std::os::unix::fs::MetadataExt;
use std::path::{Path, PathBuf};

use crate::json::{Malformed, Reader};

/// Far above any real one (tens of KB), so a runaway file cannot take the
/// agent past its memory limit.
const MAX_CONFIG_BYTES: u64 = 4 * 1024 * 1024;

#[derive(Clone, Debug, Default, PartialEq)]
pub struct Config {
    /// Without Docker's leading slash.
    pub name: String,
    pub compose_service: Option<String>,
    pub compose_project: Option<String>,
    /// Made by `docker compose run`, not one of the project's services.
    pub oneoff: bool,
    pub running: bool,
    pub paused: bool,
    pub restarting: bool,
    pub dead: bool,
    pub pid: Option<u32>,
    pub exit_code: Option<u32>,
    pub started_ms: Option<u64>,
    pub finished_ms: Option<u64>,
    /// Restarts made by the restart policy; Docker zeroes it on a manual
    /// start.
    pub restarts: Option<u64>,
    /// Stopped by someone (`docker stop`), not by itself.
    pub stopped_by_user: bool,
}

pub fn parse(bytes: &[u8]) -> Result<Config, Malformed> {
    let mut c = Config::default();
    let mut r = Reader::new(bytes);
    r.object(|r, key| {
        match key {
            "Name" => c.name = r.string()?.unwrap_or_default().trim_start_matches('/').to_string(),
            "RestartCount" => c.restarts = r.integer()?.and_then(|n| n.try_into().ok()),
            "HasBeenManuallyStopped" => c.stopped_by_user = r.boolean()? == Some(true),
            "State" => r.object(|r, key| {
                match key {
                    "Running" => c.running = r.boolean()? == Some(true),
                    "Paused" => c.paused = r.boolean()? == Some(true),
                    "Restarting" => c.restarting = r.boolean()? == Some(true),
                    "Dead" => c.dead = r.boolean()? == Some(true),
                    "Pid" => c.pid = r.integer()?.and_then(|n| n.try_into().ok()).filter(|&pid| pid > 0),
                    "ExitCode" => c.exit_code = r.integer()?.and_then(|n| n.try_into().ok()),
                    "StartedAt" => c.started_ms = r.string()?.as_deref().and_then(epoch_ms),
                    "FinishedAt" => c.finished_ms = r.string()?.as_deref().and_then(epoch_ms),
                    _ => {}
                }
                Ok(())
            })?,
            "Config" => r.object(|r, key| {
                if key != "Labels" {
                    return Ok(());
                }
                r.object(|r, key| {
                    match key {
                        "com.docker.compose.service" => c.compose_service = r.string()?.filter(|s| !s.is_empty()),
                        "com.docker.compose.project" => c.compose_project = r.string()?.filter(|s| !s.is_empty()),
                        "com.docker.compose.oneoff" => {
                            c.oneoff = r.string()?.is_some_and(|s| s.eq_ignore_ascii_case("true"));
                        }
                        _ => {}
                    }
                    Ok(())
                })
            })?,
            _ => {}
        }
        Ok(())
    })?;
    r.end()?;
    Ok(c)
}

/// An RFC 3339 time, as Go writes one, in milliseconds since the epoch.
/// `None` for Go's zero time (year 1), which Docker writes for "never".
fn epoch_ms(text: &str) -> Option<u64> {
    let digits = |from: usize, to: usize| -> Option<i64> {
        let part = text.get(from..to)?;
        part.bytes().all(|b| b.is_ascii_digit()).then(|| part.parse().ok())?
    };
    let punctuation = [(4, '-'), (7, '-'), (10, 'T'), (13, ':'), (16, ':')];
    if punctuation.iter().any(|&(i, c)| text.get(i..i + 1) != Some(c.encode_utf8(&mut [0; 4]))) {
        return None;
    }
    let (year, month, day) = (digits(0, 4)?, digits(5, 7)?, digits(8, 10)?);
    let (hour, minute, second) = (digits(11, 13)?, digits(14, 16)?, digits(17, 19)?);
    if !(1..=12).contains(&month) || !(1..=31).contains(&day) {
        return None;
    }

    let rest = text.get(19..)?;
    let (fraction, zone) = match rest.strip_prefix('.') {
        Some(rest) => rest.split_at(rest.find(|c: char| !c.is_ascii_digit())?),
        None => ("", rest),
    };
    let millis: i64 = format!("{fraction:0<3}").get(..3)?.parse().ok()?;
    let offset_minutes = match zone.as_bytes() {
        b"Z" => 0,
        [sign @ (b'+' | b'-'), _, _, b':', _, _] => {
            let minutes = zone.get(1..3)?.parse::<i64>().ok()? * 60 + zone.get(4..6)?.parse::<i64>().ok()?;
            if *sign == b'-' { -minutes } else { minutes }
        }
        _ => return None,
    };

    // Days since the epoch, counting years from March so the leap day is last.
    let (y, m) = if month > 2 { (year, month - 3) } else { (year - 1, month + 9) };
    let days = 365 * y + y / 4 - y / 100 + y / 400 + (153 * m + 2) / 5 + day - 1 - 719_468;
    let seconds = days * 86_400 + hour * 3600 + minute * 60 + second - offset_minutes * 60;
    u64::try_from(seconds * 1000 + millis).ok().filter(|&ms| ms > 0)
}

/// Whether `text` is a full container id.
pub fn is_id(text: &str) -> bool {
    text.len() == 64 && text.bytes().all(|b| matches!(b, b'0'..=b'9' | b'a'..=b'f'))
}

/// Identifies one version of a file. Docker replaces the file on every
/// change (write, then rename), so an unchanged stamp is unchanged content.
type Stamp = (u64, u64, i64, i64);

/// Every container's [`Config`], re-read only when its file changes.
pub struct Configs {
    dir: PathBuf,
    known: HashMap<String, (Stamp, Config)>,
    buf: Vec<u8>,
}

impl Configs {
    pub fn new(docker_root: &Path) -> Self {
        Self { dir: docker_root.join("containers"), known: HashMap::new(), buf: Vec::new() }
    }

    /// Bring the configs up to date. On an error the rest are still
    /// refreshed, and a container whose file could not be read keeps what
    /// was last known of it. No Docker on the host is simply no containers.
    pub fn refresh(&mut self) -> io::Result<()> {
        let entries = match std::fs::read_dir(&self.dir) {
            Ok(entries) => entries,
            Err(error) => {
                self.known.clear();
                return if error.kind() == io::ErrorKind::NotFound { Ok(()) } else { Err(error) };
            }
        };
        let mut failed = Ok(());
        let mut present = HashMap::with_capacity(self.known.len());
        for entry in entries.flatten() {
            let Some(id) = entry.file_name().to_str().filter(|name| is_id(name)).map(str::to_string) else {
                continue;
            };
            let before = self.known.remove(&id);
            match self.read(&id, before.as_ref()) {
                Ok(config) => {
                    present.insert(id, config);
                }
                Err(error) => {
                    // Removed since the listing.
                    if error.kind() == io::ErrorKind::NotFound {
                        continue;
                    }
                    if let Some(before) = before {
                        present.insert(id, before);
                    }
                    failed = Err(error);
                }
            }
        }
        self.known = present;
        failed
    }

    fn read(&mut self, id: &str, before: Option<&(Stamp, Config)>) -> io::Result<(Stamp, Config)> {
        let file = File::open(self.dir.join(id).join("config.v2.json"))?;
        let meta = file.metadata()?;
        let stamp = (meta.ino(), meta.len(), meta.mtime(), meta.mtime_nsec());
        if let Some(before) = before.filter(|(known, _)| *known == stamp) {
            return Ok(before.clone());
        }
        self.buf.clear();
        file.take(MAX_CONFIG_BYTES).read_to_end(&mut self.buf)?;
        let config = parse(&self.buf)
            .map_err(|Malformed| io::Error::new(io::ErrorKind::InvalidData, "incomplete or unexpected contents"))?;
        Ok((stamp, config))
    }

    pub fn get(&self, id: &str) -> Option<&Config> {
        self.known.get(id).map(|(_, config)| config)
    }

    pub fn ids(&self) -> impl Iterator<Item = &String> {
        self.known.keys()
    }
}

#[cfg(test)]
pub(crate) mod tests {
    use super::*;

    /// The shape Docker 29 writes, trimmed only in length. The environment,
    /// arguments and labels hold decoys for every field that is read.
    pub(crate) fn fixture(name: &str, state: &str, tail: &str, labels: &str) -> String {
        format!(
            r#"{{"StreamConfig":{{}},"State":{state},"ID":"67b9","Created":"2026-12-24T09:58:11.52Z","Managed":false,"Path":"docker-entrypoint.sh","Args":["--Name","\"Name\":\"/decoy\""],"Config":{{"Hostname":"67b9730434e8","Env":["POSTGRES_PASSWORD=hunter2\"}}],\"Name\":\"/decoy","JSON={{\"State\":{{\"Running\":false}}}}","PATH=/usr/bin"],"Cmd":["postgres"],"Image":"postgres:18","Volumes":null,"Entrypoint":["docker-entrypoint.sh"],"Labels":{labels},"Name":"decoy","Healthcheck":{{"Test":["CMD-SHELL","pg_isready"],"Interval":5000000000}}}},"Image":"sha256:0a1b","ImageManifest":{{"mediaType":"application/vnd.oci.image.manifest.v1+json","size":3626,"annotations":{{"Name":"decoy"}}}},"NetworkSettings":{{"Networks":{{"x_default":{{"IPAMConfig":null,"Aliases":["postgres"],"Name":"decoy"}}}},"Ports":{{"5432/tcp":null}}}},"LogPath":"","Name":"/{name}","Driver":"overlayfs","OS":"linux",{tail}"MountPoints":{{"/data":{{"Name":"decoy","RW":true}}}},"SecretReferences":null,"AppArmorProfile":"docker-default","ShmPath":"","SeccompProfile":"","NoNewPrivileges":false,"LocalLogCacheMeta":{{"HaveNotifyEnabled":false}}}}
"#
        )
    }

    pub(crate) const RUNNING: &str = r#"{"Running":true,"Paused":false,"Restarting":false,"OOMKilled":false,"Dead":false,"Pid":4242,"ExitCode":0,"Error":"","StartedAt":"2026-12-24T10:00:30.412345678Z","FinishedAt":"2026-12-24T09:59:58.1Z","Health":{"Status":"starting","FailingStreak":0,"Log":null}}"#;
    pub(crate) const EXITED: &str = r#"{"Running":false,"Paused":false,"Restarting":false,"OOMKilled":false,"Dead":false,"Pid":0,"ExitCode":137,"Error":"","StartedAt":"2026-12-24T10:00:30Z","FinishedAt":"2026-12-26T04:52:24.241222907Z","Health":null}"#;
    pub(crate) const TAIL: &str = r#""RestartCount":3,"HasBeenStartedBefore":true,"HasBeenManuallyStopped":false,"#;
    pub(crate) const COMPOSE: &str = r#"{"com.docker.compose.config-hash":"ab","com.docker.compose.oneoff":"False","com.docker.compose.project":"simple-track","com.docker.compose.service":"postgres","note":"{\"com.docker.compose.service\":\"decoy\"}"}"#;

    #[test]
    fn reads_the_named_fields_and_no_decoys() {
        let c = parse(fixture("simple-track-postgres-1", RUNNING, TAIL, COMPOSE).as_bytes()).unwrap();
        assert_eq!(
            c,
            Config {
                name: "simple-track-postgres-1".into(),
                compose_service: Some("postgres".into()),
                compose_project: Some("simple-track".into()),
                running: true,
                pid: Some(4242),
                exit_code: Some(0),
                started_ms: Some(1_798_106_430_412),
                finished_ms: Some(1_798_106_398_100),
                restarts: Some(3),
                ..Config::default()
            }
        );
        assert!(!format!("{c:?}").contains("hunter2"));
    }

    #[test]
    fn missing_null_and_unknown_fields_are_tolerated() {
        assert_eq!(parse(b"{}"), Ok(Config::default()));
        let c = parse(br#"{"State":null,"Config":{"Labels":null},"Name":"/web","RestartCount":-1,"New":{"a":[1]}}"#).unwrap();
        assert_eq!(c, Config { name: "web".into(), ..Config::default() });
        assert_eq!(c.restarts, None, "unknown, not zero");
    }

    #[test]
    fn a_half_written_file_is_refused_whole() {
        let doc = fixture("web", RUNNING, TAIL, COMPOSE);
        let doc = doc.trim_end();
        for end in 0..doc.len() {
            assert_eq!(parse(&doc.as_bytes()[..end]), Err(Malformed), "cut at {end}");
        }
    }

    #[test]
    fn times_convert_and_never_is_none() {
        assert_eq!(epoch_ms("1970-01-01T00:00:01Z"), Some(1_000));
        assert_eq!(epoch_ms("2024-02-29T12:34:56.789123Z"), Some(1_709_210_096_789));
        assert_eq!(epoch_ms("2024-02-29T12:34:56.7Z"), Some(1_709_210_096_700));
        assert_eq!(epoch_ms("2024-02-29T14:34:56+02:00"), Some(1_709_210_096_000));
        assert_eq!(epoch_ms("2024-02-29T07:04:56-05:30"), Some(1_709_210_096_000));
        for never in ["0001-01-01T00:00:00Z", "", "soon", "2024-02-29", "2024-13-01T00:00:00Z", "2024-02-29T12:34:56", "2024-02-29T12:34:56.", "ééééééééééééé"] {
            assert_eq!(epoch_ms(never), None, "{never:?}");
        }
    }

    /// A Docker root of its own per test, removed on drop.
    pub(crate) struct Root(pub PathBuf);

    impl Root {
        pub(crate) fn new(name: &str) -> Self {
            let dir = std::env::temp_dir().join(format!("j-mon-agent-{name}-{}", std::process::id()));
            let _ = std::fs::remove_dir_all(&dir);
            std::fs::create_dir_all(&dir).unwrap();
            Self(dir)
        }

        /// Replaces the file the way Docker does.
        pub(crate) fn write(&self, id: &str, contents: &str) {
            let dir = self.0.join("containers").join(id);
            std::fs::create_dir_all(&dir).unwrap();
            std::fs::write(dir.join(".tmp"), contents).unwrap();
            std::fs::rename(dir.join(".tmp"), dir.join("config.v2.json")).unwrap();
        }
    }

    impl Drop for Root {
        fn drop(&mut self) {
            let _ = std::fs::remove_dir_all(&self.0);
        }
    }

    #[test]
    fn no_docker_is_no_containers_and_no_error() {
        let root = Root::new("no-docker");
        let mut configs = Configs::new(&root.0.join("absent"));
        assert!(configs.refresh().is_ok());
        assert_eq!(configs.ids().count(), 0);
    }

    #[test]
    fn follows_changes_and_keeps_the_last_good_reading() {
        let root = Root::new("configs");
        let id = "ab".repeat(32);
        let mut configs = Configs::new(&root.0);

        root.write(&id, &fixture("web", RUNNING, TAIL, "{}"));
        root.write("not-a-container", "{}");
        configs.refresh().unwrap();
        assert_eq!(configs.ids().count(), 1);
        assert!(configs.get(&id).unwrap().running);

        root.write(&id, &fixture("web", EXITED, TAIL, "{}"));
        configs.refresh().unwrap();
        assert_eq!(configs.get(&id).unwrap().exit_code, Some(137));

        let whole = fixture("web", RUNNING, TAIL, "{}");
        root.write(&id, &whole[..whole.len() / 2]);
        let error = configs.refresh().unwrap_err().to_string();
        assert!(!error.contains("hunter2") && !error.contains("web"), "{error}");
        assert_eq!(configs.get(&id).unwrap().exit_code, Some(137), "kept through a torn read");

        root.write(&id, &whole);
        configs.refresh().unwrap();
        assert!(configs.get(&id).unwrap().running, "and retried");

        std::fs::remove_dir_all(root.0.join("containers").join(&id)).unwrap();
        configs.refresh().unwrap();
        assert!(configs.get(&id).is_none());
    }
}
