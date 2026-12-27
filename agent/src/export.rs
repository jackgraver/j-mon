//! `j-mon-agent export`: hand the spool to a collector over stdin/stdout.
//!
//! The collector runs this over SSH (`ssh host j-mon-agent export`), so the
//! agent needs no network code, no listening port and no token of its own:
//! the SSH login the operator already has is the authentication.
//!
//! # The stream
//!
//! Stdout is one JSON object per line:
//!
//! ```text
//! {"cursor":N,"metrics":{"resourceMetrics":[...]}}   zero or more
//! {"caught_up":true}                                  once the backlog is out
//! ```
//!
//! `metrics` is an OTLP `ExportMetricsServiceRequest` in OTLP/JSON, built by
//! joining the spooled samples, each already a list of `ResourceMetrics`
//! (see `wire`). `cursor` is the highest spool seq in it. Stdin takes lines of
//! `ack N` once the collector has *stored* everything up to N, and the spool
//! deletes what that covers. Nothing is deleted on read: when a connection
//! drops mid-transfer the next export sends what was not acked again, and the
//! collector counts the repeats as duplicates.
//!
//! Without `--follow`, export sends the backlog. With `--follow` it keeps the
//! session open and streams each new sample as the daemon writes it, which is
//! how a live view avoids a new SSH handshake per refresh. Either way, closing
//! stdin ends it once the backlog is out.
//!
//! The newest sample goes out with its process list attached (see `spool`);
//! every other sample goes without.
//!
//! `--packed` asks for a format about a twentieth of the size: see `packed`.
//!
//! # Two threads
//!
//! Acks are applied from the start, on a thread of their own, because sending
//! blocks for as long as the network does. The sending thread is the one that
//! ends the process, and only after the ack thread has applied everything it
//! was given (see `Acks`).
//!
//! # The journal
//!
//! Each connection leaves one line in the server's journal when it ends, also
//! if a signal ends it (see `Connection`).

use std::collections::VecDeque;
use std::io::{self, BufRead, Write};
use std::mem::MaybeUninit;
use std::path::{Path, PathBuf};
use std::process;
use std::ptr;
use std::sync::atomic::{AtomicBool, AtomicU64, Ordering};
use std::sync::{Arc, Condvar, Mutex, MutexGuard, PoisonError};
use std::thread::{self, JoinHandle};
use std::time::{Duration, Instant};

use crate::journal::{self, Priority};
use crate::lz;
use crate::packed::{self, Answer};
use crate::spool;

/// Samples per frame. The collector accepts up to 1024; staying well under
/// keeps each of its transactions short and each line under a megabyte or
/// so, OTLP/JSON being several KB a sample.
const BATCH: usize = 64;

/// A packed frame made here, rather than on disk, is ended past this many
/// bytes of samples. The same as a spool file.
const PACKED_BATCH_BYTES: usize = 1024 * 1024;

/// Packed frames sent ahead of the collector's confirmations. Waiting for
/// each would cost a round trip per frame; this many files are about 1.6 MB.
const WINDOW: usize = 32;

/// How long the collector has to answer a hello. Longer than a slow
/// connection needs, as the price of giving up is the plain format.
const ANSWER_WAIT: Duration = Duration::from_secs(30);

/// How long to wait for a collector that owes a confirmation and says nothing.
const PATIENCE: Duration = Duration::from_secs(300);

/// How often a follower checks for new samples. A stat and occasionally a
/// small read; well below anything the agent's own sampling costs.
const FOLLOW_POLL: Duration = Duration::from_millis(500);

/// How long after sending fails to go on applying acks. A collector that went
/// away closes stdin too, which ends the wait at once.
const ACK_GRACE: Duration = Duration::from_secs(2);

pub fn run(dir: &Path, follow: bool, packed: bool) {
    let connection = Arc::new(Connection::new(follow));
    connection.log_if_stopped();
    let result = export(dir, follow, packed, &connection);
    connection.log(result.as_ref().err());
    if let Err(error) = result {
        // A closed stdout is the collector hanging up, not a failure.
        if error.kind() == io::ErrorKind::BrokenPipe {
            return;
        }
        complain(&error.to_string());
        process::exit(1);
    }
}

