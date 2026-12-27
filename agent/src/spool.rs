//! The spool: samples the collector has not collected yet, kept on disk.
//!
//! The collector is not always running, so it pulls rather than the agent
//! pushing (see `export`). Between pulls every sample lands here, and the
//! collector acknowledges what it has stored so this end can delete it. The
//! spool is therefore a backlog, not a history: with a collector pulling
//! regularly it holds minutes of data, and it only grows while nobody pulls.
//!
//! # Layout
//!
//! ```text
//! <dir>/latest                    "<seq>\t<sample with processes>"
//! <dir>/<seq>.seg                 "<seq>\t<at_ms>\t<sample>" per line
//! <dir>/<seq>.thin.seg            a segment that has been thinned
//! <dir>/<seq>[.thin].seg.lz       either of those, compressed (see `lz`)
//! <dir>/cursor                    highest seq the collector has stored
//! <dir>/id                        names this numbering to collectors
//! <dir>/<...>.seg.lz.damaged      a compressed segment that cannot be read
//! <dir>/counts                    what was lost, thinned, dropped or damaged
//! <dir>/.lock                     flock serialising deletes and rewrites
//! ```
//!
//! Every line has a sequence number that only ever increases, and that is
//! what acknowledgements refer to. Not the timestamp: a clock stepped
//! backwards would otherwise make an ack swallow samples never delivered.
//!
//! Segment files are named by their first seq, so a segment is wholly
//! acknowledged once the *next* segment starts at or before `cursor + 1`.
//! The newest segment is never deleted by an ack, because the daemon may
//! still be appending to it; it goes once a newer one exists.
//!
//! # Staying small
//!
//! A segment is compressed once it is sealed, about twentyfold: OTLP/JSON
//! barely changes from one sample to the next. The one being written stays
//! plain text, so appends are still a single write and a follower can tail
//! it. The cap counts bytes on disk, after compression.
//!
//! Spooled samples carry no process list. The collector keeps only the
//! newest process snapshot per host, so storing one per sample would be most
//! of the spool's size spent on data that is discarded on arrival. The latest
//! full sample is kept in `latest` instead, and attached on export.
//!
//! When the backlog passes half of its cap, the oldest segments are thinned
//! to one sample per `thin_secs`. That loses less than it sounds: the wire
//! carries counters, so the collector's rate over a thinned window is still
//! the exact average across it — what goes is the detail inside the window.
//! Only past the full cap are whole segments dropped, oldest first.
//!
//! # Sharing
//!
//! The daemon usually runs as root (per-process I/O needs it) and `export`
//! runs as whoever the collector SSHes in as. The install puts the directory
//! in a shared group with the setgid bit, and both ends run with umask 007,
//! so everything here is readable and replaceable by that group.

use std::fs::{self, File, OpenOptions};
use std::io::{self, BufRead, BufReader, Seek, SeekFrom, Write};
use std::os::fd::AsRawFd;
use std::path::{Path, PathBuf};

use crate::lz;

/// Rotate to a new segment past this size. Small enough that acks free
/// space promptly and thinning works in modest steps; large enough that a
/// day's backlog is tens of files, not thousands.
const SEGMENT_BYTES: u64 = 1024 * 1024;

const LATEST_FILE: &str = "latest";
const CURSOR_FILE: &str = "cursor";
const LOCK_FILE: &str = ".lock";
const ID_FILE: &str = "id";
const COUNTS_FILE: &str = "counts";
const DAMAGED_EXT: &str = ".damaged";
/// Damaged segments kept, so that a failing disk cannot fill up with them.
const MAX_DAMAGED: usize = 16;
const SEGMENT_EXT: &str = ".seg";
const THIN_MARK: &str = ".thin";
const PACKED_EXT: &str = ".lz";

/// One segment file on disk.
#[derive(Clone, Debug, PartialEq)]
pub struct Segment {
    pub first_seq: u64,
    pub path: PathBuf,
    pub thinned: bool,
    pub packed: bool,
    pub bytes: u64,
}

/// One spooled sample.
#[derive(Clone, Debug, PartialEq)]
pub struct Line {
    pub seq: u64,
    pub at_ms: u64,
    pub json: String,
}

/// What collectors will never get, or not in full, since the spool was made.
#[derive(Clone, Copy, Debug, Default, PartialEq)]
pub struct Counts {
    /// Samples that could not be written.
    pub lost: u64,
    /// Segments, for the rest.
    pub thinned: u64,
    pub dropped: u64,
    pub damaged: u64,
}

impl Counts {
    fn plus(self, more: Self) -> Self {
        Self {
            lost: self.lost + more.lost,
            thinned: self.thinned + more.thinned,
            dropped: self.dropped + more.dropped,
            damaged: self.damaged + more.damaged,
        }
    }

    fn read(dir: &Path) -> io::Result<Self> {
        let text = match fs::read_to_string(dir.join(COUNTS_FILE)) {
            Err(error) if error.kind() == io::ErrorKind::NotFound => return Ok(Self::default()),
            read => read?,
        };
        let count = |name: &str| {
            let line = text.lines().find_map(|line| line.strip_prefix(name)?.strip_prefix(' '));
            line.and_then(|n| n.parse().ok()).unwrap_or(0)
        };
        Ok(Self {
            lost: count("lost"),
            thinned: count("thinned"),
            dropped: count("dropped"),
            damaged: count("damaged"),
        })
    }

    /// Add these to the counts on disk, which the daemon and `export` share.
    fn save(self, dir: &Path, _lock: &Lock) -> io::Result<()> {
        let Self { lost, thinned, dropped, damaged } = Self::read(dir)?.plus(self);
        let text = format!("lost {lost}\nthinned {thinned}\ndropped {dropped}\ndamaged {damaged}\n");
        replace_with(&dir.join(COUNTS_FILE), text.as_bytes(), true)
    }
}

