//! The packed export format, which a collector asks for with `--packed`.
//!
//! Finished spool files go out compressed, as they are on disk, instead of as
//! the JSON they unpack to. Everything else is compressed for the trip.
//!
//! ```text
//! agent      {"hello":{"format":1,"backlog":"<id>","first":N,"last":N}}
//! collector  hello format=1 [held=<seq>@<at_ms>] [conn=<id>]
//! agent      {"cursor":N,"packed":{"after":M,"bytes":B,"crc32":C[,"prev":true][,"resent":K]}}
//!            and then B bytes                              zero or more
//!            {"damaged":"<file>"}                          for a file set aside
//!            {"caught_up":true}                            as in the plain format
//! collector  ack N
//!            resend M
//! ```
//!
//! `format` is the newest one each end knows. An answer without it, or none in
//! time, gets the plain format, and so does stdin closing. Unknown words in an
//! answer and unknown fields in a hello are to be ignored.
//!
//! `held` is the last sample the collector has stored from this backlog, which
//! may be more than it managed to confirm. It counts as a confirmation if that
//! very sample is in the spool (`spool::holds`), and otherwise not at all.
//!
//! The bytes are what `lz` makes of spool lines, `<seq>\t<at_ms>\t<json>\n`,
//! numbered from past M up to N. With `prev`, matches reach back into the lines
//! of the frame before. A frame with M = N brings no new sample, only the
//! process list of the newest; its `at_ms` is 0.
//!
//! The CRC covers M, N and K as little-endian u64s, then the bytes. When it
//! doesn't match, nothing in the frame is to be believed, and `resend M` asks
//! for everything after the last good one again; `resend 0`, for everything on
//! this connection. K counts those requests, so that the collector can tell the
//! frames sent in reply from those that were already on their way.

use std::io::{self, Write};

pub const FORMAT: u64 = 1;

/// The collector's limit on what a frame may unpack to.
pub const MAX_TEXT: usize = 16 * 1024 * 1024;

const MAX_CONN_ID: usize = 32;

pub fn write_hello(out: &mut impl Write, backlog: &str, (first, last): (u64, u64)) -> io::Result<()> {
    writeln!(
        out,
        "{{\"hello\":{{\"format\":{FORMAT},\"backlog\":\"{backlog}\",\"first\":{first},\"last\":{last}}}}}"
    )
}

/// The numbers in front of a frame's bytes.
pub struct Head {
    pub after: u64,
    pub cursor: u64,
    pub prev: bool,
    pub resent: u64,
}

pub fn write_frame(out: &mut impl Write, head: &Head, data: &[u8]) -> io::Result<()> {
    let Head { after, cursor, prev, resent } = *head;
    let crc = crc32(&[&after.to_le_bytes(), &cursor.to_le_bytes(), &resent.to_le_bytes(), data]);
    let prev = if prev { ",\"prev\":true" } else { "" };
    let resent = if resent > 0 { format!(",\"resent\":{resent}") } else { String::new() };
    writeln!(
        out,
        "{{\"cursor\":{cursor},\"packed\":{{\"after\":{after},\"bytes\":{},\"crc32\":{crc}{prev}{resent}}}}}",
        data.len()
    )?;
    out.write_all(data)
}

/// What the collector answered a hello with.
#[derive(Clone, Debug, Default, PartialEq)]
pub struct Answer {
    pub format: u64,
    /// The seq and time of the last sample it holds.
    pub held: Option<(u64, u64)>,
    /// The collector's name for this connection, which is on its own log lines.
    pub conn: Option<String>,
}

/// Parse the words after `hello`.
pub fn parse_answer(words: &str) -> Answer {
    let mut answer = Answer::default();
    for word in words.split_whitespace() {
        if let Some(format) = word.strip_prefix("format=") {
            answer.format = format.parse().unwrap_or(0);
        } else if let Some((seq, at)) = word.strip_prefix("held=").and_then(|held| held.split_once('@')) {
            answer.held = seq.parse().ok().zip(at.parse().ok());
        } else if let Some(conn) = word.strip_prefix("conn=") {
            answer.conn = is_conn_id(conn).then(|| conn.to_string());
        }
    }
    answer
}