fn export(dir: &Path, follow: bool, packed: bool, connection: &Connection) -> io::Result<()> {
    std::fs::read_dir(dir).map_err(|error| {
        io::Error::new(
            error.kind(),
            format!(
                "no backlog at {} ({error}); is the j-mon-agent service running, and is this user in its group?",
                dir.display()
            ),
        )
    })?;
    spool::set_shared_umask();

    let traffic = &connection.traffic;
    let mut out = io::BufWriter::new(Counted { inner: io::stdout().lock(), bytes: &traffic.bytes });
    let mut tail = Tail::new(dir.to_path_buf(), spool::read_cursor(dir)?, Arc::clone(traffic));
    let acks = Acks::start(dir, Arc::clone(traffic), Arc::clone(&connection.link));
    let sent = match packed {
        true => agree(&mut tail, &acks.link, &mut out),
        false => Ok(()),
    };
    match sent.and_then(|()| send(&mut tail, &acks.link, follow, &mut out)) {
        Ok(()) => acks.finish(),
        Err(error) => acks.finish_soon().and(Err(error)),
    }
}

/// What has gone out on this connection so far.
#[derive(Default)]
struct Traffic {
    samples: AtomicU64,
    bytes: AtomicU64,
    /// Highest seq sent, and so the highest the collector may ack.
    sent_to: AtomicU64,
    caught_up: AtomicBool,
}

struct Counted<'a, W> {
    inner: W,
    bytes: &'a AtomicU64,
}

impl<W: Write> Write for Counted<'_, W> {
    fn write(&mut self, buf: &[u8]) -> io::Result<usize> {
        let n = self.inner.write(buf)?;
        self.bytes.fetch_add(n as u64, Ordering::SeqCst);
        Ok(n)
    }

    fn flush(&mut self) -> io::Result<()> {
        self.inner.flush()
    }
}

/// What the journal is told of a connection.
struct Connection {
    follow: bool,
    started: Instant,
    traffic: Arc<Traffic>,
    link: Arc<Link>,
    logged: AtomicBool,
}

impl Connection {
    fn new(follow: bool) -> Self {
        Self {
            follow,
            started: Instant::now(),
            traffic: Arc::default(),
            link: Arc::new(Link::new()),
            logged: AtomicBool::new(false),
        }
    }

    fn log(&self, error: Option<&io::Error>) {
        let caught_up = self.traffic.caught_up.load(Ordering::SeqCst);
        match error {
            None if caught_up => self.write(Priority::Info, "the collector hung up"),
            None => self.write(Priority::Warning, "the collector hung up before it had everything"),
            Some(error) if error.kind() == io::ErrorKind::BrokenPipe => {
                self.write(Priority::Warning, "the connection broke while sending");
            }
            Some(error) => self.write(Priority::Warning, &error.to_string()),
        }
    }

    /// `key=value` like the collector's log, so that searching both for `conn=`
    /// finds the two sides of one connection.
    fn write(&self, priority: Priority, why: &str) {
        if self.logged.swap(true, Ordering::SeqCst) {
            return;
        }
        let traffic = &self.traffic;
        let (conn, packed, confirmed) = {
            let said = self.link.lock();
            let answer = said.answer.as_ref();
            let packed = answer.is_some_and(|answer| answer.format == packed::FORMAT);
            (answer.and_then(|answer| answer.conn.clone()), packed, said.confirmed)
        };
        let message = format!(
            "export ended: {why} conn={} kind={} format={} took={}s samples={} bytes={} sent_to={} confirmed_to={}",
            conn.as_deref().unwrap_or("unknown"),
            if self.follow { "live" } else { "on-demand" },
            if packed { "packed" } else { "plain" },
            self.started.elapsed().as_secs(),
            traffic.samples.load(Ordering::SeqCst),
            traffic.bytes.load(Ordering::SeqCst),
            traffic.sent_to.load(Ordering::SeqCst),
            confirmed,
        );
        journal::log(priority, &message);
    }

    /// Have the signals that would end this process silently leave a line first.
    /// To be called before there are other threads, which inherit the mask.
    fn log_if_stopped(self: &Arc<Self>) {
        const SIGNALS: [(libc::c_int, &str); 3] =
            [(libc::SIGHUP, "SIGHUP"), (libc::SIGINT, "SIGINT"), (libc::SIGTERM, "SIGTERM")];
        let mut set = MaybeUninit::uninit();
        // SAFETY: sigemptyset initialises the set that the others are given.
        let set = unsafe {
            libc::sigemptyset(set.as_mut_ptr());
            for (signal, _) in SIGNALS {
                libc::sigaddset(set.as_mut_ptr(), signal);
            }
            libc::pthread_sigmask(libc::SIG_BLOCK, set.as_ptr(), ptr::null_mut());
            set.assume_init()
        };
        let connection = Arc::clone(self);
        thread::spawn(move || {
            let mut signal = 0;
            // SAFETY: both point to live values of the right types.
            if unsafe { libc::sigwait(&set, &mut signal) } != 0 {
                return;
            }
            let name = SIGNALS.iter().find(|(number, _)| *number == signal).map_or("a signal", |(_, name)| name);
            connection.write(Priority::Warning, &format!("stopped by {name}"));
            process::exit(128 + signal);
        });
    }
}