#[derive(Clone, Copy, Debug, Default, PartialEq)]
pub struct Health {
    /// On disk, including what is collected but not yet deleted.
    pub bytes: u64,
    pub max_bytes: u64,
    /// When the oldest sample not collected was taken, if there is one.
    pub oldest_ms: Option<u64>,
    pub counts: Counts,
}

/// The writing end, owned by the daemon.
pub struct Writer {
    dir: PathBuf,
    max_bytes: u64,
    thin_ms: u64,
    next_seq: u64,
    active: Option<Active>,
    /// None once the segments may have changed.
    sealed: Option<Sealed>,
    counts: Counts,
    /// Not on disk yet, most likely because nothing can be written.
    unsaved: Counts,
}

struct Active {
    file: File,
    bytes: u64,
    first_seq: u64,
    /// When each sample in it was taken.
    times: Vec<u64>,
}

/// The other segments, as of when the collector had confirmed up to `cursor`.
/// Kept because listing a large backlog for every sample would cost more than
/// the rest of the bookkeeping together.
struct Sealed {
    cursor: u64,
    bytes: u64,
    oldest_ms: Option<u64>,
}

impl Writer {
    /// Open (creating if needed) the spool and work out where numbering
    /// resumes. Always starts a new segment, so a line half-written when the
    /// previous run died is left at the end of a sealed file, where readers
    /// skip it, instead of being glued to the next one.
    pub fn open(dir: &Path, max_bytes: u64, thin_secs: u64) -> io::Result<Self> {
        fs::create_dir_all(dir)?;
        let mut last = read_cursor(dir)?;
        if let Some(newest) = segments(dir)?.last() {
            last = last.max(last_seq(newest)?);
        }
        if let Ok(latest) = read_latest(dir) {
            last = last.max(latest.0);
        }
        Ok(Self {
            dir: dir.to_path_buf(),
            max_bytes,
            thin_ms: thin_secs.max(1) * 1000,
            next_seq: last + 1,
            active: None,
            sealed: None,
            counts: Counts::read(dir).unwrap_or_default(),
            unsaved: Counts::default(),
        })
    }

    /// Append one sample. `full_json` is the same sample with its process
    /// list, which replaces `latest`.
    pub fn append(&mut self, at_ms: u64, json: &str, full_json: &str) -> io::Result<()> {
        let result = self.write(at_ms, json, full_json);
        if result.is_err() {
            self.unsaved.lost += 1;
        }
        result
    }

    fn write(&mut self, at_ms: u64, json: &str, full_json: &str) -> io::Result<()> {
        let seq = self.next_seq;

        // `latest` first: once the line is visible a follower may look for
        // its process list, and it should already be there.
        replace(&self.dir.join(LATEST_FILE), format!("{seq}\t{full_json}").as_bytes())?;

        let rotate = match &self.active {
            None => true,
            Some(active) => active.bytes >= SEGMENT_BYTES,
        };
        if rotate {
            let path = self.dir.join(format!("{seq:020}{SEGMENT_EXT}"));
            let file = OpenOptions::new().append(true).create_new(true).open(path)?;
            self.active = Some(Active { file, bytes: 0, first_seq: seq, times: Vec::new() });
            self.sealed = None;
            // The previous segment just sealed: the moment to check the cap.
            if let Err(error) = self.maintain() {
                eprintln!("j-mon-agent: backlog maintenance failed: {error}");
            }
        }

        let line = format!("{seq}\t{at_ms}\t{json}\n");
        let active = self.active.as_mut().expect("rotated above");
        // One write per line, so a reader sees either all of it or none.
        if let Err(error) = active.file.write_all(line.as_bytes()) {
            // Whatever was half written stays at the end of this segment;
            // start a fresh one rather than appending after it. Segments are
            // named by their first seq, so one left with no sample uses its
            // number up: the next could not be created under the same name.
            if active.bytes == 0 {
                self.next_seq += 1;
            }
            self.active = None;
            self.sealed = None;
            return Err(error);
        }
        active.bytes += line.len() as u64;
        active.times.push(at_ms);
        self.next_seq += 1;
        Ok(())
    }

    /// How the spool is doing, short of the sample about to be appended.
    pub fn health(&mut self) -> Health {
        if self.unsaved != Counts::default()
            && Lock::acquire(&self.dir).and_then(|lock| self.unsaved.save(&self.dir, &lock)).is_ok()
        {
            self.unsaved = Counts::default();
        }
        // The last known otherwise: a lower count reads as a new spool's.
        if let Ok(counts) = Counts::read(&self.dir) {
            self.counts = counts;
        }

        let known = self.sealed.take();
        let cursor = read_cursor(&self.dir).unwrap_or(known.as_ref().map_or(0, |s| s.cursor));
        let sealed = known.filter(|s| s.cursor == cursor).unwrap_or_else(|| self.look(cursor));
        let mut health = Health {
            bytes: sealed.bytes,
            max_bytes: self.max_bytes,
            oldest_ms: sealed.oldest_ms,
            counts: self.counts.plus(self.unsaved),
        };
        if let Some(active) = &self.active {
            health.bytes += active.bytes;
            let collected = (cursor + 1).saturating_sub(active.first_seq) as usize;
            health.oldest_ms = health.oldest_ms.or(active.times.get(collected).copied());
        }
        self.sealed = Some(sealed);
        health
    }