/// Whether `id` is fit to be written to a log.
fn is_conn_id(id: &str) -> bool {
    (1..=MAX_CONN_ID).contains(&id.len()) && id.bytes().all(|b| b.is_ascii_alphanumeric())
}

/// CRC-32 as in zip and gzip, of the parts joined together.
fn crc32(parts: &[&[u8]]) -> u32 {
    const TABLE: [u32; 256] = {
        let mut table = [0; 256];
        let mut i = 0;
        while i < 256 {
            let mut crc = i as u32;
            let mut bit = 0;
            while bit < 8 {
                crc = if crc & 1 == 1 { (crc >> 1) ^ 0xEDB8_8320 } else { crc >> 1 };
                bit += 1;
            }
            table[i] = crc;
            i += 1;
        }
        table
    };
    !parts
        .iter()
        .flat_map(|part| part.iter())
        .fold(!0, |crc, byte| (crc >> 8) ^ TABLE[((crc ^ *byte as u32) & 0xff) as usize])
}

#[cfg(test)]
mod tests {
    use super::*;

    /// The collector's tests read this back, so that both ends are held to the
    /// same format.
    #[test]
    fn the_stream_the_collector_is_tested_with() {
        let path = concat!(env!("CARGO_MANIFEST_DIR"), "/../app/internal/protocol/testdata/agent-packed.bin");
        let sample = include_str!("../../app/internal/protocol/testdata/agent-sample.json").trim_end();
        let sample = sample.strip_prefix("{\"resourceMetrics\":[").unwrap().strip_suffix("]}").unwrap();
        let line = |seq| format!("{seq}\t{}\t{sample}\n", seq * 1000);
        let (file, live) = (line(1) + &line(2), line(3));

        let mut out = Vec::new();
        write_hello(&mut out, "00000000-0000-0000-0000-000000000000", (1, 3)).unwrap();
        write_frame(
            &mut out,
            &Head { after: 0, cursor: 2, prev: false, resent: 0 },
            &crate::lz::compress(file.as_bytes()),
        ).unwrap();
        let packed = crate::lz::compress_after(file.as_bytes(), live.as_bytes());
        write_frame(&mut out, &Head { after: 2, cursor: 3, prev: true, resent: 1 }, &packed).unwrap();
        if std::env::var_os("J_MON_UPDATE_GOLDEN").is_some() {
            std::fs::write(path, &out).unwrap();
        }
        assert!(std::fs::read(path).is_ok_and(|golden| golden == out), "run with J_MON_UPDATE_GOLDEN=1");
    }

    #[test]
    fn crc32_matches_its_published_check_value() {
        assert_eq!(crc32(&[b"123456789"]), 0xCBF4_3926);
        assert_eq!(crc32(&[b"1234", b"", b"56789"]), 0xCBF4_3926);
    }

    #[test]
    fn answers_are_read_leniently() {
        let format = |held| Answer { format: 1, held, conn: None };
        assert_eq!(
            parse_answer(" format=1 held=5@123 conn=ab12"),
            Answer { conn: Some("ab12".into()), ..format(Some((5, 123))) }
        );
        assert_eq!(parse_answer(" format=1 busy new=thing"), format(None));
        for bad in ["held=5", "held=@", "held=-1@2", "held=5@x", "held=99999999999999999999@1"] {
            assert_eq!(parse_answer(&format!("format=1 {bad}")), format(None), "{bad}");
        }
        for bad in ["conn=", "conn=a\u{1b}[2J", "conn=a\"b", "conn=\u{e9}", &format!("conn={}", "a".repeat(33))] {
            assert_eq!(parse_answer(&format!("format=1 {bad}")), format(None), "{bad}");
        }
        assert_eq!(parse_answer("format=x"), Answer::default());
        assert_eq!(parse_answer(""), Answer::default());
    }
}