/// Exchange hellos, and set `tail` up for what comes of it.
fn agree(tail: &mut Tail, link: &Arc<Link>, out: &mut impl Write) -> io::Result<()> {
    let dir = tail.dir.clone();
    let id = spool::id(&dir).unwrap_or_else(|error| {
        complain(&format!("cannot name this backlog: {error}"));
        String::new()
    });
    packed::write_hello(out, &id, spool::range(&dir)?)?;
    out.flush()?;

    let answer = link.answer(ANSWER_WAIT);
    if answer.format != packed::FORMAT {
        return Ok(());
    }
    if let Some((seq, at_ms)) = answer.held
        && seq > tail.sent
        && spool::holds(&dir, seq, at_ms)?
    {
        spool::ack(&dir, seq)?;
        tail.sent = seq;
        tail.traffic.sent_to.store(seq, Ordering::SeqCst);
        link.update(|said| said.confirmed = seq);
    }
    tail.packed = Some(Packing {
        link: Arc::clone(link),
        start: tail.sent,
        resent: 0,
        in_flight: VecDeque::new(),
        prev: Vec::new(),
    });
    Ok(())
}

fn send(tail: &mut Tail, link: &Link, follow: bool, out: &mut impl Write) -> io::Result<()> {
    let mut caught_up = false;
    loop {
        let sent = match caught_up {
            false => tail.catch_up(out),
            true if follow => tail.send_new(out).map(drop),
            true => Ok(()),
        };
        let resend = match sent {
            Ok(()) => {
                caught_up = true;
                tail.traffic.caught_up.store(true, Ordering::SeqCst);
                match link.next(if follow { FOLLOW_POLL } else { PATIENCE }) {
                    Event::Resend(after) => Some(after),
                    Event::Ended => return Ok(()),
                    // Whatever it has not confirmed by now stays here.
                    Event::Nothing if !follow => return Err(silent()),
                    Event::Nothing => None,
                }
            }
            Err(Stop::Resend(after)) => Some(after),
            Err(Stop::Ended) => return Ok(()),
            Err(Stop::Failed(error)) => return Err(error),
        };
        if resend.is_some_and(|after| tail.rewind(after)) {
            caught_up = false;
        }
    }
}

fn silent() -> io::Error {
    let text = format!("the collector said nothing for {}s", PATIENCE.as_secs());
    io::Error::new(io::ErrorKind::TimedOut, text)
}

/// Why sending stopped part way.
#[derive(Debug)]
enum Stop {
    Failed(io::Error),
    /// The collector wants everything after this seq again.
    Resend(u64),
    /// The collector closed stdin.
    Ended,
}

impl From<io::Error> for Stop {
    fn from(error: io::Error) -> Self {
        Stop::Failed(error)
    }
}

enum Event {
    Resend(u64),
    Ended,
    Nothing,
}

/// What the collector has said, from the thread that reads stdin to the one
/// that writes stdout.
struct Link {
    said: Mutex<Said>,
    changed: Condvar,
}

struct Said {
    answer: Option<Answer>,
    confirmed: u64,
    resend: Option<u64>,
    /// Nothing more will be read: stdin closed, or an ack failed to apply.
    ended: bool,
    last: Instant,
}

impl Link {
    fn new() -> Self {
        let said = Said { answer: None, confirmed: 0, resend: None, ended: false, last: Instant::now() };
        Self { said: Mutex::new(said), changed: Condvar::new() }
    }

