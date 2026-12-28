//! `j-mon-agent export --packed` as the collector meets it: the real binary
//! and a real spool directory. What the collector makes of the bytes is tested
//! on its side.

use std::fs;
use std::io::{BufRead, BufReader, Read, Write};
use std::os::unix::net::UnixDatagram;
use std::path::PathBuf;
use std::process::{Child, ChildStdin, ChildStdout, Command, Stdio};
use std::sync::mpsc;
use std::thread;
use std::time::Duration;

#[path = "../src/lz.rs"]
#[allow(dead_code)]
mod lz;

const FILES: u64 = 40;
const PER_FILE: u64 = 10;
/// In the finished files; five more are in the one being written.
const PACKED: u64 = FILES * PER_FILE;
const SAMPLES: u64 = PACKED + 5;
const WINDOW: usize = 32;

struct Spool(PathBuf);

impl Spool {
    fn new(name: &str) -> Self {
        let dir = std::env::temp_dir().join(format!("j-mon-agent-packed-{name}-{}", std::process::id()));
        let _ = fs::remove_dir_all(&dir);
        fs::create_dir_all(&dir).unwrap();
        for first in (1..=PACKED).step_by(PER_FILE as usize) {
            fs::write(dir.join(file(first)), lz::compress(lines(first, first + PER_FILE - 1).as_bytes())).unwrap();
        }
        fs::write(dir.join(format!("{:020}.seg", PACKED + 1)), lines(PACKED + 1, SAMPLES)).unwrap();
        fs::write(dir.join("latest"), format!("{SAMPLES}\t{{\"full\":{SAMPLES}}}")).unwrap();
        Self(dir)
    }

    fn cursor(&self) -> u64 {
        fs::read_to_string(self.0.join("cursor")).map_or(0, |text| text.parse().unwrap())
    }

    fn files(&self) -> usize {
        let count = |e: std::io::Result<fs::DirEntry>| e.unwrap().file_name().to_string_lossy().contains(".seg");
        fs::read_dir(&self.0).unwrap().map(count).filter(|is| *is).count()
    }
}

impl Drop for Spool {
    fn drop(&mut self) {
        let _ = fs::remove_dir_all(&self.0);
    }
}

fn file(first: u64) -> String {
    format!("{first:020}.seg.lz")
}

fn lines(first: u64, last: u64) -> String {
    (first..=last).map(|n| format!("{n}\t{}\t{{\"n\":{n}}}\n", n * 1000)).collect()
}

#[derive(Debug)]
struct Frame {
    after: u64,
    cursor: u64,
    prev: bool,
    resent: bool,
    data: Vec<u8>,
}

struct Session {
    child: Child,
    stdin: Option<ChildStdin>,
    stdout: BufReader<ChildStdout>,
    damaged: Vec<String>,
}

fn number(line: &str, key: &str) -> u64 {
    let rest = &line[line.find(&format!("\"{key}\":")).unwrap() + key.len() + 3..];
    rest.split(|c: char| !c.is_ascii_digit()).next().unwrap().parse().unwrap()
}

impl Session {
    fn start(spool: &Spool, follow: bool) -> Self {
        let mut child = Command::new(env!("CARGO_BIN_EXE_j-mon-agent"))
            .args(["export", "--packed"])
            .args(follow.then_some("--follow"))
            .env("J_MON_SPOOL_DIR", &spool.0)
            // Or every run would add to the journal of whoever tests this.
            .env("J_MON_JOURNAL_SOCKET", spool.0.join("journal"))
            .stdin(Stdio::piped())
            .stdout(Stdio::piped())
            .stderr(Stdio::null())
            .spawn()
            .unwrap();
        let stdin = child.stdin.take();
        let stdout = BufReader::new(child.stdout.take().unwrap());
        let mut session = Self { child, stdin, stdout, damaged: Vec::new() };
        let hello = session.line();
        assert!(hello.starts_with("{\"hello\":{\"format\":1,\"backlog\":\""), "{hello}");
        assert_eq!(number(&hello, "last"), SAMPLES);
        session
    }