    fn look(&self, cursor: u64) -> Sealed {
        let mut all = segments(&self.dir).unwrap_or_default();
        let end = self.active.as_ref().map_or(self.next_seq, |active| active.first_seq);
        all.retain(|seg| seg.first_seq < end);
        let ends = all.iter().skip(1).map(|next| next.first_seq).chain([end]);
        let oldest_ms = all
            .iter()
            .zip(ends)
            .filter(|(_, end)| *end > cursor + 1)
            // One that cannot be read will not be sent either.
            .find_map(|(seg, _)| first_time_after(&seg.path, cursor).ok().flatten());
        Sealed { cursor, bytes: all.iter().map(|seg| seg.bytes).sum(), oldest_ms }
    }

    /// Compress what has been sealed, then thin, then drop, the oldest
    /// segments until the spool is within its cap. Never touches the active
    /// segment.
    fn maintain(&mut self) -> io::Result<()> {
        let lock = Lock::acquire(&self.dir)?;
        let mut all = segments(&self.dir)?;
        // The newest is the one just opened for writing.
        all.pop();
        for seg in all.iter_mut().filter(|s| !s.packed) {
            match pack(seg) {
                Ok(packed) => *seg = packed,
                // Still readable as it is, and a full disk is exactly when
                // the dropping below has to go ahead.
                Err(error) => eprintln!("j-mon-agent: cannot compress {}: {error}", seg.path.display()),
            }
        }
        let mut total: u64 = all.iter().map(|s| s.bytes).sum();

        let soft = self.max_bytes / 2;
        let mut thinned = 0;
        for seg in all.iter_mut() {
            if total <= soft {
                break;
            }
            if seg.thinned {
                continue;
            }
            let before = seg.bytes;
            *seg = match thin(seg, self.thin_ms) {
                Err(error) if is_damaged(&error) => {
                    eprintln!("j-mon-agent: {} is damaged; setting it aside", seg.path.display());
                    move_aside(&self.dir, &seg.path, &lock)?;
                    total -= before;
                    seg.bytes = 0;
                    continue;
                }
                result => result?,
            };
            total = total - before + seg.bytes;
            thinned += 1;
            self.unsaved.thinned += 1;
        }
        if thinned > 0 {
            eprintln!(
                "j-mon-agent: backlog past {} MiB; thinned its {thinned} oldest file(s) to one sample per {}s",
                soft / (1024 * 1024),
                self.thin_ms / 1000,
            );
        }

        let mut dropped = 0;
        for seg in &all {
            if total <= self.max_bytes {
                break;
            }
            remove(&seg.path)?;
            total -= seg.bytes;
            dropped += 1;
            self.unsaved.dropped += 1;
        }
        if dropped > 0 {
            eprintln!(
                "j-mon-agent: backlog full ({} MiB cap); dropped its {dropped} oldest file(s), which nobody collected",
                self.max_bytes / (1024 * 1024),
            );
        }
        Ok(())
    }
}

/// Rewrite a segment keeping the first sample in each `thin_ms` bucket.
fn thin(seg: &Segment, thin_ms: u64) -> io::Result<Segment> {
    let (lines, _) = read_lines(&seg.path, 0)?;
    let mut kept = String::new();
    let mut bucket = None;
    for line in lines {
        let b = line.at_ms / thin_ms;
        if bucket == Some(b) {
            continue;
        }
        bucket = Some(b);
        kept.push_str(&format!("{}\t{}\t{}\n", line.seq, line.at_ms, line.json));
    }

    rewrite(seg, true, kept.as_bytes())
}

fn pack(seg: &Segment) -> io::Result<Segment> {
    rewrite(seg, seg.thinned, &fs::read(&seg.path)?)
}

/// Replace a sealed segment with a compressed one holding `contents`.
fn rewrite(seg: &Segment, thinned: bool, contents: &[u8]) -> io::Result<Segment> {
    let mark = if thinned { THIN_MARK } else { "" };
    let path =
        seg.path.with_file_name(format!("{:020}{mark}{SEGMENT_EXT}{PACKED_EXT}", seg.first_seq));
    let packed = lz::compress(contents);
    // Synced because the original goes next: a power cut must not leave
    // neither copy on disk.
    replace_with(&path, &packed, true)?;
    if path != seg.path {
        remove(&seg.path)?;
    }
    Ok(Segment { first_seq: seg.first_seq, path, thinned, packed: true, bytes: packed.len() as u64 })
}

/// Move a segment that cannot be read out of the way, keeping what is left of
/// it for whoever wants to look.
pub fn set_aside(dir: &Path, seg: &Segment) -> io::Result<()> {
    let lock = Lock::acquire(dir)?;
    move_aside(dir, &seg.path, &lock)
}

fn move_aside(dir: &Path, path: &Path, lock: &Lock) -> io::Result<()> {
    let mut to = path.as_os_str().to_owned();
    to.push(DAMAGED_EXT);
    match fs::rename(path, to) {
        Ok(()) => {
            // Going on matters more, and the file itself is left as evidence.
            let _ = Counts { damaged: 1, ..Counts::default() }.save(dir, lock);
        }
        Err(error) if error.kind() == io::ErrorKind::NotFound => {}
        Err(error) => return Err(error),
    }
    let mut kept: Vec<PathBuf> = fs::read_dir(dir)?
        .filter_map(|entry| Some(entry.ok()?.path()))
        .filter(|path| path.to_str().is_some_and(|p| p.ends_with(DAMAGED_EXT)))
        .collect();
    kept.sort();
    for path in kept.iter().rev().skip(MAX_DAMAGED) {
        remove(path)?;
    }
    Ok(())
}

/// Whether `error` is about a compressed segment whose contents are lost. Never
/// one still being written, which must not be set aside.
pub fn is_damaged(error: &io::Error) -> bool {
    error.kind() == io::ErrorKind::InvalidData
}