    fn lock(&self) -> MutexGuard<'_, Said> {
        self.said.lock().unwrap_or_else(PoisonError::into_inner)
    }

    fn update(&self, change: impl FnOnce(&mut Said)) {
        let mut said = self.lock();
        change(&mut said);
        said.last = Instant::now();
        self.changed.notify_all();
    }

    fn wait(&self, timeout: Duration, done: impl Fn(&Said) -> bool) -> MutexGuard<'_, Said> {
        let waited = self.changed.wait_timeout_while(self.lock(), timeout, |said| !done(said));
        waited.unwrap_or_else(PoisonError::into_inner).0
    }

    fn answer(&self, timeout: Duration) -> Answer {
        self.wait(timeout, |said| said.answer.is_some() || said.ended).answer.clone().unwrap_or_default()
    }

    fn ended_within(&self, timeout: Duration) -> bool {
        self.wait(timeout, |said| said.ended).ended
    }

    /// Wait for something to do, or for the collector to be silent for
    /// `patience`.
    fn next(&self, patience: Duration) -> Event {
        let mut deadline = Instant::now() + patience;
        loop {
            let left = deadline.saturating_duration_since(Instant::now());
            let mut said = self.wait(left, |said| said.resend.is_some() || said.ended);
            if let Some(after) = said.resend.take() {
                return Event::Resend(after);
            }
            if said.ended {
                return Event::Ended;
            }
            let heard = said.last + patience;
            if heard <= deadline {
                return Event::Nothing;
            }
            deadline = heard;
        }
    }

    /// Wait until fewer than `WINDOW` of the frames sent are unconfirmed.
    fn make_room(&self, in_flight: &mut VecDeque<u64>) -> Result<(), Stop> {
        let blocked_since = Instant::now();
        let mut said = self.lock();
        loop {
            if let Some(after) = said.resend.take() {
                return Err(Stop::Resend(after));
            }
            if said.ended {
                return Err(Stop::Ended);
            }
            while in_flight.front().is_some_and(|cursor| *cursor <= said.confirmed) {
                in_flight.pop_front();
            }
            if in_flight.len() < WINDOW {
                return Ok(());
            }
            let left = PATIENCE.saturating_sub(said.last.max(blocked_since).elapsed());
            if left.is_zero() {
                return Err(silent().into());
            }
            said = self.changed.wait_timeout(said, left).unwrap_or_else(PoisonError::into_inner).0;
        }
    }
}

/// The thread reading stdin and applying the acks in it. It ends when stdin
/// closes or an ack cannot be applied.
struct Acks {
    thread: JoinHandle<io::Result<()>>,
    link: Arc<Link>,
    /// Held while an ack is being applied.
    applying: Arc<Mutex<()>>,
}

impl Acks {
    fn start(dir: &Path, traffic: Arc<Traffic>, link: Arc<Link>) -> Self {
        let dir = dir.to_path_buf();
        let applying = Arc::new(Mutex::new(()));
        let thread = thread::spawn({
            let (applying, link) = (Arc::clone(&applying), Arc::clone(&link));
            move || {
                let result = apply_acks(&dir, io::stdin().lock(), &traffic.sent_to, &applying, &link);
                link.update(|said| said.ended = true);
                result
            }
        });
        Self { thread, link, applying }
    }

    /// Wait for stdin to close and every ack to be applied.
    fn finish(self) -> io::Result<()> {
        self.thread.join().unwrap_or_else(|_| Err(io::Error::other("the thread applying confirmations panicked")))
    }

    /// `finish`, for when sending failed: stdin may be left open by a
    /// collector that has stopped caring, so give up on it after a while.
    fn finish_soon(self) -> io::Result<()> {
        if self.link.ended_within(ACK_GRACE) {
            return self.finish();
        }
        // Never released: the process is about to exit, and must not do so
        // part way through an ack.
        std::mem::forget(self.applying.lock());
        Ok(())
    }
}

/// Take in what the collector writes to `input` until it closes, applying each
/// `ack N`.
fn apply_acks(
    dir: &Path,
    input: impl BufRead,
    sent_to: &AtomicU64,
    applying: &Mutex<()>,
    link: &Link,
) -> io::Result<()> {
    for line in input.lines() {
        let line = line?;
        let (verb, rest) = line.trim().split_once(' ').unwrap_or((line.trim(), ""));
        let seq = match (verb, rest.trim().parse::<u64>()) {
            ("hello", _) => {
                link.update(|said| said.answer = Some(packed::parse_answer(rest)));
                continue;
            }
            ("resend", Ok(after)) => {
                link.update(|said| said.resend = Some(after));
                continue;
            }
            ("ack", Ok(seq)) => seq,
            _ => {
                complain(&format!("ignoring unrecognised input {line:?}"));
                continue;
            }
        };
        // Applying it would delete samples nobody has, and leave a cursor
        // that hides the ones still to come.
        if seq > sent_to.load(Ordering::SeqCst) {
            complain(&format!("ignoring a confirmation of {seq}, which has not been sent"));
            continue;
        }
        {
            let _applying = applying.lock();
            spool::ack(dir, seq)?;
        }
        link.update(|said| said.confirmed = said.confirmed.max(seq));
    }
    Ok(())
}

/// Report on stderr. Not `eprintln!`, which panics, and so aborts with acks
/// still unapplied, when the collector is no longer there to read it.
fn complain(message: &str) {
    let _ = writeln!(io::stderr(), "j-mon-agent export: {message}");
}