    fn agreed(spool: &Spool, answer: &str) -> Self {
        let mut session = Self::start(spool, false);
        session.say(answer);
        session
    }

    fn line(&mut self) -> String {
        let mut line = String::new();
        self.stdout.read_line(&mut line).unwrap();
        line
    }

    fn say(&mut self, line: &str) {
        writeln!(self.stdin.as_mut().unwrap(), "{line}").unwrap();
    }

    /// The next frame, or `None` at `caught_up`.
    fn frame(&mut self) -> Option<Frame> {
        loop {
            let head = self.line();
            if head == "{\"caught_up\":true}\n" {
                return None;
            }
            if let Some(rest) = head.strip_prefix("{\"damaged\":\"") {
                self.damaged.push(rest.trim_end_matches("\"}\n").to_string());
                continue;
            }
            let mut data = vec![0; number(&head, "bytes") as usize];
            self.stdout.read_exact(&mut data).unwrap();
            let (prev, resent) = (head.contains("\"prev\":true"), head.contains("\"resent\":"));
            return Some(Frame { after: number(&head, "after"), cursor: number(&head, "cursor"), prev, resent, data });
        }
    }

    /// Confirm frames as they come, up to `caught_up`.
    fn drain(&mut self) -> Vec<Frame> {
        let mut frames = Vec::new();
        while let Some(frame) = self.frame() {
            self.say(&format!("ack {}", frame.cursor));
            frames.push(frame);
        }
        frames
    }

    fn end(mut self) {
        self.stdin = None;
        assert!(self.child.wait().unwrap().success());
    }
}

impl Drop for Session {
    fn drop(&mut self) {
        let _ = self.child.kill();
        let _ = self.child.wait();
    }
}

fn assert_unbroken(frames: &[Frame], from: u64, to: u64) {
    let mut at = from;
    for frame in frames {
        assert_eq!(frame.after, at);
        assert!(frame.cursor > at);
        at = frame.cursor;
    }
    assert_eq!(at, to);
}

#[test]
fn finished_files_are_sent_as_they_are_and_deleted_once_confirmed() {
    let spool = Spool::new("whole");
    let on_disk: Vec<Vec<u8>> =
        (1..=PACKED).step_by(PER_FILE as usize).map(|first| fs::read(spool.0.join(file(first))).unwrap()).collect();

    let mut session = Session::agreed(&spool, "hello format=1 conn=x");
    let frames = session.drain();
    assert_unbroken(&frames, 0, SAMPLES);
    assert_eq!(frames.len() as u64, FILES + 1);
    for (frame, on_disk) in frames.iter().zip(&on_disk) {
        assert!(!frame.prev && frame.data == *on_disk);
    }
    assert!(frames.last().unwrap().prev);
    session.end();
    assert_eq!((spool.cursor(), spool.files()), (SAMPLES, 1));
}

#[test]
fn the_newest_sample_has_its_process_list_even_in_a_finished_file() {
    let spool = Spool::new("latest");
    fs::remove_file(spool.0.join(format!("{:020}.seg", PACKED + 1))).unwrap();
    fs::write(spool.0.join(file(PACKED + 1)), lz::compress(lines(PACKED + 1, SAMPLES).as_bytes())).unwrap();
    let mut session = Session::agreed(&spool, &format!("hello format=1 held={PACKED}@{}", PACKED * 1000));
    let frames = session.drain();
    assert_unbroken(&frames, PACKED, SAMPLES);
    let text = String::from_utf8(lz::decompress(&frames[0].data).unwrap()).unwrap();
    assert!(text.ends_with(&format!("{SAMPLES}\t{}\t{{\"full\":{SAMPLES}}}\n", SAMPLES * 1000)), "{text}");
}

#[test]
fn only_so_much_is_sent_ahead() {
    let spool = Spool::new("window");
    let mut session = Session::agreed(&spool, "hello format=1");
    let cursors: Vec<u64> = (0..WINDOW).map(|_| session.frame().unwrap().cursor).collect();
    thread::scope(|scope| {
        let (tx, rx) = mpsc::channel();
        let (mut stdin, session) = (session.stdin.take().unwrap(), &mut session);
        scope.spawn(move || tx.send(session.frame().unwrap().cursor));
        assert!(rx.recv_timeout(Duration::from_millis(300)).is_err(), "sent more than the window");
        writeln!(stdin, "ack {}", cursors[0]).unwrap();
        assert_eq!(rx.recv_timeout(Duration::from_secs(10)).unwrap(), cursors[WINDOW - 1] + PER_FILE);
    });
}

