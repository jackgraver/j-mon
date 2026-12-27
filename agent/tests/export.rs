//! `j-mon-agent export` as the collector meets it: the real binary, a real
//! spool directory, and connections that drop.

use std::collections::BTreeSet;
use std::fs;
use std::io::{BufRead, BufReader, Read, Write};
use std::ops::RangeInclusive;
use std::path::{Path, PathBuf};
use std::process::{Child, ChildStdin, ChildStdout, Command, ExitStatus, Stdio};
use std::thread;
use std::time::{Duration, Instant};

const SAMPLES: u64 = 1000;
const PER_SEGMENT: u64 = 30;
const PATIENCE: Duration = Duration::from_secs(10);
const MODES: [&[&str]; 2] = [&["export"], &["export", "--follow"]];

struct Spool(PathBuf);

impl Spool {
    /// Samples are padded so that one frame overfills a pipe: the agent is
    /// then still part way through the backlog when a test drops it.
    fn new(name: &str) -> Self {
        let dir = std::env::temp_dir().join(format!("j-mon-agent-e2e-{name}-{}", std::process::id()));
        let _ = fs::remove_dir_all(&dir);
        fs::create_dir_all(&dir).unwrap();
        let spool = Self(dir);
        for first in (1..=SAMPLES).step_by(PER_SEGMENT as usize) {
            spool.write_segment(first..=(first + PER_SEGMENT - 1).min(SAMPLES));
        }
        spool
    }

    fn write_segment(&self, seqs: RangeInclusive<u64>) {
        let pad = "x".repeat(2000);
        let path = self.0.join(format!("{:020}.seg", seqs.start()));
        let text: String = seqs.map(|n| format!("{n}\t{n}\t{{\"n\":{n},\"pad\":\"{pad}\"}}\n")).collect();
        fs::write(path, text).unwrap();
    }

    fn cursor(&self) -> u64 {
        fs::read_to_string(self.0.join("cursor")).map_or(0, |text| text.parse().unwrap())
    }

    fn first_seqs(&self) -> Vec<u64> {
        let mut seqs: Vec<u64> = fs::read_dir(&self.0)
            .unwrap()
            .filter_map(|e| e.unwrap().file_name().to_str()?.strip_suffix(".seg")?.parse().ok())
            .collect();
        seqs.sort();
        seqs
    }

    /// The segments that should be left once everything up to `cursor` is
    /// confirmed.
    fn expected_first_seqs(cursor: u64) -> Vec<u64> {
        (1..=SAMPLES)
            .step_by(PER_SEGMENT as usize)
            .filter(|first| first + PER_SEGMENT > cursor + 1 || first + PER_SEGMENT > SAMPLES)
            .collect()
    }
}

impl Drop for Spool {
    fn drop(&mut self) {
        let _ = fs::remove_dir_all(&self.0);
    }
}

struct Frame {
    cursor: u64,
    seqs: Vec<u64>,
}

struct Session {
    child: Child,
    stdin: Option<ChildStdin>,
    stdout: Option<BufReader<ChildStdout>>,
}

impl Session {
    fn start(dir: &Path, args: &[&str]) -> Self {
        let mut child = Command::new(env!("CARGO_BIN_EXE_j-mon-agent"))
            .args(args)
            .env("J_MON_SPOOL_DIR", dir)
            // Or every run would add to the journal of whoever tests this.
            .env("J_MON_JOURNAL_SOCKET", dir.join("journal"))
            .stdin(Stdio::piped())
            .stdout(Stdio::piped())
            .stderr(Stdio::piped())
            .spawn()
            .unwrap();
        let stdin = child.stdin.take();
        let stdout = child.stdout.take().map(BufReader::new);
        Self { child, stdin, stdout }
    }

    /// The next frame, or `None` at `caught_up`.
    fn frame(&mut self) -> Option<Frame> {
        let mut line = String::new();
        self.stdout.as_mut().unwrap().read_line(&mut line).unwrap();
        assert!(line.ends_with('\n'), "cut off after {} bytes", line.len());
        if line == "{\"caught_up\":true}\n" {
            return None;
        }
        let number = |text: &str| -> u64 {
            text.split(|c: char| !c.is_ascii_digit()).next().unwrap().parse().unwrap()
        };
        Some(Frame {
            cursor: number(line.strip_prefix("{\"cursor\":").unwrap()),
            seqs: line.split("\"n\":").skip(1).map(number).collect(),
        })
    }

    fn ack(&mut self, cursor: u64) {
        writeln!(self.stdin.as_mut().unwrap(), "ack {cursor}").unwrap();
    }

    /// Drop the connection, as sshd does when the client goes away.
    fn hang_up(&mut self) -> ExitStatus {
        self.stdin = None;
        self.stdout = None;
        self.wait()
    }

    fn wait(&mut self) -> ExitStatus {
        let mut status = None;
        eventually("the agent to exit", || {
            status = self.child.try_wait().unwrap();
            status.is_some()
        });
        status.unwrap()
    }

    fn drain(&mut self) -> Vec<u64> {
        let mut seqs = Vec::new();
        while let Some(frame) = self.frame() {
            self.ack(frame.cursor);
            seqs.extend(frame.seqs);
        }
        seqs
    }
}

impl Drop for Session {
    fn drop(&mut self) {
        let _ = self.child.kill();
        let _ = self.child.wait();
    }
}

fn eventually(what: &str, mut done: impl FnMut() -> bool) {
    let deadline = Instant::now() + PATIENCE;
    while !done() {
        assert!(Instant::now() < deadline, "timed out waiting for {what}");
        thread::sleep(Duration::from_millis(5));
    }
}