/// Reads spooled samples past a seq, remembering where it got to so a
/// follower only reads what is new.
struct Tail {
    dir: PathBuf,
    /// Highest seq already sent.
    sent: u64,
    /// The segment being read, whether it was thinned, and the byte offset
    /// reached in it. Thinning rewrites the text, so an offset from before
    /// it means nothing after.
    position: Option<(u64, bool, u64)>,
    traffic: Arc<Traffic>,
    /// Set once the collector has agreed to the packed format.
    packed: Option<Packing>,
}

struct Packing {
    link: Arc<Link>,
    /// The seq this connection's first frame comes after.
    start: u64,
    /// How often the collector has had something sent again.
    resent: u64,
    /// The cursors of frames sent and not yet confirmed.
    in_flight: VecDeque<u64>,
    /// The end of the last frame's lines, for the next to refer back to.
    prev: Vec<u8>,
}

impl Tail {
    fn new(dir: PathBuf, cursor: u64, traffic: Arc<Traffic>) -> Self {
        traffic.sent_to.store(cursor, Ordering::SeqCst);
        Self { dir, sent: cursor, position: None, traffic, packed: None }
    }

    /// Send the whole backlog, and say that that was it.
    fn catch_up(&mut self, out: &mut impl Write) -> Result<(), Stop> {
        let any = self.send_new(out)?;
        let ahead = || spool::read_latest(&self.dir).is_ok_and(|(seq, _)| seq > self.sent);
        // With nothing new since the last pull, send the latest reading
        // anyway, as a duplicate, so the collector's process snapshot is
        // current.
        if !any || (self.packed.is_some() && ahead()) {
            self.send_latest(out, true)?;
        }
        out.write_all(b"{\"caught_up\":true}\n")?;
        out.flush()?;
        Ok(())
    }

    /// Go back to sending what comes after `after`, or all that this connection
    /// has. False in the plain format, which has no such thing.
    fn rewind(&mut self, after: u64) -> bool {
        let Some(packing) = &mut self.packed else { return false };
        packing.resent += 1;
        packing.in_flight.clear();
        packing.prev.clear();
        self.sent = after.clamp(packing.start, self.sent);
        self.position = None;
        true
    }

    /// Send every sample past `self.sent`, then the latest reading if it is
    /// newer still. Returns whether anything went out.
    fn send_new(&mut self, out: &mut impl Write) -> Result<bool, Stop> {
        self.send_listed(spool::list(&self.dir)?, out)
    }

    fn send_listed(
        &mut self,
        mut segments: Vec<spool::Segment>,
        out: &mut impl Write,
    ) -> Result<bool, Stop> {
        let latest = spool::read_latest(&self.dir).ok();
        let mut any = false;
        let mut batch: Vec<spool::Line> = Vec::new();
        let mut batch_bytes = 0;

        let mut i = 0;
        while let Some(seg) = segments.get(i) {
            i += 1;
            // Skip segments wholly sent: every seq in one is below the next
            // segment's first, so if that is at or before sent+1 there is
            // nothing new here. This keeps a follower from re-reading the
            // whole backlog every poll.
            if segments.get(i).is_some_and(|next| next.first_seq <= self.sent + 1) {
                continue;
            }
            let offset = match self.position {
                Some((first, thinned, offset)) if (first, thinned) == (seg.first_seq, seg.thinned) => offset,
                _ => 0,
            };
            let mut file = None;
            let read = if self.packed.is_some() && seg.packed && seg.first_seq > self.sent {
                spool::read_packed(&seg.path).and_then(|packed| match packed.lines() {
                    Some(lines) => {
                        let end = packed.text.len() as u64;
                        file = Some(packed);
                        Ok((lines, end))
                    }
                    None => spool::read_lines(&seg.path, 0),
                })
            } else {
                spool::read_lines(&seg.path, offset)
            };
            let (lines, end) = match read {
                Ok(read) => read,
                // Compressed, thinned or acked away between listing and
                // opening. List again rather than move on: skipping it would
                // let the cursor pass samples that were never sent.
                Err(error) if error.kind() == io::ErrorKind::NotFound => {
                    segments = spool::list(&self.dir)?;
                    i = 0;
                    continue;
                }
                // Failing here would wedge every later pull behind a segment
                // that will never be readable.
                Err(error) if spool::is_damaged(&error) => {
                    self.set_aside(seg, &error, out)?;
                    continue;
                }
                Err(error) => return Err(error.into()),
            };
            self.position = Some((seg.first_seq, seg.thinned, end));
            if let Some(file) = file
                && let Some(last) = lines.last().map(|line| line.seq)
                && file.text.len() <= packed::MAX_TEXT
                // Its process list has to be put in.
                && latest.as_ref().is_none_or(|(seq, _)| *seq != last)
            {
                self.send_packed(out, last, &file.text, Some(&file.raw))?;
                any = true;
                continue;
            }
            for line in lines {
                // Queued counts as sent: a second listing covers it again.
                if line.seq <= batch.last().map_or(self.sent, |queued| queued.seq) {
                    continue;
                }
                batch_bytes += line.json.len();
                batch.push(line);
                if batch.len() == BATCH || self.packed.is_some() && batch_bytes >= PACKED_BATCH_BYTES {
                    self.send_batch(&mut batch, latest.as_ref(), out)?;
                    batch_bytes = 0;
                    any = true;
                }
            }
            // The next segment may go out as it is, which must not overtake.
            if self.packed.is_some() && !batch.is_empty() {
                self.send_batch(&mut batch, latest.as_ref(), out)?;
                batch_bytes = 0;
                any = true;
            }
        }
        if !batch.is_empty() {
            self.send_batch(&mut batch, latest.as_ref(), out)?;
            any = true;
        }

        // `latest` is written just before its spool line, so it can be one
        // ahead of the segments. Sending it now is what makes a follower's
        // view current; the spool line, when it lands, is then skipped. Not in
        // the packed format, where a confirmed sample needs a time and only
        // its line has that; `catch_up` sends it as a duplicate instead.
        if self.packed.is_none() && latest.as_ref().is_some_and(|(seq, _)| *seq > self.sent) {
            any |= self.send_latest(out, false)?;
        }
        Ok(any)
    }