#[test]
fn what_the_collector_holds_counts_as_confirmed() {
    let spool = Spool::new("held");
    let mut session = Session::agreed(&spool, "hello format=1 held=104@104000");
    let frames = session.drain();
    // The file it is in goes out in part.
    assert_unbroken(&frames, 104, SAMPLES);
    assert_eq!(frames[0].cursor, 110);
    assert_eq!(lz::decompress(&frames[0].data).unwrap(), lines(105, 110).as_bytes());
    session.end();
}

#[test]
fn a_position_that_does_not_fit_the_backlog_deletes_nothing() {
    for held in ["104@99", "405@1", "406@406000", "9999999@5", "18446744073709551615@405000", "0@0", "x@y", ""] {
        let spool = Spool::new("misfit");
        let mut session = Session::agreed(&spool, &format!("hello format=1 held={held}"));
        assert_eq!(session.frame().unwrap().after, 0, "{held}");
        assert_eq!((spool.cursor(), spool.files() as u64), (0, FILES + 1), "{held}");
    }
}

#[test]
fn samples_are_sent_again_on_request() {
    let spool = Spool::new("resend");
    let mut session = Session::agreed(&spool, "hello format=1");
    for _ in 0..5 {
        session.frame();
    }
    session.say("ack 20");
    session.say("resend 20");
    let again = loop {
        let frame = session.frame().unwrap();
        if frame.resent {
            break frame;
        }
    };
    assert_eq!(again.after, 20);
    assert_eq!(again.data, lz::compress(lines(21, 30).as_bytes()));
    session.say("ack 30");
    assert_unbroken(&session.drain(), 30, SAMPLES);

    // Also once everything has gone out.
    session.say(&format!("resend {PACKED}"));
    let last = session.drain();
    assert_unbroken(&last, PACKED, SAMPLES);
    assert!(!last[0].prev);
    session.end();
    assert_eq!(spool.cursor(), SAMPLES);
}

#[test]
fn sending_all_of_it_again_starts_where_the_connection_did() {
    let spool = Spool::new("resend-all");
    // Leaves more than WINDOW frames, or the agent could catch up before it reads the resend.
    let mut session = Session::agreed(&spool, "hello format=1 held=54@54000");
    while session.frame().is_some_and(|frame| frame.cursor < 200) {}
    session.say("resend 0");
    let again = std::iter::from_fn(|| session.frame()).find(|frame| frame.resent).unwrap();
    assert_eq!((again.after, again.cursor, again.prev), (54, 60, false));
}

#[test]
fn a_damaged_file_is_set_aside_and_the_rest_is_sent() {
    for packed in [true, false] {
        let spool = Spool::new("damaged");
        let bad = spool.0.join(file(101));
        let mut bytes = fs::read(&bad).unwrap();
        bytes.truncate(20);
        fs::write(&bad, &bytes).unwrap();

        let mut session = Session::start(&spool, false);
        if packed {
            session.say("hello format=1");
            let frames = session.drain();
            assert_unbroken(&frames, 0, SAMPLES);
            assert_eq!(frames.len() as u64, FILES);
            assert_eq!(session.damaged, [file(101)]);
        } else {
            session.say("hello format=0");
            let mut line = String::new();
            while line != "{\"caught_up\":true}\n" {
                line = session.line();
            }
            session.say(&format!("ack {SAMPLES}"));
        }
        session.end();
        assert_eq!(spool.cursor(), SAMPLES);
        assert_eq!(fs::read(spool.0.join(file(101) + ".damaged")).unwrap(), bytes);
    }
}

/// Stands in for journald.
struct Journal(UnixDatagram);