#[test]
fn a_dropped_connection_resends_only_what_was_not_confirmed() {
    for args in MODES {
        for confirmed_frames in [0, 1, 3, 10] {
            let spool = Spool::new("drop");
            let mut session = Session::start(&spool.0, args);
            let mut received = Vec::new();
            let mut confirmed = 0;
            for _ in 0..confirmed_frames {
                let frame = session.frame().unwrap();
                session.ack(frame.cursor);
                confirmed = frame.cursor;
                received.extend(frame.seqs);
            }
            let in_flight = session.frame().unwrap().seqs;
            received.extend(&in_flight);
            assert!(session.hang_up().success());

            assert_eq!(spool.cursor(), confirmed, "{args:?} after {confirmed_frames} frames");
            assert_eq!(spool.first_seqs(), Spool::expected_first_seqs(confirmed));

            let mut session = Session::start(&spool.0, args);
            let resumed = session.drain();
            assert!(session.hang_up().success());

            assert_eq!(resumed[..in_flight.len()], in_flight);
            assert_eq!(resumed.len() + received.len(), SAMPLES as usize + in_flight.len());
            let all: BTreeSet<u64> = received.into_iter().chain(resumed).collect();
            assert!(all.into_iter().eq(1..=SAMPLES));
            assert_eq!(spool.cursor(), SAMPLES);
            assert_eq!(spool.first_seqs(), Spool::expected_first_seqs(SAMPLES));
        }
    }
}

#[test]
fn confirmed_files_go_while_the_backlog_is_still_being_sent() {
    for args in MODES {
        let spool = Spool::new("early");
        let mut session = Session::start(&spool.0, args);
        let cursor = (0..3).map(|_| session.frame().unwrap().cursor).last().unwrap();
        session.ack(cursor);
        eventually("confirmed files to go", || {
            spool.first_seqs() == Spool::expected_first_seqs(cursor)
        });

        let rest = session.drain();
        assert!(rest.into_iter().eq(cursor + 1..=SAMPLES));
        assert!(session.hang_up().success());
    }
}

#[test]
fn a_one_shot_waits_for_the_last_confirmation() {
    let spool = Spool::new("last");
    let mut session = Session::start(&spool.0, &["export"]);
    while session.frame().is_some() {}
    thread::sleep(Duration::from_millis(300));
    assert!(session.child.try_wait().unwrap().is_none(), "exited before stdin closed");

    session.ack(SAMPLES);
    session.stdin = None;
    assert!(session.wait().success());
    assert_eq!(spool.cursor(), SAMPLES);
}

#[test]
fn a_one_shot_sends_the_whole_backlog_with_nothing_on_stdin() {
    let spool = Spool::new("nostdin");
    let mut session = Session::start(&spool.0, &["export"]);
    session.stdin = None;
    let mut seqs = Vec::new();
    while let Some(frame) = session.frame() {
        seqs.extend(frame.seqs);
    }
    assert!(seqs.into_iter().eq(1..=SAMPLES));
    assert!(session.wait().success());
    assert_eq!(spool.cursor(), 0);
}

#[test]
fn a_broken_stdout_alone_still_applies_confirmations_and_ends() {
    for args in MODES {
        let spool = Spool::new("stdout");
        let mut session = Session::start(&spool.0, args);
        let cursors: Vec<u64> = (0..5).map(|_| session.frame().unwrap().cursor).collect();
        for cursor in &cursors {
            session.ack(*cursor);
        }
        session.stdout = None;
        assert!(session.wait().success());
        assert_eq!(spool.cursor(), cursors[4]);
        assert_eq!(spool.first_seqs(), Spool::expected_first_seqs(cursors[4]));
        let litter = fs::read_dir(&spool.0)
            .unwrap()
            .any(|e| e.unwrap().file_name().to_string_lossy().contains(".tmp"));
        assert!(!litter, "exited part way through a confirmation");
    }
}

#[test]
fn a_confirmation_of_unsent_samples_deletes_nothing() {
    for args in MODES {
        let spool = Spool::new("bad");
        let mut session = Session::start(&spool.0, args);
        let first = session.frame().unwrap();
        for bad in [SAMPLES, SAMPLES * 10, u64::MAX] {
            session.ack(bad);
        }
        let rest = session.drain();
        assert!(rest.into_iter().eq(first.cursor + 1..=SAMPLES));
        assert!(session.hang_up().success());
        assert_eq!(spool.cursor(), SAMPLES);
    }
}

#[test]
fn nobody_reading_stderr_does_not_cost_confirmations() {
    let spool = Spool::new("stderr");
    let mut session = Session::start(&spool.0, &["export"]);
    session.child.stderr = None;
    let cursor = session.frame().unwrap().cursor;
    writeln!(session.stdin.as_mut().unwrap(), "nonsense").unwrap();
    session.ack(cursor);
    assert!(session.hang_up().success());
    assert_eq!(spool.cursor(), cursor);
}

#[test]
fn a_follower_streams_new_samples_and_ends_on_a_whole_line() {
    let spool = Spool::new("follow");
    let mut session = Session::start(&spool.0, &["export", "--follow"]);
    session.drain();

    spool.write_segment(SAMPLES + 1..=SAMPLES + 5);
    let live = session.frame().unwrap();
    assert!(live.seqs.into_iter().eq(SAMPLES + 1..=SAMPLES + 5));
    session.ack(live.cursor);

    session.stdin = None;
    let mut rest = String::new();
    session.stdout.as_mut().unwrap().read_to_string(&mut rest).unwrap();
    assert_eq!(rest, "");
    assert!(session.wait().success());
    assert_eq!(spool.cursor(), SAMPLES + 5);
}