    fn send_batch(
        &mut self,
        batch: &mut Vec<spool::Line>,
        latest: Option<&(u64, String)>,
        out: &mut impl Write,
    ) -> Result<(), Stop> {
        let cursor = batch.last().map_or(self.sent, |l| l.seq);
        let samples = batch.iter().map(|line| match latest {
            // The same reading, with its process list.
            Some((seq, full)) if *seq == line.seq => (line, full.as_str()),
            _ => (line, line.json.as_str()),
        });
        if self.packed.is_some() {
            let text: String =
                samples.map(|(line, json)| format!("{}\t{}\t{json}\n", line.seq, line.at_ms)).collect();
            self.send_packed(out, cursor, text.as_bytes(), None)?;
        } else {
            let samples: Vec<&str> = samples.map(|(_, json)| json).collect();
            self.send_frame(out, cursor, &samples)?;
        }
        batch.clear();
        Ok(())
    }

    /// Send the latest reading on its own, if it is the next one due. `force`
    /// sends it whatever it is, without moving the cursor past anything unsent.
    fn send_latest(&mut self, out: &mut impl Write, force: bool) -> Result<bool, Stop> {
        let Ok((seq, full)) = spool::read_latest(&self.dir) else {
            return Ok(false);
        };
        if self.packed.is_some() {
            self.send_packed(out, self.sent, format!("{seq}\t0\t{full}\n").as_bytes(), None)?;
            return Ok(true);
        }
        // The daemon may have taken several since the segments were read.
        // Those between are in the spool, and go out on the next look.
        let next = seq == self.sent + 1;
        if !next && !force {
            return Ok(false);
        }
        let cursor = if next { seq } else { self.sent };
        self.send_frame(out, cursor, &[full.as_str()])?;
        Ok(true)
    }

    fn send_frame(&mut self, out: &mut impl Write, cursor: u64, samples: &[&str]) -> Result<(), Stop> {
        self.send_with(out, cursor, samples.len(), |out| write_frame(out, cursor, samples))
    }

    /// Send lines in the packed format, `compressed` being what they are in on
    /// disk, if anything.
    fn send_packed(
        &mut self,
        out: &mut impl Write,
        cursor: u64,
        text: &[u8],
        compressed: Option<&[u8]>,
    ) -> Result<(), Stop> {
        let after = self.sent;
        let packing = self.packed.as_mut().expect("the packed format was agreed");
        packing.link.make_room(&mut packing.in_flight)?;
        packing.in_flight.push_back(cursor);
        let resent = packing.resent;

        let prev = text[text.len().saturating_sub(lz::MAX_DISTANCE)..].to_vec();
        let prev = std::mem::replace(&mut packing.prev, prev);
        let made;
        let (data, uses_prev) = match compressed {
            Some(data) => (data, false),
            None => {
                made = lz::compress_after(&prev, text);
                (&made[..], !prev.is_empty())
            }
        };
        let head = packed::Head { after, cursor, prev: uses_prev, resent };
        let samples = text.iter().filter(|b| **b == b'\n').count();
        self.send_with(out, cursor, samples, |out| packed::write_frame(out, &head, data))
    }