/// A random name for this spool's numbering, made on first use. A collector
/// remembers how far it got by it, so a new spool, which numbers from 1 again,
/// has to have a new one.
pub fn id(dir: &Path) -> io::Result<String> {
    let _lock = Lock::acquire(dir)?;
    let path = dir.join(ID_FILE);
    let valid = |id: &str| id.len() == 36 && id.bytes().all(|b| b.is_ascii_hexdigit() || b == b'-');
    if let Ok(text) = fs::read_to_string(&path)
        && valid(text.trim())
    {
        return Ok(text.trim().to_string());
    }
    let id = fs::read_to_string("/proc/sys/kernel/random/uuid")?.trim().to_string();
    replace_with(&path, id.as_bytes(), true)?;
    Ok(id)
}

/// Whether the sample numbered `seq` is here and was taken at `at_ms`. The
/// time tells it from another sample that got the same number, which happens
/// when a server is restored from a snapshot.
pub fn holds(dir: &Path, seq: u64, at_ms: u64) -> io::Result<bool> {
    loop {
        let segments = list(dir)?;
        let Some(seg) = segments.iter().rev().find(|s| s.first_seq <= seq) else {
            return Ok(false);
        };
        return match read_lines(&seg.path, 0) {
            Ok((lines, _)) => Ok(lines.iter().any(|l| l.seq == seq && l.at_ms == at_ms)),
            // Replaced or deleted since it was listed.
            Err(error) if error.kind() == io::ErrorKind::NotFound => continue,
            Err(error) if is_damaged(&error) => Ok(false),
            Err(error) => Err(error),
        };
    }
}

/// The first and last seq in the spool; both the cursor if it is empty.
pub fn range(dir: &Path) -> io::Result<(u64, u64)> {
    loop {
        let segments = list(dir)?;
        let (Some(oldest), Some(newest)) = (segments.first(), segments.last()) else {
            let cursor = read_cursor(dir)?;
            return Ok((cursor, cursor));
        };
        match last_seq(newest) {
            Err(error) if error.kind() == io::ErrorKind::NotFound => {}
            last => return Ok((oldest.first_seq, last?)),
        }
    }
}

fn last_seq(seg: &Segment) -> io::Result<u64> {
    // A segment's name is its first seq even if every line in it turned out
    // to be unreadable.
    match read_lines(&seg.path, 0) {
        Ok((lines, _)) => Ok(lines.iter().map(|l| l.seq).fold(seg.first_seq, u64::max)),
        Err(error) if is_damaged(&error) => Ok(seg.first_seq),
        Err(error) => Err(error),
    }
}

/// Record that the collector has stored everything up to `seq`, and delete
/// the segments that leaves fully collected.
pub fn ack(dir: &Path, seq: u64) -> io::Result<()> {
    let _lock = Lock::acquire(dir)?;
    // Monotonic: a late or repeated ack never un-acknowledges anything.
    let cursor = read_cursor(dir)?.max(seq);
    replace(&dir.join(CURSOR_FILE), cursor.to_string().as_bytes())?;

    let all = segments(dir)?;
    for pair in all.windows(2) {
        // Every line in pair[0] is below pair[1].first_seq.
        if pair[1].first_seq <= cursor + 1 {
            remove(&pair[0].path)?;
        }
    }
    Ok(())
}

/// The highest seq the collector has acknowledged, or 0.
pub fn read_cursor(dir: &Path) -> io::Result<u64> {
    match fs::read_to_string(dir.join(CURSOR_FILE)) {
        Ok(text) => Ok(text.trim().parse().unwrap_or(0)),
        Err(error) if error.kind() == io::ErrorKind::NotFound => Ok(0),
        Err(error) => Err(error),
    }
}

/// The newest sample with its process list: `(seq, json)`.
pub fn read_latest(dir: &Path) -> io::Result<(u64, String)> {
    let text = fs::read_to_string(dir.join(LATEST_FILE))?;
    let (seq, json) = text
        .split_once('\t')
        .and_then(|(seq, json)| Some((seq.parse().ok()?, json.trim_end().to_string())))
        .ok_or_else(|| io::Error::new(io::ErrorKind::InvalidData, "latest is malformed"))?;
    Ok((seq, json))
}

/// `segments`, for a caller not holding the lock. Reading a directory is not
/// a snapshot: while a segment is being replaced, a listing can miss both the
/// old file and the new one, and an exporter would send what comes after it.
pub fn list(dir: &Path) -> io::Result<Vec<Segment>> {
    let _lock = Lock::acquire(dir)?;
    segments(dir)
}

/// Segments on disk, oldest first.
pub fn segments(dir: &Path) -> io::Result<Vec<Segment>> {
    let mut out = Vec::new();
    for entry in fs::read_dir(dir)? {
        let entry = entry?;
        let name = entry.file_name();
        let Some(name) = name.to_str() else { continue };
        let (name, packed) = match name.strip_suffix(PACKED_EXT) {
            Some(inner) => (inner, true),
            None => (name, false),
        };
        let Some(stem) = name.strip_suffix(SEGMENT_EXT) else { continue };
        let (digits, thinned) = match stem.strip_suffix(THIN_MARK) {
            Some(digits) => (digits, true),
            None => (stem, false),
        };
        let Ok(first_seq) = digits.parse() else { continue };
        // Raced with a delete: it is gone, which is fine.
        let Ok(meta) = entry.metadata() else { continue };
        out.push(Segment { first_seq, path: entry.path(), thinned, packed, bytes: meta.len() });
    }
    out.sort_by_key(|s| (s.first_seq, !s.thinned, !s.packed));
    // Mid-rewrite, a segment briefly exists in both forms. The new one is
    // complete (it is renamed into place), so prefer it.
    out.dedup_by_key(|s| s.first_seq);
    Ok(out)
}