impl Journal {
    fn listen(spool: &Spool) -> Self {
        let socket = UnixDatagram::bind(spool.0.join("journal")).unwrap();
        socket.set_read_timeout(Some(Duration::from_secs(10))).unwrap();
        Self(socket)
    }

    fn entry(&self) -> String {
        let mut buf = [0; 4096];
        let n = self.0.recv(&mut buf).expect("a line in the journal");
        String::from_utf8(buf[..n].to_vec()).unwrap()
    }

    fn assert_empty(&self) {
        self.0.set_nonblocking(true).unwrap();
        assert!(self.0.recv(&mut [0; 16]).is_err(), "more than one line for a connection");
    }
}

#[test]
fn a_connection_leaves_one_line_in_the_journal() {
    let spool = Spool::new("journal");
    let journal = Journal::listen(&spool);
    let mut session = Session::agreed(&spool, "hello format=1 conn=ab12cd34");
    session.drain();
    session.end();
    let entry = journal.entry();
    assert!(
        entry.starts_with("PRIORITY=6\nSYSLOG_IDENTIFIER=j-mon-agent\nMESSAGE=export ended: the collector hung up conn=ab12cd34 kind=on-demand format=packed took="),
        "{entry}"
    );
    assert!(entry.contains(&format!(" samples={SAMPLES} bytes=")), "{entry}");
    assert!(entry.ends_with(&format!(" sent_to={SAMPLES} confirmed_to={SAMPLES}\n")), "{entry}");
    journal.assert_empty();
}

#[test]
fn the_journal_says_why_a_connection_ended_early() {
    let spool = Spool::new("journal-early");
    let journal = Journal::listen(&spool);

    let mut session = Session::agreed(&spool, "hello format=1 conn=../../x");
    session.frame().unwrap();
    session.stdin = None;
    let entry = journal.entry();
    assert!(entry.contains("MESSAGE=export ended: the collector hung up before it had everything conn=unknown"), "{entry}");
    assert!(entry.starts_with("PRIORITY=4\n"), "{entry}");
    drop(session);

    let mut session = Session::agreed(&spool, "hello format=1 conn=cd");
    session.drain();
    let status = Command::new("kill").args(["-HUP", &session.child.id().to_string()]).status().unwrap();
    assert!(status.success());
    let entry = journal.entry();
    assert!(entry.contains("export ended: stopped by SIGHUP conn=cd "), "{entry}");
    assert_eq!(session.child.wait().unwrap().code(), Some(129));
    journal.assert_empty();
}

#[test]
fn a_journal_that_takes_nothing_holds_nothing_up() {
    let spool = Spool::new("journal-full");
    let journal = Journal::listen(&spool);
    let filler = UnixDatagram::unbound().unwrap();
    filler.set_nonblocking(true).unwrap();
    while filler.send_to(b"x", spool.0.join("journal")).is_ok() {}
    let mut session = Session::agreed(&spool, "hello format=1");
    session.drain();
    session.say(&format!("ack {SAMPLES}"));
    session.end();
    assert_eq!(spool.cursor(), SAMPLES);
    drop(journal);
}

#[test]
fn without_agreement_the_plain_format_is_sent() {
    for answer in [Some("hello format=0"), Some("hello format=2"), Some("hello"), None] {
        let spool = Spool::new("plain");
        let mut session = Session::start(&spool, false);
        match answer {
            Some(answer) => session.say(answer),
            None => session.stdin = None,
        }
        assert!(session.line().starts_with("{\"cursor\":64,\"metrics\":{"), "{answer:?}");
    }
}

#[test]
fn a_follower_sends_new_samples_after_the_backlog() {
    let spool = Spool::new("follow");
    let mut session = Session::start(&spool, true);
    session.say("hello format=1");
    session.drain();
    let mut active = fs::OpenOptions::new().append(true).open(spool.0.join(format!("{:020}.seg", PACKED + 1))).unwrap();
    active.write_all(lines(SAMPLES + 1, SAMPLES + 1).as_bytes()).unwrap();
    let live = session.frame().unwrap();
    assert_eq!((live.after, live.cursor, live.prev), (SAMPLES, SAMPLES + 1, true));
    session.end();
}