    /// Every frame goes out through here.
    fn send_with<W: Write>(
        &mut self,
        out: &mut W,
        cursor: u64,
        samples: usize,
        write: impl FnOnce(&mut W) -> io::Result<()>,
    ) -> Result<(), Stop> {
        // Before writing: the ack can arrive before `flush` has returned. Never
        // lowered: after a rewind, acks of what was sent before it still hold.
        self.traffic.sent_to.fetch_max(cursor, Ordering::SeqCst);
        write(out)?;
        // The collector acks only whole frames, so none may wait in a buffer.
        out.flush()?;
        self.traffic.samples.fetch_add(samples as u64, Ordering::SeqCst);
        self.sent = cursor;
        Ok(())
    }

    fn set_aside(&self, seg: &spool::Segment, why: &io::Error, out: &mut impl Write) -> io::Result<()> {
        let name = seg.path.file_name().unwrap_or_default().to_string_lossy();
        complain(&format!("setting {name} aside, and the samples in it: {why}"));
        spool::set_aside(&self.dir, seg)?;
        if self.packed.is_some() {
            writeln!(out, "{{\"damaged\":\"{name}\"}}")?;
        }
        Ok(())
    }
}

fn write_frame(out: &mut impl Write, cursor: u64, samples: &[&str]) -> io::Result<()> {
    write!(out, "{{\"cursor\":{cursor},\"metrics\":{{\"resourceMetrics\":[")?;
    for (i, sample) in samples.iter().enumerate() {
        if i > 0 {
            out.write_all(b",")?;
        }
        out.write_all(sample.as_bytes())?;
    }
    out.write_all(b"]}}\n")
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::fs;

    fn temp(name: &str) -> PathBuf {
        let path = std::env::temp_dir().join(format!("j-mon-agent-export-{name}-{}", process::id()));
        let _ = fs::remove_dir_all(&path);
        path
    }

    fn frames(out: Vec<u8>) -> Vec<String> {
        String::from_utf8(out).unwrap().lines().map(str::to_string).collect()
    }

    #[test]
    fn sends_the_backlog_past_the_cursor_with_processes_on_the_newest() {
        let dir = temp("backlog");
        let mut w = spool::Writer::open(&dir, 1 << 30, 60).unwrap();
        for i in 1..=3 {
            w.append(i, &format!("{{\"n\":{i}}}"), &format!("{{\"n\":{i},\"processes\":{{}}}}"))
                .unwrap();
        }
        spool::ack(&dir, 1).unwrap();

        let mut tail = Tail::new(dir.clone(), spool::read_cursor(&dir).unwrap(), Arc::default());
        let mut out = Vec::new();
        assert!(tail.send_new(&mut out).unwrap());
        assert_eq!(
            frames(out),
            [r#"{"cursor":3,"metrics":{"resourceMetrics":[{"n":2},{"n":3,"processes":{}}]}}"#]
        );

        // A follower sees nothing until the daemon writes again.
        let mut out = Vec::new();
        assert!(!tail.send_new(&mut out).unwrap());
        w.append(4, "{\"n\":4}", "{\"n\":4,\"processes\":{}}").unwrap();
        assert!(tail.send_new(&mut out).unwrap());
        assert_eq!(frames(out), [r#"{"cursor":4,"metrics":{"resourceMetrics":[{"n":4,"processes":{}}]}}"#]);
        fs::remove_dir_all(dir).unwrap();
    }

    #[test]
    fn latest_ahead_of_the_spool_goes_out_once() {
        let dir = temp("ahead");
        let mut w = spool::Writer::open(&dir, 1 << 30, 60).unwrap();
        w.append(1, "{\"n\":1}", "{\"n\":1,\"p\":1}").unwrap();
        // Simulate the window between `latest` and the spool line.
        fs::write(dir.join("latest"), "2\t{\"n\":2,\"p\":1}").unwrap();

        let mut tail = Tail::new(dir.clone(), 0, Arc::default());
        let mut out = Vec::new();
        tail.send_new(&mut out).unwrap();
        assert_eq!(
            frames(out),
            [
                r#"{"cursor":1,"metrics":{"resourceMetrics":[{"n":1}]}}"#,
                r#"{"cursor":2,"metrics":{"resourceMetrics":[{"n":2,"p":1}]}}"#,
            ]
        );

        // Its spool line then lands and is not sent again.
        w.append(2, "{\"n\":2}", "{\"n\":2,\"p\":1}").unwrap();
        let mut out = Vec::new();
        assert!(!tail.send_new(&mut out).unwrap());
        fs::remove_dir_all(dir).unwrap();
    }

    #[test]
    fn latest_further_ahead_never_moves_the_cursor_past_unsent_samples() {
        let dir = temp("far-ahead");
        let mut w = spool::Writer::open(&dir, 1 << 30, 60).unwrap();
        w.append(1, "{\"n\":1}", "{\"n\":1}").unwrap();
        fs::write(dir.join("latest"), "3\t{\"n\":3}").unwrap();

        let mut tail = Tail::new(dir.clone(), 0, Arc::default());
        let mut out = Vec::new();
        tail.send_new(&mut out).unwrap();
        tail.send_latest(&mut out, true).unwrap();
        assert_eq!(
            frames(out),
            [
                r#"{"cursor":1,"metrics":{"resourceMetrics":[{"n":1}]}}"#,
                r#"{"cursor":1,"metrics":{"resourceMetrics":[{"n":3}]}}"#,
            ]
        );
        fs::remove_dir_all(dir).unwrap();
    }

    #[test]
    fn a_segment_compressed_after_listing_is_still_sent_once() {
        let dir = temp("relist");
        let mut w = spool::Writer::open(&dir, 1 << 30, 60).unwrap();
        // Two samples fill a segment, so seven make three sealed and one active.
        let json = format!("{{\"f\":\"{}\"}}", "x".repeat(600_000));
        for i in 1..=7 {
            w.append(i, &json, "{}").unwrap();
        }
        fs::remove_file(dir.join("latest")).unwrap();

        // The listing a follower would hold from just before the third
        // segment was compressed.
        let mut listed = spool::segments(&dir).unwrap();
        assert!(listed[2].packed);
        listed[2].path.set_extension("");

        let mut out = Vec::new();
        let mut tail = Tail::new(dir.clone(), 0, Arc::default());
        tail.send_listed(listed, &mut out).unwrap();
        assert_eq!(tail.sent, 7);
        assert_eq!(String::from_utf8(out).unwrap().matches("\"f\"").count(), 7);
        fs::remove_dir_all(dir).unwrap();
    }

    /// A collector that confirms every frame the moment it is written.
    struct Confirming {
        dir: PathBuf,
        line: Vec<u8>,
        seqs: Vec<u64>,
    }

    impl Write for Confirming {
        fn write(&mut self, buf: &[u8]) -> io::Result<usize> {
            self.line.extend(buf);
            Ok(buf.len())
        }

        fn flush(&mut self) -> io::Result<()> {
            let frame = String::from_utf8(std::mem::take(&mut self.line)).unwrap();
            let number = |text: &str| text.split(|c: char| !c.is_ascii_digit()).next().unwrap().parse().unwrap();
            self.seqs.extend(frame.split("\"n\":").skip(1).map(number));
            spool::ack(&self.dir, number(frame.strip_prefix("{\"cursor\":").unwrap()))
        }
    }

    #[test]
    fn nothing_is_skipped_while_segments_are_compressed_and_deleted() {
        const COUNT: u64 = 400;
        let dir = temp("race");
        let mut w = spool::Writer::open(&dir, 1 << 30, 60).unwrap();
        let pad = "x".repeat(300_000);
        let writer = thread::spawn(move || {
            for n in 1..=COUNT {
                let json = format!("{{\"n\":{n},\"pad\":\"{pad}\"}}");
                w.append(n, &json, &json).unwrap();
            }
        });

        let mut out = Confirming { dir: dir.clone(), line: Vec::new(), seqs: Vec::new() };
        while fs::read_dir(&dir).unwrap().count() < 10 {
            thread::yield_now();
        }
        let mut tail = Tail::new(dir.clone(), 0, Arc::default());
        while tail.sent < COUNT {
            tail.send_new(&mut out).unwrap();
        }
        writer.join().unwrap();
        for pair in out.seqs.windows(2) {
            assert_eq!(pair[1], pair[0] + 1, "skipped or repeated");
        }
        assert_eq!((out.seqs[0], out.seqs.len() as u64), (1, COUNT));
        assert_eq!(spool::segments(&dir).unwrap().len(), 1);
        fs::remove_dir_all(dir).unwrap();
    }

    #[test]
    fn large_backlogs_are_split_into_batches() {
        let dir = temp("batches");
        let mut w = spool::Writer::open(&dir, 1 << 30, 60).unwrap();
        for i in 1..=(BATCH as u64 + 10) {
            w.append(i, "{}", "{}").unwrap();
        }
        let mut out = Vec::new();
        Tail::new(dir.clone(), 0, Arc::default()).send_new(&mut out).unwrap();
        let frames = frames(out);
        assert_eq!(frames.len(), 2);
        assert!(frames[0].starts_with(&format!("{{\"cursor\":{BATCH},")));
        fs::remove_dir_all(dir).unwrap();
    }
}