/// Read complete lines from `path` starting at byte `offset`, which counts
/// uncompressed bytes so it survives the segment being compressed. Returns them
/// with the offset just past the last complete line, so a caller tailing the
/// file can resume there. A trailing line with no newline is still being
/// written (or was cut off by a crash) and is left for later. A compressed
/// segment that does not decompress is an error for which `is_damaged` holds.
pub fn read_lines(path: &Path, offset: u64) -> io::Result<(Vec<Line>, u64)> {
    if path.to_str().is_some_and(|p| p.ends_with(PACKED_EXT)) {
        let text = read_packed(path)?.text;
        let start = text.len().min(offset as usize);
        return complete_lines(&text[start..], offset);
    }
    let mut file = File::open(path)?;
    file.seek(SeekFrom::Start(offset))?;
    complete_lines(BufReader::new(file), offset)
}

/// When the first sample past `cursor` in a segment was taken. Goes by the
/// numbers in front of each line, to spare the daemon a copy of the rest.
fn first_time_after(path: &Path, cursor: u64) -> io::Result<Option<u64>> {
    let packed = path.to_str().is_some_and(|p| p.ends_with(PACKED_EXT));
    let text = if packed { read_packed(path)?.text } else { fs::read(path)? };
    let number = |field: &[u8]| std::str::from_utf8(field).ok()?.parse::<u64>().ok();
    Ok(text.split(|b| *b == b'\n').find_map(|line| {
        let mut fields = line.splitn(3, |b| *b == b'\t');
        let (seq, at_ms) = (number(fields.next()?)?, number(fields.next()?)?);
        (seq > cursor).then_some(at_ms)
    }))
}

/// A compressed segment as it is on disk, and what it unpacks to.
pub struct Packed {
    pub raw: Vec<u8>,
    pub text: Vec<u8>,
}

impl Packed {
    /// Its samples, if they are all that is in it: no torn or malformed lines.
    pub fn lines(&self) -> Option<Vec<Line>> {
        let (lines, end) = complete_lines(&self.text[..], 0).ok()?;
        let whole = end == self.text.len() as u64
            && lines.len() == self.text.iter().filter(|b| **b == b'\n').count();
        whole.then_some(lines)
    }
}

pub fn read_packed(path: &Path) -> io::Result<Packed> {
    let damaged = || io::Error::new(io::ErrorKind::InvalidData, format!("{} is damaged", path.display()));
    let raw = match fs::read(path) {
        // A bad sector.
        Err(error) if error.raw_os_error() == Some(libc::EIO) => return Err(damaged()),
        read => read?,
    };
    let text = lz::decompress(&raw).ok_or_else(damaged)?;
    Ok(Packed { raw, text })
}

fn complete_lines(mut reader: impl BufRead, offset: u64) -> io::Result<(Vec<Line>, u64)> {
    let mut lines = Vec::new();
    let mut pos = offset;
    let mut buf = String::new();
    loop {
        buf.clear();
        let n = match reader.read_line(&mut buf) {
            Ok(n) => n,
            // Not UTF-8: a torn write. Skip to the end of what is readable.
            Err(error) if error.kind() == io::ErrorKind::InvalidData => break,
            Err(error) => return Err(error),
        };
        if n == 0 || !buf.ends_with('\n') {
            break;
        }
        pos += n as u64;
        if let Some(line) = parse_line(&buf) {
            lines.push(line);
        }
    }
    Ok((lines, pos))
}

fn parse_line(text: &str) -> Option<Line> {
    let mut parts = text.trim_end_matches('\n').splitn(3, '\t');
    let seq = parts.next()?.parse().ok()?;
    let at_ms = parts.next()?.parse().ok()?;
    let json = parts.next()?;
    // Cheap sanity check against a line torn mid-write and then followed by
    // a newline from somewhere else; the collector validates properly.
    if !(json.starts_with('{') && json.ends_with('}')) {
        return None;
    }
    Some(Line { seq, at_ms, json: json.to_string() })
}

/// Atomically replace `path`: readers see the old contents or the new, never
/// a partial write.
fn replace(path: &Path, contents: &[u8]) -> io::Result<()> {
    replace_with(path, contents, false)
}

fn replace_with(path: &Path, contents: &[u8], sync: bool) -> io::Result<()> {
    let mut tmp = path.as_os_str().to_owned();
    tmp.push(format!(".tmp{}", std::process::id()));
    let tmp = PathBuf::from(tmp);
    let mut file = File::create(&tmp)?;
    file.write_all(contents)?;
    if sync {
        file.sync_all()?;
    }
    fs::rename(&tmp, path)
}

/// Delete, treating "already gone" as done.
fn remove(path: &Path) -> io::Result<()> {
    match fs::remove_file(path) {
        Err(error) if error.kind() == io::ErrorKind::NotFound => Ok(()),
        other => other,
    }
}

/// An exclusive `flock` on the spool, held for the life of the value.
///
/// Appending needs no lock. Deleting and rewriting do: without it, an ack
/// deleting a segment while the daemon thins it would have the thinned copy
/// renamed back into existence. So does listing, see `list`.
struct Lock {
    _file: File,
}

impl Lock {
    fn acquire(dir: &Path) -> io::Result<Self> {
        let file = OpenOptions::new()
            .read(true)
            .write(true)
            .create(true)
            .truncate(false)
            .open(dir.join(LOCK_FILE))
            // Another user created it and we may only read it; that is
            // still enough to lock.
            .or_else(|_| File::open(dir.join(LOCK_FILE)))?;
        // SAFETY: flock on a descriptor we own; it is released when the
        // file is closed, which is when `Lock` drops.
        if unsafe { libc::flock(file.as_raw_fd(), libc::LOCK_EX) } != 0 {
            return Err(io::Error::last_os_error());
        }
        Ok(Self { _file: file })
    }
}

/// Make files this process creates group-readable and -writable, and closed
/// to everyone else. See "Sharing" above.
pub fn set_shared_umask() {
    // SAFETY: umask has no failure mode.
    unsafe {
        libc::umask(0o007);
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    struct TempDir(PathBuf);

    impl TempDir {
        fn new(name: &str) -> Self {
            let path = std::env::temp_dir()
                .join(format!("j-mon-agent-spool-{name}-{}", std::process::id()));
            let _ = fs::remove_dir_all(&path);
            fs::create_dir_all(&path).unwrap();
            Self(path)
        }
    }

    impl Drop for TempDir {
        fn drop(&mut self) {
            let _ = fs::remove_dir_all(&self.0);
        }
    }

    fn all_lines(dir: &Path) -> Vec<Line> {
        segments(dir)
            .unwrap()
            .iter()
            .flat_map(|s| read_lines(&s.path, 0).unwrap().0)
            .collect()
    }

    fn sample(i: u64) -> String {
        format!("{{\"n\":{i}}}")
    }

    /// Text that does not compress, for tests about sizes.
    fn noise(n: usize, seed: u64) -> String {
        let mut x = seed.wrapping_mul(0x9E37_79B9_7F4A_7C15) | 1;
        let mut out = String::new();
        while out.len() < n {
            x ^= x << 13;
            x ^= x >> 7;
            x ^= x << 17;
            out.push_str(&format!("{x:016x}"));
        }
        out.truncate(n);
        out
    }

    #[test]
    fn appends_numbered_lines_and_keeps_latest() {
        let tmp = TempDir::new("append");
        let mut w = Writer::open(&tmp.0, 1 << 30, 60).unwrap();
        for i in 0..3 {
            w.append(1000 * i, &sample(i), "{\"full\":true}").unwrap();
        }
        let lines = all_lines(&tmp.0);
        assert_eq!(lines.iter().map(|l| l.seq).collect::<Vec<_>>(), [1, 2, 3]);
        assert_eq!(lines[2].json, "{\"n\":2}");
        assert_eq!(read_latest(&tmp.0).unwrap(), (3, "{\"full\":true}".into()));
    }

    #[test]
    fn numbering_resumes_after_restart_and_after_everything_was_acked() {
        let tmp = TempDir::new("resume");
        let mut w = Writer::open(&tmp.0, 1 << 30, 60).unwrap();
        w.append(0, &sample(0), "{}").unwrap();
        w.append(1, &sample(1), "{}").unwrap();
        drop(w);

        let mut w = Writer::open(&tmp.0, 1 << 30, 60).unwrap();
        w.append(2, &sample(2), "{}").unwrap();
        assert_eq!(all_lines(&tmp.0).last().unwrap().seq, 3);
        assert_eq!(segments(&tmp.0).unwrap().len(), 2, "a restart starts a new segment");

        // Everything acked and deleted, latest gone too: the cursor alone
        // must stop seqs being reused, or the next export would skip them.
        ack(&tmp.0, 3).unwrap();
        for seg in segments(&tmp.0).unwrap() {
            fs::remove_file(seg.path).unwrap();
        }
        fs::remove_file(tmp.0.join(LATEST_FILE)).unwrap();
        let mut w = Writer::open(&tmp.0, 1 << 30, 60).unwrap();
        w.append(3, &sample(3), "{}").unwrap();
        assert_eq!(all_lines(&tmp.0)[0].seq, 4);
    }

    #[test]
    fn readers_skip_a_torn_trailing_line_and_resume_from_offset() {
        let tmp = TempDir::new("torn");
        let path = tmp.0.join("00000000000000000001.seg");
        fs::write(&path, "1\t10\t{\"a\":1}\n2\t20\t{\"b\":").unwrap();
        let (lines, offset) = read_lines(&path, 0).unwrap();
        assert_eq!(lines.len(), 1);

        // The writer finishes the line; a tail picks up exactly that.
        let mut f = OpenOptions::new().append(true).open(&path).unwrap();
        f.write_all(b"2}\n").unwrap();
        let (lines, _) = read_lines(&path, offset).unwrap();
        assert_eq!(lines, [Line { seq: 2, at_ms: 20, json: "{\"b\":2}".into() }]);
    }

    #[test]
    fn ack_deletes_only_segments_wholly_collected_and_never_the_newest() {
        let tmp = TempDir::new("ack");
        for (first, last) in [(1, 3), (4, 6), (7, 9)] {
            let text: String = (first..=last).map(|s| format!("{s}\t{s}\t{{}}\n")).collect();
            fs::write(tmp.0.join(format!("{first:020}.seg")), text).unwrap();
        }

        ack(&tmp.0, 5).unwrap();
        let firsts: Vec<_> = segments(&tmp.0).unwrap().iter().map(|s| s.first_seq).collect();
        assert_eq!(firsts, [4, 7], "seg 4..6 still holds an uncollected 6");

        ack(&tmp.0, 9).unwrap();
        let firsts: Vec<_> = segments(&tmp.0).unwrap().iter().map(|s| s.first_seq).collect();
        assert_eq!(firsts, [7], "the newest may still be appended to");

        ack(&tmp.0, 2).unwrap();
        assert_eq!(read_cursor(&tmp.0).unwrap(), 9, "acks never move backwards");
    }

    #[test]
    fn sealed_segments_are_compressed_and_read_the_same() {
        let tmp = TempDir::new("pack");
        let json = format!("{{\"f\":\"{}\"}}", "x".repeat(1000));
        let mut w = Writer::open(&tmp.0, 1 << 30, 60).unwrap();
        w.append(0, &json, "{}").unwrap();
        // A follower part way into the segment while it is still plain.
        let plain = segments(&tmp.0).unwrap().remove(0);
        let (_, offset) = read_lines(&plain.path, 0).unwrap();

        let count = SEGMENT_BYTES / 1000 + 10;
        for i in 1..count {
            w.append(i, &json, "{}").unwrap();
        }
        let segs = segments(&tmp.0).unwrap();
        assert_eq!(segs.iter().map(|s| s.packed).collect::<Vec<_>>(), [true, false]);
        assert!(!plain.path.exists());
        assert!(segs[0].bytes * 20 < SEGMENT_BYTES);
        let seqs: Vec<_> = all_lines(&tmp.0).iter().map(|l| l.seq).collect();
        assert_eq!(seqs, (1..=count).collect::<Vec<_>>());
        // Its offset still points at the second line.
        assert_eq!(read_lines(&segs[0].path, offset).unwrap().0[0].seq, 2);

        ack(&tmp.0, count).unwrap();
        assert_eq!(segments(&tmp.0).unwrap().len(), 1, "acks delete compressed segments too");
    }

    #[test]
    fn a_damaged_segment_is_skipped() {
        let tmp = TempDir::new("damaged");
        let path = tmp.0.join("00000000000000000001.seg.lz");
        fs::write(&path, b"not lz4").unwrap();
        assert!(is_damaged(&read_lines(&path, 0).unwrap_err()));
        assert_eq!(range(&tmp.0).unwrap(), (1, 1));
        assert_eq!(Writer::open(&tmp.0, 1 << 30, 60).unwrap().next_seq, 2);
    }

    #[test]
    fn thinning_sets_a_damaged_segment_aside_and_carries_on() {
        let tmp = TempDir::new("thin-damaged");
        let path = tmp.0.join("00000000000000000001.seg.lz");
        fs::write(&path, vec![0xff; 3 << 20]).unwrap();
        let mut w = Writer::open(&tmp.0, 4 << 20, 60).unwrap();
        w.append(0, &sample(1), "{}").unwrap();
        assert!(!path.exists());
        assert_eq!(fs::metadata(path.with_extension("lz.damaged")).unwrap().len(), 3 << 20);
        assert_eq!(all_lines(&tmp.0).len(), 1);
    }

    #[test]
    fn health_follows_what_is_collected() {
        let tmp = TempDir::new("health");
        let json = format!("{{\"f\":\"{}\"}}", noise(400_000, 1));
        let mut w = Writer::open(&tmp.0, 1 << 30, 60).unwrap();
        assert_eq!(w.health(), Health { max_bytes: 1 << 30, ..Health::default() });
        // Three to a segment: 1-3, 4-6 and the one being written, 7-8.
        for i in 1..=8 {
            w.append(i * 1000, &json, "{}").unwrap();
        }
        let on_disk = || segments(&tmp.0).unwrap().iter().map(|s| s.bytes).sum::<u64>();
        for (confirmed, oldest_ms) in [(0, Some(1000)), (1, Some(2000)), (3, Some(4000)), (7, Some(8000)), (8, None)] {
            ack(&tmp.0, confirmed).unwrap();
            let health = w.health();
            assert_eq!(health.oldest_ms, oldest_ms, "confirmed up to {confirmed}");
            assert_eq!(health.bytes, on_disk());
        }

        ack(&tmp.0, 8).unwrap();
        w.append(9000, &json, "{}").unwrap();
        w.append(10_000, &json, "{}").unwrap();
        assert_eq!(w.health().oldest_ms, Some(9000));
        drop(w);
        let restarted = Writer::open(&tmp.0, 1 << 30, 60).unwrap().health();
        assert_eq!((restarted.oldest_ms, restarted.bytes), (Some(9000), on_disk()));
    }

    #[test]
    fn samples_that_cannot_be_written_are_counted_once_they_can() {
        let tmp = TempDir::new("lost");
        let mut w = Writer::open(&tmp.0, 1 << 30, 60).unwrap();
        w.append(0, &sample(0), "{}").unwrap();
        let away = tmp.0.with_extension("away");
        fs::rename(&tmp.0, &away).unwrap();
        for i in 1..=3 {
            w.append(i, &sample(i), "{}").unwrap_err();
            assert_eq!(w.health().counts.lost, i);
        }
        fs::rename(&away, &tmp.0).unwrap();
        assert_eq!(w.health().counts.lost, 3);
        w.append(4, &sample(4), "{}").unwrap();
        drop(w);
        assert_eq!(Writer::open(&tmp.0, 1 << 30, 60).unwrap().health().counts.lost, 3, "kept over a restart");
    }

    #[test]
    fn saving_carries_on_after_the_first_write_to_a_segment_fails() {
        let tmp = TempDir::new("full");
        let mut w = Writer::open(&tmp.0, 1 << 30, 60).unwrap();
        // As if the disk filled up between creating the segment and writing.
        File::create_new(tmp.0.join("00000000000000000001.seg")).unwrap();
        let full = OpenOptions::new().append(true).open("/dev/full").unwrap();
        w.active = Some(Active { file: full, bytes: 0, first_seq: 1, times: Vec::new() });
        w.append(1, &sample(1), "{}").unwrap_err();

        w.append(2, &sample(2), "{}").unwrap();
        w.append(3, &sample(3), "{}").unwrap();
        assert_eq!(all_lines(&tmp.0).iter().map(|l| l.at_ms).collect::<Vec<_>>(), [2, 3]);
        assert_eq!(w.health().counts.lost, 1);
    }

    #[test]
    fn a_segment_set_aside_by_an_export_is_counted_by_the_daemon() {
        let tmp = TempDir::new("counted");
        let mut w = Writer::open(&tmp.0, 1 << 30, 60).unwrap();
        fs::write(tmp.0.join("00000000000000000001.seg.lz"), b"not lz4").unwrap();
        let seg = segments(&tmp.0).unwrap().remove(0);
        set_aside(&tmp.0, &seg).unwrap();
        set_aside(&tmp.0, &seg).unwrap();
        assert_eq!(w.health().counts, Counts { damaged: 1, ..Counts::default() });
    }

    #[test]
    fn counts_that_cannot_be_read_stay_as_they_were() {
        let tmp = TempDir::new("counts");
        fs::write(tmp.0.join(COUNTS_FILE), "damaged 4\nlater 9\nlost x\n").unwrap();
        let mut w = Writer::open(&tmp.0, 1 << 30, 60).unwrap();
        fs::remove_file(tmp.0.join(COUNTS_FILE)).unwrap();
        fs::create_dir(tmp.0.join(COUNTS_FILE)).unwrap();
        assert_eq!(w.health().counts, Counts { damaged: 4, ..Counts::default() });
    }

    #[test]
    fn only_so_many_damaged_segments_are_kept() {
        let tmp = TempDir::new("many-damaged");
        for i in 1..=MAX_DAMAGED + 5 {
            fs::write(tmp.0.join(format!("{i:020}.seg.lz")), b"not lz4").unwrap();
        }
        for seg in segments(&tmp.0).unwrap() {
            set_aside(&tmp.0, &seg).unwrap();
        }
        assert!(!tmp.0.join("00000000000000000005.seg.lz.damaged").exists());
        assert!(tmp.0.join("00000000000000000006.seg.lz.damaged").exists());
        assert!(segments(&tmp.0).unwrap().is_empty());
    }

    #[test]
    fn the_id_lasts_until_the_spool_does_not() {
        let tmp = TempDir::new("id");
        let first = id(&tmp.0).unwrap();
        assert_eq!(id(&tmp.0).unwrap(), first);
        Writer::open(&tmp.0, 1 << 30, 60).unwrap().append(0, &sample(0), "{}").unwrap();
        assert_eq!(id(&tmp.0).unwrap(), first);

        for lost in ["", "garbage\n"] {
            fs::write(tmp.0.join(ID_FILE), lost).unwrap();
            let next = id(&tmp.0).unwrap();
            assert_ne!(next, first);
            assert_eq!(id(&tmp.0).unwrap(), next);
        }
    }

    #[test]
    fn a_sample_is_known_by_its_number_and_its_time() {
        let tmp = TempDir::new("holds");
        let mut w = Writer::open(&tmp.0, 1 << 30, 60).unwrap();
        for i in 1..=3 {
            w.append(i * 1000, &sample(i), "{}").unwrap();
        }
        assert!(holds(&tmp.0, 2, 2000).unwrap());
        assert!(!holds(&tmp.0, 2, 2001).unwrap());
        assert!(!holds(&tmp.0, 4, 4000).unwrap());
        assert!(!holds(&tmp.0, 0, 0).unwrap());
        assert_eq!(range(&tmp.0).unwrap(), (1, 3));
    }

    #[test]
    fn past_half_the_cap_old_segments_are_thinned_then_past_the_cap_dropped() {
        let tmp = TempDir::new("thin");
        let filler = noise(200, 0);
        // One sample a second for ~1.2 segments' worth per segment written.
        let mut w = Writer::open(&tmp.0, 3 * SEGMENT_BYTES, 60).unwrap();
        let per_line = format!("{}\t{}\t{{\"f\":\"{filler}\"}}\n", 100_000, 100_000_000).len() as u64;
        let lines_per_segment = SEGMENT_BYTES / per_line + 1;
        for i in 0..lines_per_segment * 3 {
            let json = format!("{{\"f\":\"{}\"}}", noise(200, i));
            w.append(100_000_000 + i * 1000, &json, "{}").unwrap();
        }

        let segs = segments(&tmp.0).unwrap();
        assert_eq!(w.health().counts.thinned, segs.iter().filter(|s| s.thinned).count() as u64);
        assert!(segs[0].thinned, "{segs:?}");
        let thinned = read_lines(&segs[0].path, 0).unwrap().0;
        for pair in thinned.windows(2) {
            assert_ne!(pair[0].at_ms / 60_000, pair[1].at_ms / 60_000, "one per minute");
        }
        assert!(
            segs.iter().map(|s| s.bytes).sum::<u64>() <= 3 * SEGMENT_BYTES + SEGMENT_BYTES,
            "within the cap, give or take the segment being written"
        );
    }

    #[test]
    fn hard_cap_drops_oldest_segments() {
        let tmp = TempDir::new("drop");
        let mut w = Writer::open(&tmp.0, SEGMENT_BYTES, 1).unwrap();
        // Every sample in its own one-second bucket: thinning cannot help.
        for i in 0..(SEGMENT_BYTES / 500) * 4 {
            let json = format!("{{\"f\":\"{}\"}}", noise(500, i));
            w.append(i * 1000, &json, "{}").unwrap();
        }
        let segs = segments(&tmp.0).unwrap();
        let sealed: u64 = segs[..segs.len() - 1].iter().map(|s| s.bytes).sum();
        assert!(sealed <= SEGMENT_BYTES, "sealed {sealed}");
        assert!(segs[0].first_seq > 1, "the oldest went first");
        assert!(w.health().counts.dropped > 0);
    }
}
